package prlifecycle

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

func (r repository) open(ctx context.Context, q Request) (*github.PullRequest, agentcli.Verdict, error) {
	pr, verdict, err := r.openPull(ctx, q)
	if err != nil || q.Assignee == "" {
		return pr, verdict, err
	}
	// A listed pull request gets the assignee too: a retry after a failed
	// assignment finishes it.
	return pr, verdict, r.assign(ctx, pr, q.Assignee)
}

func (r repository) openPull(ctx context.Context, q Request) (*github.PullRequest, agentcli.Verdict, error) {
	existing, err := r.openForBranch(ctx, q.Branch)
	if err != nil || existing != nil {
		return existing, agentcli.VerdictListed, err
	}
	head, resp, err := r.GitHub().Repositories.GetBranch(ctx, r.owner, r.name, q.Branch, 0)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil, "", agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "no branch %s in %s", q.Branch, q.Repository)
	}
	if err != nil {
		return nil, "", err
	}
	base, err := r.DefaultBranch(ctx, r.owner, r.name)
	if err != nil {
		return nil, "", err
	}
	comparison, _, err := r.GitHub().Repositories.CompareCommits(ctx, r.owner, r.name, base, head.GetCommit().GetSHA(), &github.ListOptions{PerPage: 1})
	if err != nil {
		return nil, "", err
	}
	if comparison.GetAheadBy() == 0 {
		return nil, "", refused("branch %s has no commits ahead of %s", q.Branch, base)
	}
	title := subject(head.GetCommit().GetCommit().GetMessage())
	body := "Opened by devctl."
	if q.Issue != "" {
		owner, repo, number, err := parseIssue(q.Issue)
		if err != nil {
			return nil, "", err
		}
		issue, _, err := r.GitHub().Issues.Get(ctx, owner, repo, number)
		if err != nil {
			return nil, "", err
		}
		title, body = issue.GetTitle(), "Towards "+q.Issue+"\n\n"+body
	}
	return r.createPull(ctx, base, q.Branch, title, body, q.Draft)
}

// assign adds login to pr's assignees unless it is one. GitHub drops a login
// that may not be assigned without an error, which is a refusal.
func (r repository) assign(ctx context.Context, pr *github.PullRequest, login string) error {
	assigned := func(users []*github.User) bool {
		return slices.ContainsFunc(users, func(u *github.User) bool { return strings.EqualFold(u.GetLogin(), login) })
	}
	if assigned(pr.Assignees) {
		return nil
	}
	issue, _, err := r.GitHub().Issues.AddAssignees(ctx, r.owner, r.name, pr.GetNumber(), []string{login})
	if err != nil {
		return err
	}
	if !assigned(issue.Assignees) {
		return refused("GitHub did not assign %s to pull request #%d: the login may not be assigned in %s/%s", login, pr.GetNumber(), r.owner, r.name)
	}
	return nil
}

func (r repository) ready(ctx context.Context, number int) (*github.PullRequest, error) {
	pr, err := r.PullRequest(ctx, r.owner, r.name, number)
	if err != nil {
		return nil, err
	}
	if pr.GetState() != openState || pr.GetMerged() || pr.MergedAt != nil {
		return pr, refused("pull request #%d is %s", number, pr.GetState())
	}
	if pr.GetDraft() {
		if err := r.MarkPullRequestReadyForReview(ctx, pr.GetNodeID()); err != nil {
			return pr, err
		}
		pr.Draft = new(false)
	}
	return pr, nil
}

func (r repository) close(ctx context.Context, q Request) (*github.PullRequest, error) {
	pr, err := r.PullRequest(ctx, r.owner, r.name, q.Number)
	if err != nil {
		return nil, err
	}
	if pr.GetMerged() || pr.MergedAt != nil {
		return pr, refused("pull request #%d is merged", q.Number)
	}
	if pr.GetState() == openState {
		if q.Comment != "" {
			if err := r.comment(ctx, pr, q.Comment); err != nil {
				return pr, err
			}
		}
		pr, _, err = r.GitHub().PullRequests.Edit(ctx, r.owner, r.name, q.Number, &github.PullRequest{State: new("closed")})
		if err != nil {
			return nil, err
		}
		if pr.GetMerged() || pr.MergedAt != nil {
			return pr, refused("pull request #%d is merged", q.Number)
		}
	}
	head := pr.GetHead()
	if q.KeepBranch || !strings.EqualFold(head.GetRepo().GetFullName(), q.Repository) {
		return pr, nil
	}
	// On a retry after closing, the name might have been reused.
	return pr, r.deleteHead(ctx, head.GetRef(), head.GetSHA())
}

func (r repository) comment(ctx context.Context, pr *github.PullRequest, body string) error {
	// A previous call may have posted its reason before the close failed.
	if pr.GetComments() > 0 {
		comments, err := r.IssueComments(ctx, r.owner, r.name, pr.GetNumber())
		if err != nil {
			return err
		}
		if slices.ContainsFunc(comments, func(c *github.IssueComment) bool { return c.GetBody() == body }) {
			return nil
		}
	}
	_, _, err := r.GitHub().Issues.CreateComment(ctx, r.owner, r.name, pr.GetNumber(), github.IssueCommentRequest{Body: body})
	return err
}

// deleteHead removes only the branch at the expected commit. GitHub also
// returns 422 for protected refs, so only a confirmed missing ref is success.
func (r repository) deleteHead(ctx context.Context, branch, sha string) error {
	refName := "heads/" + branch
	ref, resp, err := r.GitHub().Git.GetRef(ctx, r.owner, r.name, refName)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if sha == "" || ref.GetObject().GetSHA() != sha {
		return refused("branch %s moved from %s, leaving it in place", branch, sha)
	}
	_, err = r.GitHub().Git.DeleteRef(ctx, r.owner, r.name, refName)
	return err
}
