package prmerge

import (
	"context"
	"fmt"
	"regexp"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// Approval binds a merge to a reviewed commit. The zero value leaves the
// waiter free to follow later pushes. BaseSHA and Check require HeadSHA.
type Approval struct {
	HeadSHA string
	BaseSHA string
	// Check runs once after CI and the built-in checks, just before the
	// single merge attempt. Any error refuses the merge.
	Check func(context.Context, MergeTarget) error
}

// MergeTarget describes the pull request and policy seen after the wait.
type MergeTarget struct {
	Repository string
	Number     int
	HeadSHA    string
	BaseSHA    string
	BaseRef    string
	Author     string
	Caller     string
	Team       string
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Validate checks the approval and incompatible merge options before the
// first request, including when the CLI starts a detached merge.
func (a Approval) Validate(updateBranch bool, acceptRed []string, dispatch *Dispatch) error {
	switch {
	case a.HeadSHA == "":
		if a.BaseSHA != "" || a.Check != nil {
			return fmt.Errorf("--expected-base and --before-merge require --expected-head")
		}
	case !fullSHA.MatchString(a.HeadSHA):
		return fmt.Errorf("--expected-head requires a full lowercase commit SHA")
	case a.BaseSHA != "" && !fullSHA.MatchString(a.BaseSHA):
		return fmt.Errorf("--expected-base requires a full lowercase commit SHA")
	case updateBranch || len(acceptRed) > 0 || dispatch != nil:
		return fmt.Errorf("--expected-head excludes --update-branch, --accept-red and workflow dispatch (including %s)", EnvDispatch)
	}
	return nil
}

// Check both the waiter's verdict and the latest pull request. A later push
// can pass CI, or a head can change back after CI judged another commit.
func (a Approval) match(pr *github.PullRequest, result *Result, baseRef string) error {
	if a.HeadSHA == "" {
		return nil
	}
	switch {
	case pr.GetHead().GetSHA() != a.HeadSHA:
		return agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused,
			"expected head %s, got %s", a.HeadSHA, pr.GetHead().GetSHA())
	case result.HeadSHA != a.HeadSHA || result.BaseRef != baseRef:
		return agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused,
			"expected CI on %s against %s, got %s against %s", a.HeadSHA, baseRef, result.HeadSHA, result.BaseRef)
	case pr.GetBase().GetRef() != baseRef:
		return agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused,
			"base branch changed from %s to %s", baseRef, pr.GetBase().GetRef())
	case a.BaseSHA != "" && pr.GetBase().GetSHA() != a.BaseSHA:
		return agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused,
			"expected base %s, got %s", a.BaseSHA, pr.GetBase().GetSHA())
	}
	return nil
}
