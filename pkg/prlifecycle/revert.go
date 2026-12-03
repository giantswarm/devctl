package prlifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
)

func (r repository) revert(ctx context.Context, q Request) (*github.PullRequest, agentcli.Verdict, error) {
	existing, err := r.openForBranch(ctx, q.Branch)
	if err != nil || existing != nil {
		return existing, agentcli.VerdictListed, err
	}
	base, err := r.DefaultBranch(ctx, r.owner, r.name)
	if err != nil {
		return nil, "", err
	}
	head, _, err := r.BranchHead(ctx, r.owner, r.name, base)
	if err != nil {
		return nil, "", err
	}
	c, resp, err := r.GitHub().Repositories.GetCommit(ctx, r.owner, r.name, q.Commit, &github.ListOptions{PerPage: 1})
	var apiErr *github.ErrorResponse
	missing := resp != nil && resp.StatusCode == http.StatusUnprocessableEntity && errors.As(err, &apiErr) && strings.HasPrefix(apiErr.Message, "No commit found for SHA")
	if missing || (resp != nil && resp.StatusCode == http.StatusNotFound) {
		return nil, "", refused("commit %s does not exist in %s", q.Commit, q.Repository)
	}
	if err != nil {
		return nil, "", err
	}
	reachable, err := r.Reachable(ctx, r.owner, r.name, c.GetSHA(), head)
	if err != nil && !githubclient.IsNotFound(err) {
		return nil, "", err
	}
	if !reachable {
		return nil, "", refused("commit %s is outside the history of %s at %s", c.GetSHA(), base, head)
	}
	if len(c.Parents) == 0 {
		return nil, "", refused("commit %s has no first parent to restore", c.GetSHA())
	}
	parent, _, err := r.GitHub().Git.GetCommit(ctx, r.owner, r.name, c.Parents[0].GetSHA())
	if err != nil {
		return nil, "", err
	}
	body, err := r.revertBody(ctx, c.GetSHA())
	if err != nil {
		return nil, "", err
	}
	title := fmt.Sprintf("Revert \"%s\"", subject(c.GetCommit().GetMessage()))
	// With C as its sole parent and P's tree, undo carries exactly the
	// inverse of C. Merging it onto H applies that change with merge base C.
	undo, _, err := r.GitHub().Git.CreateCommit(ctx, r.owner, r.name, github.Commit{
		Message: &title, Tree: parent.GetTree(), Parents: []*github.Commit{{SHA: c.SHA}},
	}, nil)
	if err != nil {
		return nil, "", err
	}
	_, resp, err = r.GitHub().Git.CreateRef(ctx, r.owner, r.name, github.CreateRef{Ref: "refs/heads/" + q.Branch, SHA: head})
	if err != nil {
		if resp == nil || resp.StatusCode != http.StatusUnprocessableEntity {
			return nil, "", err
		}
		// The branch exists: another caller's pull request, or what a
		// previous call left behind before it opened one.
		pr, findErr := r.openForBranch(ctx, q.Branch)
		if findErr != nil {
			return nil, "", errors.Join(err, findErr)
		}
		if pr != nil {
			return pr, agentcli.VerdictListed, nil
		}
		if err = r.leftover(ctx, q.Branch, head, c.GetSHA(), parent.GetTree().GetSHA(), title); err != nil {
			return nil, "", err
		}
	}
	merged, resp, err := r.GitHub().Repositories.Merge(ctx, r.owner, r.name, github.RepositoryMergeRequest{
		Base: q.Branch, Head: undo.GetSHA(), CommitMessage: &title,
	})
	if err != nil || merged.GetSHA() == "" {
		// Cancellation of the call must not cancel its cleanup.
		clean, cancel := cleanupContext(ctx)
		defer cancel()
		if cleanupErr := r.deleteHead(clean, q.Branch, head); cleanupErr != nil {
			return nil, "", errors.Join(err, fmt.Errorf("cleaning up %s: %w", q.Branch, cleanupErr))
		}
		if resp != nil && resp.StatusCode == http.StatusConflict {
			return nil, VerdictConflict, agentcli.NewExitError(agentcli.ExitNotApplicable, VerdictConflict,
				"reverting %s onto %s conflicts", c.GetSHA(), head)
		}
		if err == nil {
			err = refused("reverting %s produced no change on %s", c.GetSHA(), head)
		}
		return nil, "", err
	}
	pr, verdict, err := r.createPull(ctx, base, q.Branch, title, body, false)
	if err == nil {
		return pr, verdict, nil
	}
	// If GitHub created the PR but its response was lost, keep its branch.
	clean, cancel := cleanupContext(ctx)
	defer cancel()
	found, findErr := r.openForBranch(clean, q.Branch)
	if findErr != nil {
		return nil, "", errors.Join(err, findErr)
	}
	if found != nil {
		return found, agentcli.VerdictListed, nil
	}
	return nil, "", errors.Join(err, r.deleteHead(clean, q.Branch, merged.GetSHA()))
}

// leftover prepares a branch without an open pull request that a previous
// call left behind for this call's merge. At head it is ready. A merge of a
// previous undo of commit (parent commit, tree, the same title) is rebuilt at
// head, so the pull request never carries content this call did not make.
// Anything else is a stale branch, refused and left in place.
func (r repository) leftover(ctx context.Context, branch, head, commit, tree, title string) error {
	ref, _, err := r.GitHub().Git.GetRef(ctx, r.owner, r.name, "heads/"+branch)
	if err != nil {
		return err
	}
	tip := ref.GetObject().GetSHA()
	if tip == head {
		return nil
	}
	merge, _, err := r.GitHub().Git.GetCommit(ctx, r.owner, r.name, tip)
	if err != nil {
		return err
	}
	if len(merge.Parents) == 2 {
		undo, _, err := r.GitHub().Git.GetCommit(ctx, r.owner, r.name, merge.Parents[1].GetSHA())
		if err != nil {
			return err
		}
		if len(undo.Parents) == 1 && undo.Parents[0].GetSHA() == commit && undo.GetTree().GetSHA() == tree &&
			strings.TrimSpace(undo.GetMessage()) == title {
			_, _, err := r.GitHub().Git.UpdateRef(ctx, r.owner, r.name, "heads/"+branch, github.UpdateRef{SHA: head, Force: new(true)})
			return err
		}
	}
	return refused("branch %s exists at %s without an open pull request and holds no revert of %s; name another branch", branch, tip, commit)
}

func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func (r repository) revertBody(ctx context.Context, sha string) (string, error) {
	body := "Reverts commit " + sha + "."
	opts := &github.ListOptions{PerPage: 100}
	for {
		pulls, resp, err := r.GitHub().PullRequests.ListPullRequestsWithCommit(ctx, r.owner, r.name, sha, opts)
		if err != nil {
			return "", err
		}
		for _, pr := range pulls {
			if pr.MergedAt != nil || pr.GetMerged() {
				return body + "\n\nMerged in " + pr.GetHTMLURL(), nil
			}
		}
		if resp.NextPage == 0 {
			return body, nil
		}
		opts.Page = resp.NextPage
	}
}
