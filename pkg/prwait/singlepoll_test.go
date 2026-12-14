package prwait

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/giantswarm/devctl/v8/e2e/mock/sequence"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// Test_New_singlePollTimeout: a zero timeout is the default for a wait that
// polls on, and stays zero for a single poll; a negative one is refused.
func Test_New_singlePollTimeout(t *testing.T) {
	gh := gitHubGreen()
	h := start(t, gh, sequence.Routes{}, false, time.Minute)
	for _, tc := range []struct {
		single  bool
		timeout time.Duration
		want    time.Duration
	}{
		{single: false, timeout: 0, want: DefaultTimeout},
		{single: true, timeout: 0, want: 0},
		{single: true, timeout: 20 * time.Second, want: 20 * time.Second},
	} {
		w, err := New(Config{GitHub: h.waiter.github, Timeout: tc.timeout, SinglePoll: tc.single})
		if err != nil {
			t.Fatal(err)
		}
		if w.timeout != tc.want || w.singlePoll != tc.single {
			t.Errorf("single %v, timeout %s: got timeout %s, single %v", tc.single, tc.timeout, w.timeout, w.singlePoll)
		}
	}
	if _, err := New(Config{GitHub: h.waiter.github, Timeout: -time.Second}); err == nil {
		t.Error("a negative timeout was accepted")
	}
}

// Test_Wait_singlePoll: one evaluation answers its verdict, and pending,
// not timeout, while the head is undecided; no second poll is made.
func Test_Wait_singlePoll(t *testing.T) {
	for name, tc := range map[string]struct {
		runs    sequence.Response
		code    int
		verdict agentcli.Verdict
	}{
		"pending":  {runs: checkRuns(run("go-build", "in_progress", "")), code: agentcli.ExitTimeout, verdict: agentcli.VerdictPending},
		"green":    {runs: checkRuns(run("go-build", "completed", "success")), code: agentcli.ExitOK, verdict: ""},
		"red":      {runs: checkRuns(run("go-build", "completed", "failure")), code: agentcli.ExitRed, verdict: agentcli.VerdictRed},
		"no reads": {runs: sequence.Response{Status: 502}, code: agentcli.ExitTimeout, verdict: agentcli.VerdictPending},
	} {
		t.Run(name, func(t *testing.T) {
			gh := gitHubGreen()
			// A second poll would read green.
			gh[runsPath] = []sequence.Response{tc.runs, checkRuns(run("go-build", "completed", "success"))}
			if tc.runs.Status != 0 {
				gh[runsPath] = []sequence.Response{tc.runs}
			}
			h := startWith(t, gh, sequence.Routes{}, false, 0, 2)
			h.waiter.singlePoll = true

			result, err := h.waiter.Wait(context.Background(), "o", "r", 42)
			if code := exitCode(err); code != tc.code || tc.verdict != "" && verdict(err) != tc.verdict {
				t.Fatalf("want exit %d %s, got %d %s: %v", tc.code, tc.verdict, code, verdict(err), err)
			}
			if got := count(h, runsPath); got > 2 {
				t.Errorf("the check runs were read %d times, want one poll", got)
			}
			if tc.verdict == agentcli.VerdictPending && name == "pending" && len(result.Unfinished) == 0 {
				t.Errorf("a pending head names nothing unfinished: %+v", result)
			}
		})
	}
}

// Test_Wait_singlePollKeepsTheCause: a pending answer for a read that went
// unanswered keeps the cause in its chain, for the caller to read.
func Test_Wait_singlePollKeepsTheCause(t *testing.T) {
	gh := gitHubGreen()
	gh[runsPath] = []sequence.Response{{Status: 502}}
	h := startWith(t, gh, sequence.Routes{}, false, 0, 1)
	h.waiter.singlePoll = true
	_, err := h.waiter.Wait(context.Background(), "o", "r", 42)
	var exhausted *agentcli.RetriesExhaustedError
	if verdict(err) != agentcli.VerdictPending || !errors.As(err, &exhausted) {
		t.Fatalf("want pending caused by the unanswered read, got %s: %v", verdict(err), err)
	}
}

const (
	repoPath   = "GET /repos/o/r"
	branchPath = "GET /repos/o/r/branches/main"
)

func repository() sequence.Response {
	return body(map[string]any{"full_name": "o/r", "default_branch": "main"})
}

func branch(head string, committed time.Time) sequence.Response {
	return body(map[string]any{"name": "main", "commit": map[string]any{
		"sha":    head,
		"commit": map[string]any{"committer": map[string]any{"date": committed.UTC().Format(time.RFC3339)}},
	}})
}

// Test_WaitCommit: the head of the default branch is judged without a
// pull request and without required contexts.
func Test_WaitCommit(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	for name, tc := range map[string]struct {
		runs    sequence.Response
		single  bool
		code    int
		verdict agentcli.Verdict
	}{
		"green":          {runs: checkRuns(run("go-build", "completed", "success")), code: agentcli.ExitOK, verdict: agentcli.VerdictGreen},
		"red":            {runs: checkRuns(run("go-build", "completed", "failure")), code: agentcli.ExitRed, verdict: agentcli.VerdictRed},
		"pending":        {runs: checkRuns(run("go-build", "in_progress", "")), single: true, code: agentcli.ExitTimeout, verdict: agentcli.VerdictPending},
		"timeout polled": {runs: checkRuns(run("go-build", "in_progress", "")), code: agentcli.ExitTimeout, verdict: agentcli.VerdictTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			gh := gitHubGreen()
			gh[repoPath] = []sequence.Response{repository()}
			gh[branchPath] = []sequence.Response{branch(sha, old)}
			gh[runsPath] = []sequence.Response{tc.runs}
			h := start(t, gh, sequence.Routes{}, false, time.Minute)
			h.waiter.singlePoll = tc.single
			h.waiter.commits = h.waiter.github.(Commits)

			result, err := h.waiter.WaitCommit(context.Background(), "o", "r", "", "")
			if code := exitCode(err); code != tc.code {
				t.Fatalf("want exit %d, got %d: %v", tc.code, code, err)
			}
			if err != nil && verdict(err) != tc.verdict {
				t.Errorf("want %s, got %s: %v", tc.verdict, verdict(err), err)
			}
			if result.Ref != "main" || result.HeadSHA != sha || result.Number != 0 || result.BaseRef != "" {
				t.Errorf("want the head of main judged on main, got %+v", result)
			}
			if got := count(h, "GET /repos/o/r/branches/main/protection"); got != 0 {
				t.Errorf("the branch protection was read %d times: a commit has no required context", got)
			}
		})
	}
}

// Test_WaitCommit_registering: a commit younger than the registration
// grace without any run of its own is pending, not green.
func Test_WaitCommit_registering(t *testing.T) {
	gh := gitHubGreen()
	gh[repoPath] = []sequence.Response{repository()}
	gh[branchPath] = []sequence.Response{branch(sha, time.Now())}
	gh[runsPath] = []sequence.Response{checkRuns()}
	h := start(t, gh, sequence.Routes{}, false, time.Minute)
	h.waiter.singlePoll = true
	h.waiter.commits = h.waiter.github.(Commits)

	_, err := h.waiter.WaitCommit(context.Background(), "o", "r", "main", "")
	if verdict(err) != agentcli.VerdictPending {
		t.Fatalf("want pending, got %s: %v", verdict(err), err)
	}
}

// count is how many requests of "METHOD /path", whatever their query, the
// GitHub mock received.
func count(h *harness, key string) int {
	n := 0
	for _, r := range h.github.Requests() {
		if r.Method+" "+r.Path == key {
			n++
		}
	}
	return n
}
