package mcpserver_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prmerge/prmergetest"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/prwait/prwaittest"
)

// stepOutputs are CircleCI's workflow jobs by workflow id and failed-step
// output by job number.
type stepOutputs struct {
	jobs   map[string][]circleciclient.Job
	output map[int64]string

	mu   sync.Mutex
	read []string
}

func (s *stepOutputs) ListWorkflowJobs(_ context.Context, workflowID string) ([]circleciclient.Job, error) {
	jobs, ok := s.jobs[workflowID]
	if !ok {
		return nil, fmt.Errorf("workflow %s not found", workflowID)
	}
	return jobs, nil
}

func (s *stepOutputs) FailedStepsOutput(_ context.Context, org, repo string, number int64) (string, error) {
	s.mu.Lock()
	s.read = append(s.read, fmt.Sprintf("%s/%s/%d", org, repo, number))
	s.mu.Unlock()
	output, ok := s.output[number]
	if !ok {
		return "", fmt.Errorf("job %d not found", number)
	}
	return output, nil
}

// nancyURL is the job page CircleCI's GitHub App links go-build's status to.
const nancyURL = "https://app.circleci.com/workflow/wf-1/job/job-1"

// nancyRed is a head whose CircleCI go-build failed, its status linking job
// 77 of giantswarm/devctl by its workflow's and its own id.
func nancyRed() prwaittest.Head {
	status := prwaittest.Status("ci/circleci: go-build", "failure")
	status.TargetURL = new(nancyURL)
	return prwaittest.Head{
		CheckRuns: []*github.CheckRun{prwaittest.CheckRun("test", "completed", "success")},
		Statuses:  []*github.RepoStatus{status},
	}
}

const nancyOutput = "go list -json -deps ./... | nancy sleuth\nk8s.io/client-go v0.37.1: CVE-2026-126533\nexit status 1\n"

// nancyLogs are CircleCI's side of nancyRed.
func nancyLogs() *stepOutputs {
	return &stepOutputs{
		jobs: map[string][]circleciclient.Job{"wf-1": {
			{ID: "job-0", Name: "pin-version", Status: "success", JobNumber: 76, ProjectSlug: "gh/giantswarm/devctl"},
			{ID: "job-1", Name: "go-build", Status: "failed", JobNumber: 77, ProjectSlug: "gh/giantswarm/devctl"},
		}},
		output: map[int64]string{77: nancyOutput},
	}
}

// TestPRWaitFailedLog: with failedLog, a red head's CircleCI job linked by
// its failed status carries the end of its failed steps' output; without
// it, no log is read.
func TestPRWaitFailedLog(t *testing.T) {
	tests := map[string]struct {
		args map[string]any
		want []any
	}{
		"failedLog": {
			args: map[string]any{"failedLog": true},
			want: []any{map[string]any{"name": "ci/circleci: go-build", "source": "circleci", "url": nancyURL, "logTail": "go list -json -deps ./... | nancy sleuth\nk8s.io/client-go v0.37.1: CVE-2026-126533\nexit status 1"}},
		},
		"failedLogLines": {
			args: map[string]any{"failedLog": true, "failedLogLines": 2},
			want: []any{map[string]any{"name": "ci/circleci: go-build", "source": "circleci", "url": nancyURL, "logTail": "k8s.io/client-go v0.37.1: CVE-2026-126533\nexit status 1"}},
		},
		"without failedLog": {
			args: map[string]any{"failedLogLines": 2},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			logs := nancyLogs()
			s := &sources{pr: &prwaittest.GitHub{Heads: []prwaittest.Head{nancyRed()}}, logs: logs}
			c, _ := connect(t, mcpserver.Config{Credentials: person("ghu_person"), Sources: s, Clock: virtual()})
			args := map[string]any{"repository": "giantswarm/devctl", "number": 7}
			for k, v := range tt.args {
				args[k] = v
			}
			_, doc := call(t, c, mcpserver.ToolPRWait, args, "wait-1")
			assertVerdict(t, doc, agentcli.VerdictRed, agentcli.ExitRed)
			got, _ := doc["failedJobs"].([]any)
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("failedJobs:\n got %v\nwant %v", got, tt.want)
			}
			if tt.want == nil && len(logs.read) != 0 {
				t.Errorf("read %v without failedLog", logs.read)
			}
		})
	}
}

// TestFailedLogLinesOutOfRange: failedLogLines outside 1 to
// MaxFailedLogLines is a usage error; the full log stays the CLI's.
func TestFailedLogLinesOutOfRange(t *testing.T) {
	for _, tool := range []string{mcpserver.ToolPRWait, mcpserver.ToolPRMerge} {
		for _, lines := range []int{-1, 0, mcpserver.MaxFailedLogLines + 1} {
			t.Run(fmt.Sprintf("%s %d", tool, lines), func(t *testing.T) {
				s := &sources{pr: &prwaittest.GitHub{Heads: []prwaittest.Head{nancyRed()}}}
				c, _ := connect(t, mcpserver.Config{Credentials: person("ghu_person"), Sources: s, Clock: virtual()})
				_, doc := call(t, c, tool, map[string]any{"repository": "giantswarm/devctl", "number": 7, "failedLog": true, "failedLogLines": lines}, "wait-1")
				assertVerdict(t, doc, agentcli.VerdictUsage, agentcli.ExitUsage)
			})
		}
	}
}

// TestPRMergeFailedLog: a red head is not merged, and with failedLog its
// answer carries the failed job's log.
func TestPRMergeFailedLog(t *testing.T) {
	gh := prmergetest.New(prmergetest.PullRequest("giantswarm", "devctl", 42, "abc123", prmergetest.Login), nancyRed())
	s, _, merge := mergeServer(t, gh, "success")
	s.logs = nancyLogs()

	doc := merge(map[string]any{"failedLog": true, "failedLogLines": 1})
	assertVerdict(t, doc, agentcli.VerdictRed, agentcli.ExitRed)
	jobs, _ := doc["failedJobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["logTail"] != "exit status 1" {
		t.Errorf("failedJobs: %v", doc["failedJobs"])
	}
	if n := len(gh.Merges()); n != 0 {
		t.Errorf("%d merge API requests, want none", n)
	}
}

// TestGitHubSourcesCircleCILogs: the server reads a job's failed steps
// without a credential, and names a private project's job as one it cannot
// read.
func TestGitHubSourcesCircleCILogs(t *testing.T) {
	var steps string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Circle-Token") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s: sent a credential", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v1.1/project/github/giantswarm/public/77":
			_, _ = fmt.Fprintf(w, `{"steps":[{"actions":[{"failed":true,"output_url":%q}]}]}`, steps)
		case "/api/v2/workflow/w-public/job":
			_, _ = fmt.Fprint(w, `{"items":[{"id":"j-1","name":"go-build","status":"failed","job_number":77,"project_slug":"gh/giantswarm/public"}]}`)
		case "/output":
			_, _ = fmt.Fprint(w, `[{"message":"nancy: 2 vulnerable dependencies\n"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	steps = server.URL + "/output"

	g := mcpserver.GitHubSources{Endpoints: agentcli.Endpoints{GitHubAPIURL: server.URL, CircleCIAPIURL: server.URL + "/api/v2"}}
	for name, sources := range map[string]func() (prwait.CircleCIJobs, error){
		"pr_wait": func() (prwait.CircleCIJobs, error) {
			s, err := g.PRWait(context.Background(), "ghu_person", nil)
			return s.CircleCILogs, err
		},
		"pr_merge": func() (prwait.CircleCIJobs, error) {
			s, err := g.PRMerge(context.Background(), "ghu_person", nil)
			return s.CircleCILogs, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs, err := sources()
			if err != nil {
				t.Fatal(err)
			}
			jobs, err := logs.ListWorkflowJobs(context.Background(), "w-public")
			if err != nil || len(jobs) != 1 || jobs[0].JobNumber != 77 || jobs[0].ProjectSlug != "gh/giantswarm/public" {
				t.Errorf("public workflow: %+v, %v", jobs, err)
			}
			if _, err := logs.ListWorkflowJobs(context.Background(), "w-private"); err == nil || !strings.Contains(err.Error(), "private project") {
				t.Errorf("private workflow: want an error naming a private project, got %v", err)
			}
			output, err := logs.FailedStepsOutput(context.Background(), "giantswarm", "public", 77)
			if err != nil || output != "nancy: 2 vulnerable dependencies\n" {
				t.Errorf("public job: %q, %v", output, err)
			}
			_, err = logs.FailedStepsOutput(context.Background(), "giantswarm", "private", 77)
			if err == nil || !strings.Contains(err.Error(), "private project") {
				t.Errorf("private job: want an error naming a private project, got %v", err)
			}
		})
	}
}

// blockingLogs answer only once the call's context ends.
type blockingLogs struct{}

func (blockingLogs) ListWorkflowJobs(ctx context.Context, _ string) ([]circleciclient.Job, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (blockingLogs) FailedStepsOutput(ctx context.Context, _, _ string, _ int64) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// TestPRWaitFailedLogWithinNoProgressTimeout: a log that does not come back
// leaves a call without a progressToken answering red within the
// no-progress timeout, the job carrying a logError.
func TestPRWaitFailedLogWithinNoProgressTimeout(t *testing.T) {
	s := &sources{pr: &prwaittest.GitHub{Heads: []prwaittest.Head{nancyRed()}}, logs: blockingLogs{}}
	// At scale 0.01 the poll's own sleeps take milliseconds, and the
	// no-progress timeout, below agentcli.MinScaledTimeout, is real time.
	const noProgress = time.Second
	clock := agentcli.NewClock(0.01, nil)
	c, _ := connect(t, mcpserver.Config{Credentials: person("ghu_person"), Sources: s, Clock: &clock, NoProgressTimeout: noProgress})

	start := time.Now()
	_, doc := call(t, c, mcpserver.ToolPRWait, map[string]any{"repository": "giantswarm/devctl", "number": 7, "failedLog": true}, nil)
	if took := time.Since(start); took > noProgress+time.Second {
		t.Errorf("the call took %s", took)
	}
	assertVerdict(t, doc, agentcli.VerdictRed, agentcli.ExitRed)
	jobs, _ := doc["failedJobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["logError"] == nil {
		t.Errorf("failedJobs: %v, want the job with a logError", doc["failedJobs"])
	}
}
