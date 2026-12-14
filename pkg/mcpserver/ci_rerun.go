package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
)

// The commit-scoped GitHub Actions retry tools.
const (
	ToolCIRerun       = "ci_rerun"
	ToolCIRerunStatus = "ci_rerun_status"
)

func ciRerunTool() mcp.Tool {
	return mcp.NewTool(ToolCIRerun,
		mcp.WithDescription("Retry the latest failed GitHub Actions runs of a commit once they all finished. A workflow whose newest attempt is a rerun still running or started within the last hour is answered, not rerun again. "+
			"Answers started (exit 0) with an opaque handle for ci_rerun_status, sha, repository, runs and skipped; pending (2) while a run of the commit is still going: call again later; not_applicable (3) if nothing can be retried; or refused (5)."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("sha", mcp.Required(), mcp.Description("The full 40-character SHA of the commit whose workflows to retry.")),
		mcp.WithBoolean("fromFailed", mcp.DefaultBool(true), mcp.Description("Retry failed jobs and their dependents. Set false to retry whole workflows.")),
		writes(false),
	)
}

func ciRerunStatusTool() mcp.Tool {
	return mcp.NewTool(ToolCIRerunStatus,
		mcp.WithDescription("Read each GitHub Actions attempt in a ci_rerun handle once. Answers with sha, repository, runs and verdict pending (exit 2), green (0) or red (1). An invalid handle is refused (7)."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("handle", mcp.Required(), mcp.Description("The handle returned by ci_rerun.")),
		readOnly(),
	)
}

type runAttempt struct {
	ID      int64 `json:"id"`
	Attempt int   `json:"attempt"`
}

type rerunHandle struct {
	Repository string       `json:"repository"`
	SHA        string       `json:"sha"`
	Runs       []runAttempt `json:"runs"`
}

type startedRun struct {
	runAttempt
	Name string `json:"name"`
	URL  string `json:"url"`
}

type skippedRun struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type rerunDocument struct {
	agentcli.Envelope
	Repository string       `json:"repository"`
	SHA        string       `json:"sha"`
	Handle     string       `json:"handle"`
	Runs       []startedRun `json:"runs"`
	Skipped    []skippedRun `json:"skipped"`
}

func (s *Server) ciRerun(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := rerunDocument{
		Envelope:   agentcli.NewEnvelope("ci rerun", time.Now()),
		Repository: request.GetString("repository", ""),
		SHA:        request.GetString("sha", ""),
		Runs:       []startedRun{},
		Skipped:    []skippedRun{},
	}
	err := s.startRerun(ctx, request, &doc)
	return answer(&doc, "started", err)
}

// rerunClient uses the same identity and GitHub API root as commit_wait.
func (s *Server) rerunClient(ctx context.Context, transport http.RoundTripper) (*githubclient.Client, error) {
	token, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return nil, err
	}
	sources, err := s.sources.PRWait(ctx, token, transport)
	if err == nil && sources.Client == nil {
		return nil, errors.New("the server has no GitHub client for workflow runs")
	}
	return sources.Client, err
}

// runCompleted is the status of a workflow run attempt that finished.
const runCompleted = "completed"

// fullSHA is a full commit id: GitHub's head_sha filter matches no less.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (s *Server) startRerun(ctx context.Context, request mcp.CallToolRequest, doc *rerunDocument) error {
	owner, repo, err := ownerRepo(doc.Repository)
	if err != nil {
		return err
	}
	if !fullSHA.MatchString(doc.SHA) {
		return agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "expected a full 40-character commit SHA, got %q", doc.SHA)
	}
	fromFailed := true
	if value, supplied := request.GetArguments()["fromFailed"]; supplied {
		var ok bool
		if fromFailed, ok = value.(bool); !ok {
			return agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "fromFailed must be a boolean")
		}
	}
	client, err := s.rerunClient(ctx, nil)
	if err != nil {
		return err
	}
	runs, err := client.WorkflowRunsForSHA(ctx, owner, repo, doc.SHA)
	if err != nil {
		return rerunRequestError(err)
	}
	handle := rerunHandle{Repository: doc.Repository, SHA: doc.SHA}
	var candidates []*github.WorkflowRun
	var running []string
	for _, run := range prwait.LatestWorkflowRuns(runs) {
		switch {
		case s.recentRerun(run):
			// A replay, or a repair within the hour, answers the attempt
			// already started instead of starting another.
			attempt := runAttempt{ID: run.GetID(), Attempt: run.GetRunAttempt()}
			handle.Runs = append(handle.Runs, attempt)
			doc.Runs = append(doc.Runs, startedRun{attempt, run.GetName(), run.GetHTMLURL()})
			doc.Warn(fmt.Sprintf("%s (run %d) already runs attempt %d, a rerun started within the last hour; no new attempt", run.GetName(), run.GetID(), run.GetRunAttempt()))
		case run.GetStatus() != runCompleted:
			running = append(running, fmt.Sprintf("%s (run %d) is %s", run.GetName(), run.GetID(), run.GetStatus()))
			doc.Skipped = append(doc.Skipped, skippedRun{run.GetName(), run.GetStatus()})
		case !rerunnable(run.GetConclusion()):
			doc.Skipped = append(doc.Skipped, skippedRun{run.GetName(), run.GetConclusion()})
		default:
			candidates = append(candidates, run)
		}
	}
	// A run still going may yet fail, and GitHub reruns only finished runs:
	// the commit's runs settle first.
	if len(handle.Runs) == 0 && len(running) > 0 {
		return agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "%s; call again once they finish", strings.Join(running, "; "))
	}
	if len(handle.Runs) == 0 && len(candidates) == 0 {
		doc.externalFailures(ctx, client, owner, repo)
		return agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "no failed GitHub Actions workflow to rerun for %s", doc.SHA)
	}

	rerun := client.GitHub().Actions.RerunFailedJobsByID
	if !fromFailed {
		rerun = client.GitHub().Actions.RerunWorkflowByID
	}
	var refusals []error
	for _, run := range candidates {
		if _, err := rerun(ctx, owner, repo, run.GetID()); err != nil {
			err = rerunRequestError(err)
			doc.Skipped = append(doc.Skipped, skippedRun{run.GetName(), err.Error()})
			// The handle keeps the failed attempt: the status answers red
			// while it stands, not green for the runs GitHub took.
			handle.Runs = append(handle.Runs, runAttempt{ID: run.GetID(), Attempt: run.GetRunAttempt()})
			refusals = append(refusals, fmt.Errorf("%s: %w", run.GetName(), err))
			continue
		}
		attempt := runAttempt{ID: run.GetID(), Attempt: run.GetRunAttempt() + 1}
		handle.Runs = append(handle.Runs, attempt)
		doc.Runs = append(doc.Runs, startedRun{attempt, run.GetName(), run.GetHTMLURL()})
	}
	if len(doc.Runs) == 0 {
		return errors.Join(refusals...)
	}
	if len(refusals) > 0 {
		doc.Warn(fmt.Sprintf("not rerun, kept at its failed attempt in the handle: %v", errors.Join(refusals...)))
	}
	b, err := json.Marshal(handle)
	if err == nil {
		doc.Handle = base64.RawURLEncoding.EncodeToString(b)
	}
	return err
}

// recentRerun says whether run's newest attempt is a rerun still going or
// started within the last hour.
func (s *Server) recentRerun(run *github.WorkflowRun) bool {
	return run.GetRunAttempt() > 1 && (run.GetStatus() != runCompleted || s.clock.Now().Sub(run.GetRunStartedAt().Time) < time.Hour)
}

func rerunRequestError(err error) error {
	var api *github.ErrorResponse
	var primary *github.RateLimitError
	var secondary *github.AbuseRateLimitError
	switch {
	case errors.As(err, &primary) || errors.As(err, &secondary):
		return agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictTimeout, "%v; call again after the reset", err)
	case errors.As(err, &api) && api.Response != nil && api.Response.StatusCode >= 400 && api.Response.StatusCode < 500:
		return agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused, "%v", err)
	}
	return agentcli.NewExitError(agentcli.ExitRemoteError, agentcli.VerdictRemoteError, "%v", err)
}

func rerunnable(conclusion string) bool {
	switch conclusion {
	case "failure", "timed_out", "cancelled", "startup_failure":
		return true
	}
	return false
}

// CircleCI can report through either a check run or a commit status.
func (doc *rerunDocument) externalFailures(ctx context.Context, client *githubclient.Client, owner, repo string) {
	add := func(name, app string) {
		reason := "managed outside GitHub Actions"
		if strings.Contains(strings.ToLower(app+" "+name), "circleci") {
			reason = "use devctl ci rerun"
		}
		doc.Skipped = append(doc.Skipped, skippedRun{name, reason})
	}
	checks, err := client.CheckRunsForRef(ctx, owner, repo, doc.SHA)
	if err != nil {
		doc.Warn(err.Error())
	}
	for _, check := range checks {
		if check.GetApp().GetSlug() != "github-actions" && rerunnable(check.GetConclusion()) {
			add(check.GetName(), check.GetApp().GetSlug())
		}
	}
	statuses, err := client.CommitStatuses(ctx, owner, repo, doc.SHA)
	if err != nil {
		doc.Warn(err.Error())
	}
	for _, status := range statuses {
		if status.GetState() == "failure" || status.GetState() == "error" {
			add(status.GetContext(), status.GetTargetURL())
		}
	}
}

type observedRun struct {
	startedRun
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type rerunStatusDocument struct {
	agentcli.Envelope
	Repository string        `json:"repository"`
	SHA        string        `json:"sha"`
	Runs       []observedRun `json:"runs"`
}

func decodeRerunHandle(value, repository string) (rerunHandle, error) {
	var h rerunHandle
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || json.Unmarshal(b, &h) != nil || !fullSHA.MatchString(h.SHA) || len(h.Runs) == 0 {
		return h, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictRefused, "invalid ci_rerun handle")
	}
	if !strings.EqualFold(h.Repository, repository) {
		return h, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictRefused, "the handle belongs to %q, expected %q", h.Repository, repository)
	}
	seen := map[int64]bool{}
	for _, run := range h.Runs {
		if run.ID <= 0 || run.Attempt < 1 || seen[run.ID] {
			return h, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictRefused, "invalid run or attempt in ci_rerun handle")
		}
		seen[run.ID] = true
	}
	return h, nil
}

func (s *Server) ciRerunStatus(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := rerunStatusDocument{
		Envelope:   agentcli.NewEnvelope("ci rerun status", time.Now()),
		Repository: request.GetString("repository", ""),
		Runs:       []observedRun{},
	}
	lane, err := s.pollRerun(ctx, request, &doc)
	meta := s.meta(ctx, lane, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictGreen, err)
	return withMeta(result, meta), err
}

func (s *Server) pollRerun(ctx context.Context, request mcp.CallToolRequest, doc *rerunStatusDocument) (*laneCall, error) {
	owner, repo, err := ownerRepo(doc.Repository)
	if err != nil {
		return nil, err
	}
	h, err := decodeRerunHandle(request.GetString("handle", ""), doc.Repository)
	if err != nil {
		return nil, err
	}
	doc.SHA = h.SHA
	lane, err := s.laneCall(request, owner, doc.Repository+"@"+doc.SHA, true)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.noProgressTimeout)
	defer cancel()
	client, err := s.rerunClient(ctx, lane.retrying(s.clock, nil, doc.Warn))
	if err != nil {
		return lane, err
	}
	var pending, failed string
	for _, attempt := range h.Runs {
		run, _, err := client.GitHub().Actions.GetWorkflowRunAttempt(ctx, owner, repo, attempt.ID, attempt.Attempt, nil)
		if err != nil {
			var outcome agentcli.ExitCoder
			if errors.As(err, &outcome) {
				return lane, err
			}
			return lane, agentcli.NewExitError(agentcli.ExitUnavailable, agentcli.VerdictUnavailable, "reading run %d attempt %d: %v", attempt.ID, attempt.Attempt, err)
		}
		if run.GetHeadSHA() != h.SHA {
			return lane, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictRefused, "run %d belongs to commit %s, expected %s", attempt.ID, run.GetHeadSHA(), h.SHA)
		}
		doc.Runs = append(doc.Runs, observedRun{startedRun{attempt, run.GetName(), run.GetHTMLURL()}, run.GetStatus(), run.GetConclusion()})
		if run.GetStatus() != runCompleted {
			pending = fmt.Sprintf("%s (run %d) is %s", run.GetName(), attempt.ID, run.GetStatus())
			continue
		}
		switch run.GetConclusion() {
		case "success", "neutral", "skipped":
		default:
			failed = fmt.Sprintf("%s (run %d) concluded %s", run.GetName(), attempt.ID, run.GetConclusion())
		}
	}
	if pending != "" {
		return lane, agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "%s", pending)
	}
	if failed != "" {
		return lane, agentcli.NewExitError(agentcli.ExitRed, agentcli.VerdictRed, "%s", failed)
	}
	return lane, nil
}
