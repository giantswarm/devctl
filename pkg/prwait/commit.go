package prwait

import (
	"context"
	"fmt"
	"time"

	"github.com/google/go-github/v93/github"
)

// WaitCommit is Wait for a commit without a pull request: the head of
// branch ref, or the commit sha when it is set, judged on ref (the
// repository's default branch when ref is empty). It applies Wait's rules
// with no required context, as nothing guards a commit that is already on
// its branch: every check run, status, Actions run and CircleCI job of the
// commit finishes without failing. The registration grace counts from the
// commit's committer date. A head of ref that moves under the wait is
// followed, as Wait follows a pull request's head; a commit named by sha
// never moves. Config.Commits is required.
func (w *Waiter) WaitCommit(ctx context.Context, owner, repo, ref, sha string) (*Result, error) {
	result := newResult(owner, repo)
	result.Ref, result.HeadSHA = ref, sha
	if w.commits == nil {
		return result, fmt.Errorf("%T.Commits must not be empty for a commit's wait", Config{})
	}
	h := &head{required: []string{}}
	// The repository is read once: its default branch, and whether it is a
	// template.
	var repository *github.Repository
	err := w.loop(ctx, h, result, func(ctx context.Context) (*evaluation, error) {
		if repository == nil {
			r, err := w.commits.Repository(ctx, owner, repo)
			if err != nil {
				return nil, err
			}
			repository = r
			if result.Ref == "" {
				result.Ref = r.GetDefaultBranch()
			}
		}
		return w.pollCommit(ctx, owner, repo, sha, repository.GetIsTemplate(), h, result)
	}, nil)
	return result, err
}

// pollCommit reads the commit and everything of it, and evaluates it.
func (w *Waiter) pollCommit(ctx context.Context, owner, repo, fixed string, template bool, h *head, result *Result) (*evaluation, error) {
	ref := result.Ref
	sha, committed, err := w.commitHead(ctx, owner, repo, ref, fixed)
	if err != nil {
		return nil, err
	}
	if h.sha != "" && h.sha != sha {
		result.Warnings = append(result.Warnings, fmt.Sprintf("the head of %s changed from %s to %s during the wait", ref, h.sha, sha))
	}
	if h.sha != sha {
		h.sha, h.decided, h.circleci, h.circleJobs = sha, false, nil, nil
		result.HeadSHA = sha
	}
	if !h.decided {
		if err := w.decideCircleCI(ctx, owner, repo, ref, template, h, result); err != nil {
			return nil, err
		}
	}

	s, err := w.readHead(ctx, owner, repo, h, result)
	if err != nil {
		return nil, err
	}
	e := evaluate(s)
	e.quietFor = w.clock.Now().Sub(committed)
	w.awaitRegistration(e)
	// A verdict is only valid if the branch still names the commit whose
	// checks were evaluated.
	if fixed == "" && e.decided(w) {
		current, _, err := w.commitHead(ctx, owner, repo, ref, "")
		if err != nil {
			return nil, err
		}
		if current != sha {
			return nil, errHeadChanged
		}
	}
	result.Checks, result.Actions, result.CircleCI, result.AcceptedRed = e.checks, e.actions, e.circleci, e.acceptedRed
	return e, nil
}

// commitHead is the commit fixed with its committer date, or the head of
// branch ref when fixed is empty.
func (w *Waiter) commitHead(ctx context.Context, owner, repo, ref, fixed string) (string, time.Time, error) {
	if fixed == "" {
		return w.commits.BranchHead(ctx, owner, repo, ref)
	}
	committed, err := w.commits.CommitTime(ctx, owner, repo, fixed)
	return fixed, committed, err
}
