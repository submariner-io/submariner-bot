package pullrequest

import (
	"errors"
	"testing"

	"github.com/go-playground/webhooks/v6/github"
	gogithub "github.com/google/go-github/v28/github"

	"github.com/submariner-io/submariner-bot/pkg/config/repoconfig"
)

type fakeGH struct {
	permission    string
	permissionErr error
	files         []string
	listErr       error
	previousNames map[string]string
	approvedAt    []string
	dismissed     int
	permLookups   []string
	listCalls     int
}

func (f *fakeGH) AddLabel(int, string) error { return nil }
func (f *fakeGH) ApprovePR(_ int, commitID string) error {
	f.approvedAt = append(f.approvedAt, commitID)
	return nil
}
func (f *fakeGH) CommentOnPR(int, string, ...interface{})        {}
func (f *fakeGH) DismissOwnApprovals(int) error                  { f.dismissed++; return nil }
func (f *fakeGH) EnableAutoMerge(int) error                      { return nil }
func (f *fakeGH) UpdateDependingPRs(int, string, []string) error { return nil }

func (f *fakeGH) GetPermission(login string) (string, error) {
	f.permLookups = append(f.permLookups, login)
	return f.permission, f.permissionErr
}

func (f *fakeGH) ListFiles(int) ([]*gogithub.CommitFile, error) {
	f.listCalls++

	if f.listErr != nil {
		return nil, f.listErr
	}

	files := make([]*gogithub.CommitFile, 0, len(f.files))
	for _, name := range f.files {
		file := &gogithub.CommitFile{Filename: gogithub.String(name)}
		if previous, ok := f.previousNames[name]; ok {
			file.PreviousFilename = gogithub.String(previous)
		}
		files = append(files, file)
	}
	return files, nil
}

func (f *fakeGH) ListReviews(int) ([]*gogithub.PullRequestReview, error) { return nil, nil }

func newPR(author, base, head string) *github.PullRequestPayload {
	pr := &github.PullRequestPayload{Number: 7}
	pr.PullRequest.User.Login = author
	pr.PullRequest.Base.Ref = base
	pr.PullRequest.Head.Sha = head
	pr.PullRequest.Base.Repo.FullName = "submariner-io/releases"
	pr.PullRequest.Head.Repo.FullName = "submariner-io/releases"
	return pr
}

func newConfig() *repoconfig.BotConfig {
	config := &repoconfig.BotConfig{}
	config.AutoApprove = &struct {
		OnlyPaths []string `yaml:"only-paths"`
	}{OnlyPaths: []string{"docs/*", "README.md"}}

	return config
}

// evalOK returns the match result, treating an evaluation error as no match.
func evalOK(config *repoconfig.BotConfig, pr *github.PullRequestPayload, gh *fakeGH) bool {
	match, err := evaluateAutoApprove(config, pr, gh)
	return match && err == nil
}

func TestEvaluateAutoApprove(t *testing.T) {
	tests := []struct {
		name string
		gh   *fakeGH
		base string
		want bool
	}{
		{"write author, matching files", &fakeGH{permission: "write", files: []string{"docs/a.md", "README.md"}}, "devel", true},
		{"admin author, matching files", &fakeGH{permission: "admin", files: []string{"docs/a.md"}}, "devel", true},
		{"read author", &fakeGH{permission: "read", files: []string{"docs/a.md"}}, "devel", false},
		{"no permission", &fakeGH{permission: "none", files: []string{"docs/a.md"}}, "devel", false},
		{"permission lookup fails", &fakeGH{permissionErr: errors.New("boom"), files: []string{"docs/a.md"}}, "devel", false},
		{"file outside only-paths", &fakeGH{permission: "write", files: []string{"docs/a.md", "main.go"}}, "devel", false},
		{"no files", &fakeGH{permission: "write"}, "devel", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOK(newConfig(), newPR("someone", tt.base, "abc"), tt.gh)
			if got != tt.want {
				t.Errorf("evaluateAutoApprove() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEvaluateAutoApproveForkPR(t *testing.T) {
	gh := &fakeGH{permission: "write", files: []string{"docs/a.md"}}
	pr := newPR("someone", "devel", "abc")
	pr.PullRequest.Head.Repo.FullName = "someone/releases"

	if evalOK(newConfig(), pr, gh) {
		t.Error("evaluateAutoApprove() = true for a PR from a fork, want false")
	}
}

func TestEvaluateAutoApproveRename(t *testing.T) {
	t.Run("rename from outside only-paths is not approved", func(t *testing.T) {
		gh := &fakeGH{permission: "write", files: []string{"docs/a.md"}, previousNames: map[string]string{"docs/a.md": "main.go"}}
		if evalOK(newConfig(), newPR("someone", "devel", "abc"), gh) {
			t.Error("evaluateAutoApprove() = true for a rename out of main.go, want false")
		}
	})

	t.Run("rename within only-paths is approved", func(t *testing.T) {
		gh := &fakeGH{permission: "write", files: []string{"docs/b.md"}, previousNames: map[string]string{"docs/b.md": "docs/a.md"}}
		if !evalOK(newConfig(), newPR("someone", "devel", "abc"), gh) {
			t.Error("evaluateAutoApprove() = false for a rename within docs/, want true")
		}
	})

}

func TestEvaluateAutoApproveChecksAuthorBeforeListingFiles(t *testing.T) {
	read := &fakeGH{permission: "read", files: []string{"docs/a.md"}}
	if evalOK(newConfig(), newPR("someone", "devel", "abc"), read) {
		t.Error("evaluateAutoApprove() = true for a read-only author, want false")
	}

	if len(read.permLookups) != 1 || read.permLookups[0] != "someone" || read.listCalls != 0 {
		t.Errorf("lookups = %v, file listings = %d, want the author looked up once and no file listing",
			read.permLookups, read.listCalls)
	}

	fork := &fakeGH{permission: "write", files: []string{"docs/a.md"}}
	pr := newPR("someone", "devel", "abc")
	pr.PullRequest.Head.Repo.FullName = "someone/releases"

	if evalOK(newConfig(), pr, fork) {
		t.Error("evaluateAutoApprove() = true for a fork PR, want false")
	}

	if len(fork.permLookups) != 0 || fork.listCalls != 0 {
		t.Errorf("fork PR cost %d lookups and %d file listings, want none", len(fork.permLookups), fork.listCalls)
	}
}

func TestEvaluateAutoApproveReportsLookupErrors(t *testing.T) {
	gh := &fakeGH{permissionErr: errors.New("boom"), files: []string{"docs/a.md"}}

	match, err := evaluateAutoApprove(newConfig(), newPR("someone", "devel", "abc"), gh)
	if err == nil || match {
		t.Errorf("evaluateAutoApprove() = %v, %v, want false and an error for a failed permission lookup", match, err)
	}

	if gh.listCalls != 0 {
		t.Errorf("listed files %d times after a failed permission lookup, want 0", gh.listCalls)
	}

	gh = &fakeGH{permission: "write", listErr: errors.New("boom")}

	match, err = evaluateAutoApprove(newConfig(), newPR("someone", "devel", "abc"), gh)
	if err == nil || match {
		t.Errorf("evaluateAutoApprove() = %v, %v, want false and an error for a failed file listing", match, err)
	}
}

func TestHandlePathAutoApprove(t *testing.T) {
	tests := []struct {
		name          string
		action        string
		gh            *fakeGH
		fork          bool
		wantApprovals []string
		wantDismissed int
	}{
		{"opened and matching approves at head", "opened", &fakeGH{permission: "write", files: []string{"docs/a.md"}}, false, []string{"abc"}, 0},
		{"synchronize and matching approves at head", "synchronize", &fakeGH{permission: "write", files: []string{"docs/a.md"}}, false, []string{"abc"}, 0},
		{"opened by read-only author does not approve", "opened", &fakeGH{permission: "read", files: []string{"docs/a.md"}}, false, nil, 0},
		{"opened from fork does not approve", "opened", &fakeGH{permission: "write", files: []string{"docs/a.md"}}, true, nil, 0},
		{"opened with other files does not approve", "opened", &fakeGH{permission: "write", files: []string{"main.go"}}, false, nil, 0},
		{"opened with failed lookup does not approve", "opened", &fakeGH{permissionErr: errors.New("boom")}, false, nil, 0},
		{"synchronize with other files dismisses", "synchronize", &fakeGH{permission: "write", files: []string{"main.go"}}, false, nil, 1},
		{"synchronize from read-only author dismisses", "synchronize", &fakeGH{permission: "read", files: []string{"docs/a.md"}}, false, nil, 1},
		{"synchronize from fork dismisses", "synchronize", &fakeGH{permission: "write", files: []string{"docs/a.md"}}, true, nil, 1},
		{"synchronize with failed permission lookup dismisses", "synchronize", &fakeGH{permissionErr: errors.New("boom")}, false, nil, 1},
		{"synchronize with failed file listing dismisses", "synchronize", &fakeGH{permission: "write", listErr: errors.New("boom")}, false, nil, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := newPR("someone", "devel", "abc")
			pr.Action = tt.action

			if tt.fork {
				pr.PullRequest.Head.Repo.FullName = "someone/releases"
			}

			reconcilePathAutoApprove(pr, tt.gh, newConfig(), nil)

			if len(tt.gh.approvedAt) != len(tt.wantApprovals) ||
				(len(tt.wantApprovals) > 0 && tt.gh.approvedAt[0] != tt.wantApprovals[0]) {
				t.Errorf("approved at %v, want %v", tt.gh.approvedAt, tt.wantApprovals)
			}

			if tt.gh.dismissed != tt.wantDismissed {
				t.Errorf("dismissed %d times, want %d", tt.gh.dismissed, tt.wantDismissed)
			}
		})
	}
}
