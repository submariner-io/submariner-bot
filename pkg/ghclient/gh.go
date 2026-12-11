package ghclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/google/go-github/v28/github"
	"golang.org/x/oauth2"
	"k8s.io/klog"

	"github.com/submariner-io/submariner-bot/pkg/config"
)

type GH interface {
	AddLabel(issueOrPRNum int, label string) error
	ApprovePR(prNum int, commitID string) error
	CommentOnPR(prNum int, comment string, args ...interface{})
	DismissOwnApprovals(prNum int) error
	EnableAutoMerge(prNum int) error
	GetPermission(login string) (string, error)
	ListFiles(prNum int) ([]*github.CommitFile, error)
	ListReviews(prNum int) ([]*github.PullRequestReview, error)
	UpdateDependingPRs(prNum int, baseRef string, branchesToDelete []string) error
}

func New(owner, repo string) (GH, error) {
	ctx := context.Background()
	token, err := config.GetGithubToken()
	if err != nil {
		return nil, err
	}
	ts := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: token},
	)
	tc := oauth2.NewClient(ctx, ts)

	gh := ghClient{
		client:     github.NewClient(tc),
		httpClient: tc,
		owner:      owner,
		repo:       repo,
	}
	return &gh, nil
}

type ghClient struct {
	client     *github.Client
	httpClient *http.Client
	owner      string
	repo       string
}

func (gh ghClient) AddLabel(issueOrPRNum int, label string) error {
	_, _, err := gh.client.Issues.AddLabelsToIssue(
		context.Background(),
		gh.owner,
		gh.repo,
		issueOrPRNum,
		[]string{label})
	return err
}

// ApprovePR submits an APPROVE review for commitID (the SHA whose files were
// checked). Passing commitID binds the review to that revision so a newer head
// pushed before CreateReview returns is not implicitly approved.
func (gh ghClient) ApprovePR(prNum int, commitID string) error {
	event := "APPROVE"
	body := "Automatically approved"
	review := github.PullRequestReviewRequest{
		Event:    &event,
		Body:     &body,
		CommitID: &commitID,
	}
	_, _, err := gh.client.PullRequests.CreateReview(
		context.Background(),
		gh.owner,
		gh.repo,
		prNum,
		&review)
	return err
}

// GetPermission returns the author's permission on the repository: admin, write, read or none.
// GitHub reports the maintain role as write and the triage role as read.
func (gh ghClient) GetPermission(login string) (string, error) {
	level, _, err := gh.client.Repositories.GetPermissionLevel(context.Background(), gh.owner, gh.repo, login)
	if err != nil {
		return "", err
	}

	return level.GetPermission(), nil
}

// DismissOwnApprovals dismisses APPROVED reviews left by the authenticated user
// (the bot), e.g. when a PR no longer matches auto-approve rules after a push.
func (gh ghClient) DismissOwnApprovals(prNum int) error {
	user, _, err := gh.client.Users.Get(context.Background(), "")
	if err != nil {
		return err
	}
	botLogin := user.GetLogin()

	reviews, err := gh.ListReviews(prNum)
	if err != nil {
		return err
	}

	message := "Auto-approve withdrawn: PR no longer qualifies for path-based auto-approve"
	for _, review := range reviews {
		if review.GetState() != "APPROVED" {
			continue
		}
		if review.GetUser().GetLogin() != botLogin {
			continue
		}
		_, _, err = gh.client.PullRequests.DismissReview(
			context.Background(),
			gh.owner,
			gh.repo,
			prNum,
			review.GetID(),
			&github.PullRequestReviewDismissalRequest{Message: &message})
		if err != nil {
			return err
		}
	}
	return nil
}

func (gh ghClient) CommentOnPR(prNum int, comment string, args ...interface{}) {
	// In GitHub PRs are a sort of issue, so some operations need to be done on the Issues API
	comment = "🤖 " + fmt.Sprintf(comment, args...)
	prComment := github.IssueComment{Body: &comment}
	_, resp, err := gh.client.Issues.CreateComment(
		context.Background(),
		gh.owner,
		gh.repo,
		prNum,
		&prComment)
	// We don't propagate and just log the error
	if err != nil {
		klog.Errorf("Error commenting on pr %d: %s, response: %v", prNum, err, resp)
	}
}

func (gh ghClient) EnableAutoMerge(prNum int) error {
	// Get the PR to obtain its node_id for GraphQL
	pr, _, err := gh.client.PullRequests.Get(
		context.Background(),
		gh.owner,
		gh.repo,
		prNum)
	if err != nil {
		return err
	}

	// Use GraphQL to enable auto-merge with REBASE method
	mutation := `
		mutation($pullRequestId: ID!, $mergeMethod: PullRequestMergeMethod!) {
			enablePullRequestAutoMerge(input: {
				pullRequestId: $pullRequestId,
				mergeMethod: $mergeMethod
			}) {
				pullRequest {
					id
				}
			}
		}
	`

	variables := map[string]interface{}{
		"pullRequestId": pr.GetNodeID(),
		"mergeMethod":   "REBASE",
	}

	requestBody := map[string]interface{}{
		"query":     mutation,
		"variables": variables,
	}

	jsonBody, err := json.Marshal(requestBody)
	if err != nil {
		return err
	}

	req, err := http.NewRequest("POST", "https://api.github.com/graphql", bytes.NewBuffer(jsonBody))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := gh.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // Ignore error from close

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GraphQL request failed with status %d: %s", resp.StatusCode, string(body))
	}

	// Check for GraphQL errors
	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		return err
	}

	if errors, ok := result["errors"]; ok {
		return fmt.Errorf("GraphQL errors: %v", errors)
	}

	return nil
}

// maxPRFiles is GitHub's hard cap for the "List pull request files" API.
// Results at this size may be truncated, so callers must not treat them as complete.
const maxPRFiles = 3000

func (gh ghClient) ListFiles(prNum int) ([]*github.CommitFile, error) {
	var all []*github.CommitFile
	opt := &github.ListOptions{PerPage: 100}
	for {
		files, resp, err := gh.client.PullRequests.ListFiles(
			context.Background(),
			gh.owner,
			gh.repo,
			prNum,
			opt)
		if err != nil {
			return nil, err
		}
		all = append(all, files...)
		if resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	if len(all) >= maxPRFiles {
		return nil, fmt.Errorf("PR #%d lists %d files (GitHub cap); refusing incomplete file list",
			prNum, len(all))
	}
	return all, nil
}

func (gh ghClient) ListReviews(prNum int) ([]*github.PullRequestReview, error) {
	var all []*github.PullRequestReview
	opt := &github.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := gh.client.PullRequests.ListReviews(
			context.Background(),
			gh.owner,
			gh.repo,
			prNum,
			opt)
		if err != nil {
			return nil, err
		}
		all = append(all, reviews...)
		if resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return all, nil
}

// fetchPRsWithBase: gets a list of pull requests which have an specific branch as base
func (gh ghClient) fetchPRsWithBase(baseBranch string) ([]*github.PullRequest, error) {
	list, _, err := gh.client.PullRequests.List(context.Background(), gh.owner, gh.repo, &github.PullRequestListOptions{
		Base: baseBranch,
	})
	if err != nil {
		klog.Errorf("An error happened while trying to find PRs dependent on branch: %s on repo %s/%s", baseBranch,
			gh.owner, gh.repo)
	}

	return list, err
}

func (gh ghClient) UpdateDependingPRs(prNum int, baseRef string, branchesToDelete []string) error {
	for _, branchName := range branchesToDelete {
		prs, err := gh.fetchPRsWithBase(branchName)
		if err != nil {
			klog.Errorf("Error fetching dependent PRs for %s: %s", branchName, err)
			gh.CommentOnPR(prNum, "Error fetching dependent PRs for %s: %s", branchName, err)
			return err
		}

		for _, dependentPr := range prs {
			gh.CommentOnPR(prNum, "Updating dependent PRs: %s", *dependentPr.HTMLURL)

			// The PR payloadPR has been merged to pr.PullRequest.Base.Ref, so that should be the new base
			// of the dependent PRs
			dependentPr.Base.Ref = &baseRef
			_, _, err := gh.client.PullRequests.Edit(context.Background(), gh.owner, gh.repo,
				*dependentPr.Number, dependentPr)
			if err != nil {
				klog.Errorf("updating dependent PR: %s : %s", *dependentPr.HTMLURL, err)
				gh.CommentOnPR(prNum, "Error updating dependent PRs: %s : %s", *dependentPr.HTMLURL, err)
				return err
			}

			gh.CommentOnPR(*dependentPr.Number,
				"The base of this PR has been updated to %s\nPlease rebase this branch and remove %s related commits",
				baseRef, *dependentPr.HTMLURL)
		}
	}

	return nil
}
