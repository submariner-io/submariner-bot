package pullrequest

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/go-playground/webhooks/v6/github"
	"k8s.io/klog"

	"github.com/submariner-io/submariner-bot/pkg/config/repoconfig"
	"github.com/submariner-io/submariner-bot/pkg/ghclient"
	"github.com/submariner-io/submariner-bot/pkg/git"
)

// NOTE: this has been disabled in code for just in case we think it'd valuable to enable later
const enableVersionBranches = false

func Handle(pr github.PullRequestPayload) error {
	logPullRequestInfo(&pr)
	gh, err := ghclient.New(pr.Repository.Owner.Login, pr.Repository.Name)
	if err != nil {
		klog.Errorf("creating github client: %s", err)
		return err
	}

	gitRepo, err := git.New(pr.PullRequest.Base.Repo.FullName, pr.PullRequest.Base.Repo.SSHURL)
	if err != nil {
		klog.Errorf("creating git object: %s", err)
		return err
	}

	gitRepo.Lock()
	defer gitRepo.Unlock()

	switch pr.Action {
	case "opened":
		return openOrSync(gitRepo, &pr, gh)
	case "synchronize":
		return openOrSync(gitRepo, &pr, gh)
	case "closed":
		// TODO: if closed and pr.PullRequest.Merged == true, look for existing PR's pointing to the
		// merged version and change the base to "master" or pr.PullRequest.Base.Ref
		return closeBranches(gitRepo, &pr, gh)
	case "reopened":
		// TODO: when re-opened it would be ideal to recover the previous branches, how?
		return openOrSync(gitRepo, &pr, gh)
	}

	return nil
}

func logPullRequestInfo(pr *github.PullRequestPayload) {
	klog.Infof("PR %d %s: %s", pr.Number, pr.Action, pr.PullRequest.Title)
	klog.Infof("  user: %s", pr.PullRequest.User.Login)
	klog.Infof("   head      ssh: %s", pr.PullRequest.Head.Repo.SSHURL)
	klog.Infof("          branch: %s", pr.PullRequest.Head.Ref)
	klog.Infof("            name: %s", pr.PullRequest.Head.Repo.FullName)
	klog.Infof("   base      ssh: %s", pr.PullRequest.Base.Repo.SSHURL)
	klog.Infof("          branch: %s", pr.PullRequest.Base.Repo.FullName)
	klog.Infof("            name: %s", pr.PullRequest.Base.Ref)
}

func isDependabotPR(pr *github.PullRequestPayload) bool {
	// Check if the PR author is dependabot
	// GitHub's Dependabot can appear as either "dependabot[bot]" or "dependabot-preview[bot]"
	login := pr.PullRequest.User.Login
	return login == "dependabot[bot]" || login == "dependabot-preview[bot]" || login == "dependabot"
}

func isKonfluxBotPR(pr *github.PullRequestPayload) bool {
	// Check if the PR author is Red Hat Konflux bot
	login := pr.PullRequest.User.Login
	return login == "red-hat-konflux-kflux-prd-rh02[bot]" || login == "red-hat-konflux-kflux-prd-rh02"
}

func isSubmarinerBotPR(pr *github.PullRequestPayload) bool {
	// Check if the PR author is submariner-bot
	login := pr.PullRequest.User.Login
	return login == "submariner-bot" || login == "submariner-bot[bot]"
}

func isBotPR(pr *github.PullRequestPayload) bool {
	// Check if the PR is from a bot that should have auto-merge enabled
	return isDependabotPR(pr) || isKonfluxBotPR(pr) || isSubmarinerBotPR(pr)
}

func isGitHubActionsUpdatePR(pr *github.PullRequestPayload, gh ghclient.GH) bool {
	// Check if this is a PR targeting the devel branch
	if pr.PullRequest.Base.Ref != "devel" {
		return false
	}

	// Get the list of files changed in the PR
	files, err := gh.ListFiles(int(pr.Number))
	if err != nil {
		klog.Errorf("Error listing files for PR #%d: %s", pr.Number, err)
		return false
	}

	// Check if all changed files are GitHub Actions workflow files
	if len(files) == 0 {
		return false
	}

	for _, file := range files {
		// Check if the file is in .github/workflows/ directory
		if !strings.HasPrefix(file.GetFilename(), ".github/workflows/") {
			return false
		}
		// Check if it's a YAML file
		if !strings.HasSuffix(file.GetFilename(), ".yml") && !strings.HasSuffix(file.GetFilename(), ".yaml") {
			return false
		}
	}

	return true
}

// evaluateAutoApprove reports whether the PR matches auto-approve rules.
// A non-nil error means the check could not be completed (the permission lookup or ListFiles failed);
// nothing is approved then, and an earlier approval is withdrawn on synchronize.
func evaluateAutoApprove(config *repoconfig.BotConfig, pr *github.PullRequestPayload, gh ghclient.GH) (bool, error) {
	if config == nil || config.AutoApprove == nil || len(config.AutoApprove.OnlyPaths) == 0 {
		return false, nil
	}

	// Only PRs from a branch in this repository by an author with write access are eligible.
	if pr.PullRequest.Head.Repo.FullName != pr.PullRequest.Base.Repo.FullName {
		klog.Infof("PR #%d is from fork %q, not eligible for auto-approve", pr.Number, pr.PullRequest.Head.Repo.FullName)
		return false, nil
	}

	login := pr.PullRequest.User.Login

	permission, err := gh.GetPermission(login)
	if err != nil {
		return false, err
	}

	if permission != "admin" && permission != "write" {
		klog.Infof("PR #%d author %q has %q permission, not eligible for auto-approve", pr.Number, login, permission)
		return false, nil
	}

	files, err := gh.ListFiles(int(pr.Number))
	if err != nil {
		return false, err
	}

	if len(files) == 0 {
		return false, nil
	}

	for _, file := range files {
		if !pathMatchesAny(file.GetFilename(), config.AutoApprove.OnlyPaths) {
			return false, nil
		}
		// Renames must also have the source path under only-paths (avoid moving
		// an out-of-scope file into an allowed path to gain auto-approve).
		if prev := file.GetPreviousFilename(); prev != "" {
			if !pathMatchesAny(prev, config.AutoApprove.OnlyPaths) {
				return false, nil
			}
		}
	}

	return true, nil
}

func pathMatchesAny(filename string, patterns []string) bool {
	for _, pattern := range patterns {
		if pathMatches(filename, pattern) {
			return true
		}
	}
	return false
}

func pathMatches(filename, pattern string) bool {
	switch {
	case strings.HasSuffix(pattern, "/*"):
		prefix := strings.TrimSuffix(pattern, "*")
		return strings.HasPrefix(filename, prefix)
	case strings.HasSuffix(pattern, "/"):
		return strings.HasPrefix(filename, pattern)
	case filename == pattern:
		return true
	default:
		matched, err := path.Match(pattern, filename)
		return err == nil && matched
	}
}

// reconcilePathAutoApprove approves or withdraws path-based auto-approvals.
// A failed config read leaves existing approvals alone. A successful read with
// auto-approve missing/empty is a confirmed disable and withdraws on synchronize.
func reconcilePathAutoApprove(pr *github.PullRequestPayload, gh ghclient.GH, config *repoconfig.BotConfig, configErr error) {
	prNum := int(pr.Number)

	if configErr != nil {
		// Incomplete config load — do not dismiss; retry on a later event.
		return
	}

	autoApproveEnabled := config != nil && config.AutoApprove != nil && len(config.AutoApprove.OnlyPaths) > 0
	if !autoApproveEnabled {
		if pr.Action == "synchronize" {
			klog.Infof("PR #%d auto-approve disabled in base config; dismissing bot approvals", prNum)
			if err := gh.DismissOwnApprovals(prNum); err != nil {
				klog.Errorf("Error while dismissing auto-approve on PR #%d: %s", prNum, err)
			}
		}
		return
	}

	match, evalErr := evaluateAutoApprove(config, pr, gh)
	if evalErr != nil {
		// Stale reviews are not dismissed automatically on the protected branches, so an earlier approval
		// would stay valid for content that could not be checked. Withdraw it; the next push approves
		// again if the PR matches.
		klog.Errorf("Auto-approve evaluation failed for PR #%d: %s", prNum, evalErr)
	}

	if match && evalErr == nil {
		if pr.Action == "opened" || pr.Action == "synchronize" {
			klog.Infof("Auto-approving PR #%d at %s: all changed files match only-paths",
				prNum, pr.PullRequest.Head.Sha)
			if err := gh.ApprovePR(prNum, pr.PullRequest.Head.Sha); err != nil {
				klog.Errorf("Error while auto-approving PR #%d: %s", prNum, err)
			}
		}
		return
	}
	if pr.Action == "synchronize" {
		klog.Infof("PR #%d no longer matches auto-approve rules; dismissing bot approvals", prNum)
		if err := gh.DismissOwnApprovals(prNum); err != nil {
			klog.Errorf("Error while dismissing auto-approve on PR #%d: %s", prNum, err)
		}
	}
}

func openOrSync(gitRepo *git.Git, pr *github.PullRequestPayload, gh ghclient.GH) error {
	prNum := int(pr.Number)

	config, configErr := repoconfig.Read(gitRepo, pr.PullRequest.Base.Sha)
	if configErr != nil {
		klog.Infof("Error reading bot config: %s", configErr)
	}

	readyToReviewMsg := ""
	if config != nil && config.LabelApproved != nil {
		// Add ready-to-test label for Dependabot and Konflux bot PRs when opened
		if pr.Action == "opened" && (isDependabotPR(pr) || isKonfluxBotPR(pr)) {
			label := *config.LabelApproved.Label
			klog.Infof("Adding label %s to PR #%d from %s", label, prNum, pr.PullRequest.User.Login)
			err := gh.AddLabel(prNum, label)
			if err != nil {
				klog.Errorf("Error while adding label %s to PR #%d from %s: %s", label, prNum, pr.PullRequest.User.Login, err)
			}
		} else {
			readyToReviewMsg += fmt.Sprintf("\n🚀 Full E2E won't run until the %q label is applied. "+
				"I will add it automatically once the PR has %d approvals, or you can add it manually.",
				*config.LabelApproved.Label, *config.LabelApproved.Approvals)
		}
	}

	if pr.Action == "opened" && (isSubmarinerBotPR(pr) || (isDependabotPR(pr) && isGitHubActionsUpdatePR(pr, gh))) {
		klog.Infof("Triggering CodeRabbit review for PR #%d from %s", prNum, pr.PullRequest.User.Login)
		gh.CommentOnPR(prNum, "@coderabbitai review")
	}

	if pr.Action == "opened" && isBotPR(pr) {
		klog.Infof("Enabling auto-merge and approving PR #%d from %s", prNum, pr.PullRequest.User.Login)
		err := gh.EnableAutoMerge(prNum)
		if err != nil {
			klog.Errorf("Error while enabling auto-merge for PR #%d from %s: %s", prNum, pr.PullRequest.User.Login, err)
		}

		err = gh.ApprovePR(prNum, pr.PullRequest.Head.Sha)
		if err != nil {
			klog.Errorf("Error while approving PR #%d from %s: %s", prNum, pr.PullRequest.User.Login, err)
		}
	} else if !isBotPR(pr) {
		reconcilePathAutoApprove(pr, gh, config, configErr)
	}

	// If the pull request is coming from a local branch
	if pr.PullRequest.Base.Repo.FullName == pr.PullRequest.Head.Repo.FullName {
		// We only comment if the PR isn't from a bot, to avoid affecting their behaviour
		// (e.g. dependabot stops maintaining PRs automatically if they're commented)
		if pr.Action == "opened" && pr.PullRequest.User.Type != "Bot" {
			gh.CommentOnPR(prNum, "I see this PR is using the local branch workflow, ignoring it on my side, have fun!"+readyToReviewMsg)
		}
		return nil
	}

	err := gitRepo.EnsureAndFetch(pr.PullRequest.User.Login, pr.PullRequest.Head.Repo.SSHURL)
	if err != nil {
		klog.Errorf("git remote setup failed: %s", err)
		return err
	}

	branches, err := gitRepo.GetBranches()
	if err != nil {
		klog.Errorf("Error getting branches for origin repo")
		return nil
	}

	versionBranch := getVersionBranch(pr, branches)

	err = gitRepo.CreateBranch(versionBranch, pr.PullRequest.Head.Sha)
	if err != nil {
		return err
	}

	var infoMsg string
	if branches[versionBranch] == nil {
		infoMsg = fmt.Sprintf("Created branch: %s %s", versionBranch, readyToReviewMsg)
		klog.Info(infoMsg)
	}

	if err = gitRepo.Push(versionBranch); err != nil {
		klog.Errorf("Error pushing origin with the new branch: %s", err)
		gh.CommentOnPR(prNum, "I had an issue pushing the updated branch: %s", err)
		return err
	}

	if infoMsg != "" {
		gh.CommentOnPR(prNum, infoMsg)
	}

	klog.Infof("Pushed branch: %s", versionBranch)
	return err
}

func getVersionBranch(pr *github.PullRequestPayload, branches git.Branches) string {
	if enableVersionBranches {
		return getNextVersionBranch(pr, branches)
	} else {
		return versionedBranch(pr)
	}
}

func getNextVersionBranch(pr *github.PullRequestPayload, branches git.Branches) string {
	existing := filterVersionBranches(pr, branches)

	num := 0
	for _, branch := range existing {
		parts := strings.Split(branch, "/")
		if numBr, _ := strconv.Atoi(parts[len(parts)-1]); numBr > num {
			num = numBr
		}
	}
	return fmt.Sprintf(versionedBranchFmt(pr), num+1)
}

func closeBranches(gitRepo *git.Git, prPayload *github.PullRequestPayload, gh ghclient.GH) error {
	prNum := int(prPayload.Number)
	err := gitRepo.EnsureAndFetch(prPayload.PullRequest.User.Login, prPayload.PullRequest.Head.Repo.SSHURL)
	if err != nil {
		klog.Errorf("git remote setup failed: %s", err)
		return err
	}

	branches, err := gitRepo.GetBranches()
	if err != nil {
		klog.Errorf("Error getting branches for origin repo")
		return nil
	}

	branchesToDelete := filterVersionBranches(prPayload, branches)
	klog.Infof("Deleting branches: %v", branchesToDelete)

	if err = gh.UpdateDependingPRs(prNum, prPayload.PullRequest.Base.Ref, branchesToDelete); err != nil {
		return err
	}

	if err = gitRepo.DeleteRemoteBranches(branchesToDelete); err != nil {
		klog.Errorf("Something happened removing branches: %s", err)
	} else {
		gh.CommentOnPR(prNum, "Closed branches: %s", branchesToDelete)
	}
	return err
}

func filterVersionBranches(pr *github.PullRequestPayload, branches git.Branches) []string {
	branchesToDelete := []string{}
	verBase := versionedBranch(pr) + "/"
	verBranch := versionedBranch(pr)
	for branch := range branches {
		if strings.HasPrefix(branch, verBase) || branch == verBranch {
			branchesToDelete = append(branchesToDelete, branch)
		}
	}
	return branchesToDelete
}

func versionedBranchFmt(pr *github.PullRequestPayload) string {
	return versionedBranch(pr) + "/%d"
}

func versionedBranch(pr *github.PullRequestPayload) string {
	return fmt.Sprintf("z_pr%d/%s/%s", pr.Number, pr.PullRequest.Head.User.Login, pr.PullRequest.Head.Ref)
}
