package prmerge_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prmerge"
	"github.com/giantswarm/devctl/v8/pkg/prmerge/prmergetest"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/prwait/prwaittest"
)

type approvalGitHub struct {
	*prmergetest.GitHub
	queued       bool
	duringWait   func(*github.PullRequest)
	loseResponse bool
	attempts     int
	readBack     bool
}

func (g *approvalGitHub) PullRequest(ctx context.Context, owner, repo string, number int) (*github.PullRequest, error) {
	if g.attempts > 0 {
		g.readBack = true
	}
	return g.GitHub.PullRequest(ctx, owner, repo, number)
}

func (g *approvalGitHub) MergeQueueRequired(context.Context, string, string, string) (bool, error) {
	if g.duringWait != nil {
		g.duringWait(g.PR)
	}
	return g.queued, nil
}

func (g *approvalGitHub) MergePullRequest(ctx context.Context, owner, repo string, number int, opts githubclient.MergeOptions) (string, error) {
	g.attempts++
	if g.loseResponse {
		return "", errors.New("connection reset")
	}
	return g.GitHub.MergePullRequest(ctx, owner, repo, number, opts)
}

func TestMergeApproval(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	other := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name                               string
		queued, optOut, veto, loseResponse bool
		initial                            func(*github.PullRequest)
		duringWait                         func(*github.PullRequest)
		wantChecks, wantAttempts           int
	}{
		{name: "case 0 reviewed commit", wantChecks: 1, wantAttempts: 1},
		{name: "case 1 wrong head", initial: func(pr *github.PullRequest) { pr.Head.SHA = &other }},
		{name: "case 2 wrong base", initial: func(pr *github.PullRequest) { pr.Base.SHA = &other }},
		{name: "case 3 pushed during CI", duringWait: func(pr *github.PullRequest) { pr.Head.SHA = &other }},
		{name: "case 4 base advanced", duringWait: func(pr *github.PullRequest) { pr.Base.SHA = &other }},
		{name: "case 5 retargeted", duringWait: func(pr *github.PullRequest) { pr.Base.Ref = new("other") }},
		{name: "case 6 merge queue", queued: true},
		{name: "case 7 opted out during CI", optOut: true},
		{name: "case 8 final check refused", veto: true, wantChecks: 1},
		{name: "case 9 no retry after a lost response", loseResponse: true, wantChecks: 1, wantAttempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := prmergetest.PullRequest("giantswarm", "repo", 42, head, prmergetest.Login)
			pr.Base.SHA = &base
			if tc.initial != nil {
				tc.initial(pr)
			}
			gh := &approvalGitHub{
				GitHub: prmergetest.New(pr, prwaittest.Head{CheckRuns: []*github.CheckRun{prwaittest.CheckRun("test", "completed", "success")}}),
				queued: tc.queued, duringWait: tc.duringWait, loseResponse: tc.loseResponse,
			}
			gh.MergeCommitSHA = strings.Repeat("d", 40)
			var checks, policies int
			check := func(_ context.Context, target prmerge.MergeTarget) error {
				checks++
				want := prmerge.MergeTarget{
					Repository: "giantswarm/repo", Number: 42, HeadSHA: head, BaseSHA: base, BaseRef: "main",
					Author: prmergetest.Login, Caller: prmergetest.Login, Team: "team-test",
				}
				if target != want || policies != 2 || gh.attempts != 0 {
					t.Fatalf("check got %+v after %d policy reads and %d writes", target, policies, gh.attempts)
				}
				if tc.veto {
					return errors.New("approval withdrawn")
				}
				return nil
			}
			m, err := prmerge.New(prmerge.Config{
				Wait:     prwait.Config{GitHub: gh, Clock: agentcli.NewVirtualClock(time.Now())},
				Approval: prmerge.Approval{HeadSHA: head, BaseSHA: base, Check: check},
				Policy: func(ctx context.Context, owner, repo string) (prmerge.Verdict, error) {
					policies++
					return prmergetest.Policy(tc.optOut && policies > 1)(ctx, owner, repo)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Merge(t.Context(), "giantswarm", "repo", 42)
			if gh.attempts != tc.wantAttempts || checks != tc.wantChecks {
				t.Fatalf("got %d attempts and %d checks, want %d and %d: %v", gh.attempts, checks, tc.wantAttempts, tc.wantChecks, err)
			}
			switch {
			case tc.loseResponse:
				if !gh.readBack || err == nil || !strings.Contains(err.Error(), "connection reset") {
					t.Fatalf("expected a PR read and the merge error, got read=%t, %v", gh.readBack, err)
				}
			case tc.wantAttempts == 0:
				if agentcli.Exit(err) != agentcli.ExitRefused {
					t.Fatalf("expected refusal, got %v", err)
				}
			default:
				if calls := gh.Merges(); err != nil || len(calls) != 1 || calls[0].HeadSHA != head {
					t.Fatalf("expected one merge of the reviewed head, got %v, %v", calls, err)
				}
			}
		})
	}
}
