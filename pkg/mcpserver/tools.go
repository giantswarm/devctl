package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mergejob"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
)

// The tools' names.
const (
	ToolPRWait        = "pr_wait"
	ToolPRMergeStatus = "pr_merge_status"
	ToolReleaseWait   = "release_wait"
)

// progressDescription is what a blocking tool's description says about the
// progressToken, for a server whose no-progress timeout is noProgress.
func progressDescription(noProgress time.Duration) string {
	return "Call it with a progressToken; it reports progress until its verdict. " +
		fmt.Sprintf("Without one it answers within %s with the verdict reached by then, timeout (exit 2) while still pending: call it again to go on. ", noProgress)
}

// singlePollDescription is what a wait's timeout of 0s does.
func singlePollDescription(noProgress time.Duration) string {
	return fmt.Sprintf("How long the wait may take, a Go duration (30m, 1h); at most 55m. Default 30m. "+
		"0s answers after one poll, within %s: the verdict, or pending (exit 2) while the outcome is undecided or could not be read this time; "+
		"for the organization's principal, _meta[io.giantswarm.devctl/pollAfterMs] says when to poll again.", noProgress)
}

func prWaitTool(noProgress time.Duration) mcp.Tool {
	return mcp.NewTool(ToolPRWait,
		mcp.WithDescription("Wait until a pull request's head is green, red, or cannot become green as it is, in one call: devctl pr wait. "+
			progressDescription(noProgress)+
			"With timeout 0s it answers after one poll instead. "+
			"With failedLog, a red verdict also reads why: failedJobs[{name, source, url, logTail, logError}] carry the end of each failed job's log. "+
			"Answers devctl's document: verdict green, red, timeout, pending, not_applicable, required_missing, approval_required, no_checks or auth_required, and its exitCode."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithInteger("number", mcp.Required(), mcp.Description("The pull request's number.")),
		mcp.WithString("timeout", mcp.Description(singlePollDescription(noProgress))),
		mcp.WithBoolean("failedLog", mcp.Description(failedLogDescription)),
		mcp.WithInteger("failedLogLines", mcp.Description(failedLogLinesDescription)),
		readOnly(),
	)
}

func (s *Server) prWait(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := prwait.NewDocument(time.Now())
	lane, err := s.runPRWait(ctx, request, &doc)
	meta := s.meta(ctx, lane, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictGreen, err)
	return withMeta(result, meta), err
}

// runPRWait waits as request asks into doc, and returns the call's lane,
// the principal's.
func (s *Server) runPRWait(ctx context.Context, request mcp.CallToolRequest, doc *prwait.Document) (*laneCall, error) {
	owner, repo, err := repository(request)
	if err != nil {
		return nil, err
	}
	number := request.GetInt("number", 0)
	doc.Repository, doc.Number = owner+"/"+repo, number
	if number <= 0 {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "number must be a pull request's number, got %d", number)
	}
	timeout, single, err := s.waitTimeoutOf(request, ToolPRWait, doc.Warn)
	if err != nil {
		return nil, err
	}
	failedLogLines, err := failedLogLinesOf(request)
	if err != nil {
		return nil, err
	}
	subject := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	lane, err := s.laneCall(request, owner, subject, single)
	if err != nil {
		return nil, err
	}
	githubToken, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return nil, err
	}
	doc.Identity = identityApp
	return lane, s.keepAlive(ctx, progressToken(request), subject, func(progress *agentcli.Progress) error {
		sources, err := s.sources.PRWait(ctx, githubToken, lane.retrying(s.clock, progress, doc.Warn))
		if err != nil {
			return err
		}
		waiter, err := prwait.New(prwait.Config{
			GitHub:  sources.GitHub,
			Rate:    sources.Rate,
			Entries: sources.Entries,
			// The server holds no CircleCI credential.
			CircleCIFromStatuses: true,
			CircleCILogs:         sources.CircleCILogs,
			FailedLogLines:       failedLogLines,
			Clock:                s.clock,
			Progress:             progress,
			Timeout:              timeout,
			SinglePoll:           single,
		})
		if err != nil {
			return err
		}
		result, err := waiter.Wait(ctx, owner, repo, number)
		doc.Take(result)
		return err
	})
}

// What failedLog and failedLogLines do, in pr_wait and pr_merge.
const (
	failedLogDescription = "On a red verdict, read the log of each failed GitHub Actions job and of each CircleCI job a failed commit status links, once, into failedJobs[].logTail; a green or pending head reads no log. " +
		"CircleCI logs are read without a token, a public project's alone: a private project's job carries logError instead. Default false."
	failedLogLinesDescription = "How many lines of each failed job's log failedLog keeps, 1 to 500, each line up to 4 KiB. Default 50."
)

// MaxFailedLogLines is the most lines of a failed job's log a call keeps:
// the server holds every tail of a call in memory, and the full log stays
// the CLI's (devctl pr wait --failed-log --failed-log-lines 0).
const MaxFailedLogLines = 500

// failedLogLinesOf is the prwait.Config.FailedLogLines of the call's
// failedLog and failedLogLines, as --failed-log and --failed-log-lines.
func failedLogLinesOf(request mcp.CallToolRequest) (int, error) {
	if !request.GetBool("failedLog", false) {
		return 0, nil
	}
	lines := request.GetInt("failedLogLines", prwait.DefaultFailedLogLines)
	if lines < 1 || lines > MaxFailedLogLines {
		return 0, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage,
			"failedLogLines must be 1 to %d, got %d; the full log is devctl pr wait --failed-log --failed-log-lines 0's", MaxFailedLogLines, lines)
	}
	return lines, nil
}

// waitTimeoutOf is the timeout of a wait tool's call and whether it is a
// single poll: 0s is one, bounded by the no-progress timeout; any other
// timeout is bounded as a wait without a progressToken is (warn names
// that).
func (s *Server) waitTimeoutOf(request mcp.CallToolRequest, tool string, warn func(string)) (time.Duration, bool, error) {
	if arg := request.GetString("timeout", ""); arg != "" {
		if timeout, err := time.ParseDuration(arg); err == nil && timeout == 0 {
			return s.noProgressTimeout, true, nil
		}
	}
	timeout, err := timeoutOf(request, DefaultTimeout)
	if err != nil {
		return 0, false, err
	}
	return s.bound(progressToken(request), tool, timeout, warn), false, nil
}

func prMergeStatusTool() mcp.Tool {
	return mcp.NewTool(ToolPRMergeStatus,
		mcp.WithDescription("Read a merge this devctl server runs, by its handle, or list them without one: devctl pr merge status. "+
			"Answers devctl's document: the merge's own exit code and verdict once it ended, verdict running while it runs."),
		mcp.WithString("handle", mcp.Description("The merge's handle; empty lists every merge.")),
		readOnly(),
	)
}

func (s *Server) prMergeStatus(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := mergejob.NewStatusDocument(time.Now())
	// It reads no GitHub, but answers only a caller a grant names.
	if _, err := s.credentials.GitHubToken(ctx); err != nil {
		return answer(&doc, agentcli.VerdictGreen, err)
	}
	ok, err := mergejob.ReadStatus(s.merges, request.GetString("handle", ""), &doc)
	return answer(&doc, ok, err)
}

func releaseWaitTool(noProgress time.Duration, app bool) mcp.Tool {
	catalog := "Also wait for the chart in its catalog's index."
	if app {
		catalog = "Catalog indexes are not read through pro's lane. Leave false."
	}
	return mcp.NewTool(ToolReleaseWait,
		mcp.WithDescription("Wait until a release's images and charts are pullable and its tag pipeline is green, in one call: devctl release wait. "+
			"Name exactly one of version and pr. "+progressDescription(noProgress)+
			"Answers devctl's document: verdict available, ci_failed, pending, timeout, not_applicable, no_release, ambiguous_release, status_failed or auth_required, and its exitCode."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("version", mcp.Description("The release's version, vX.Y.Z or X.Y.Z.")),
		mcp.WithInteger("pr", mcp.Description("The merged pull request whose release to wait for.")),
		mcp.WithString("timeout", mcp.Description(singlePollDescription(noProgress))),
		mcp.WithBoolean("catalog", mcp.Description(catalog)),
		mcp.WithArray("images", mcp.WithStringItems(), mcp.Description("Images to wait for besides the ones the repository declares.")),
		mcp.WithArray("charts", mcp.WithStringItems(), mcp.Description("Charts to wait for besides the ones the repository declares.")),
		readOnly(),
	)
}

func (s *Server) releaseWait(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := releasewait.Document{
		Envelope: agentcli.NewEnvelope(releasewait.Command, time.Now()),
		Result:   releasewait.NewResult(request.GetString("repository", "")),
	}
	if s.app != nil {
		doc.Identity = identityApp
		if request.GetBool("catalog", false) {
			return answer(&doc, agentcli.VerdictAvailable, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "catalog is unavailable through pro's lane"))
		}
	}
	meta, err := s.observeRelease(ctx, request, "", doc.Warn, func(ctx context.Context, w releaseObservation, progress *agentcli.Progress) error {
		sources, err := s.sources.ReleaseWait(ctx, w.token, w.lane.retrying(s.clock, progress, doc.Warn))
		if err != nil {
			return err
		}
		waiter, err := releasewait.New(releasewait.Config{
			Owner:                w.owner,
			Repo:                 w.repo,
			Version:              w.version,
			PR:                   w.pr,
			Timeout:              w.timeout,
			SinglePoll:           w.single,
			Catalog:              request.GetBool("catalog", false),
			Images:               request.GetStringSlice("images", nil),
			Charts:               request.GetStringSlice("charts", nil),
			GitHub:               sources.GitHub,
			Entries:              sources.Entries,
			Rate:                 sources.Rate,
			CircleCIFromStatuses: true,
			Registry:             sources.Registry,
			CatalogIndex:         sources.CatalogIndex,
			Endpoints:            s.endpoints,
			Clock:                s.clock,
			Progress:             progress,
			Warn:                 doc.Warn,
		})
		if err != nil {
			return err
		}
		return waiter.Wait(ctx, &doc.Result)
	})
	result, err := answer(&doc, agentcli.VerdictAvailable, err)
	return withMeta(result, meta), err
}

// releaseObservation is the release and poll budget shared by both waits.
type releaseObservation struct {
	owner, repo, version, token string
	pr                          int
	timeout                     time.Duration
	single                      bool
	lane                        *laneCall
}

func (s *Server) observeRelease(ctx context.Context, request mcp.CallToolRequest, installation string, warn func(string), poll func(context.Context, releaseObservation, *agentcli.Progress) error) (map[string]any, error) {
	owner, repo, err := repository(request)
	if err != nil {
		return nil, err
	}
	version, pr := request.GetString("version", ""), request.GetInt("pr", 0)
	if (version == "") == (pr == 0) || pr < 0 {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "name exactly one of version (vX.Y.Z or X.Y.Z) and a positive pr")
	}
	subject := fmt.Sprintf("%s/%s#%d", owner, repo, pr)
	if version != "" {
		if _, err := releasewait.ParseVersion(version); err != nil {
			return nil, err
		}
		subject = owner + "/" + repo + "@" + version
	}
	if installation != "" {
		subject = installation + "/" + subject
	}
	timeout, single, err := s.waitTimeoutOf(request, request.Params.Name, warn)
	if err != nil {
		return nil, err
	}
	lane, err := s.laneCall(request, owner, subject, single)
	if err != nil {
		return nil, err
	}
	pollCtx := ctx
	if single {
		// The credential lookup and both phases of a rollout share the same
		// deadline, even with a progress token.
		var cancel context.CancelFunc
		pollCtx, cancel = s.clock.Timeout(ctx, timeout)
		defer cancel()
	}
	token, err := s.credentials.GitHubToken(pollCtx)
	if err == nil {
		observation := releaseObservation{owner: owner, repo: repo, version: version, pr: pr, token: token, timeout: timeout, single: single, lane: lane}
		err = s.keepAlive(pollCtx, progressToken(request), subject, func(progress *agentcli.Progress) error {
			return poll(pollCtx, observation, progress)
		})
	}
	if single {
		err = agentcli.SinglePollOutcome(pollCtx, err)
	}
	// The report outlives a poll that used up its deadline, as pr_wait's
	// does: the lane learns its cost and answers the next poll's pace.
	return s.meta(ctx, lane, err, warn), err
}

// repository is the call's owner/repo.
func repository(request mcp.CallToolRequest) (string, string, error) {
	arg := request.GetString("repository", "")
	owner, repo, ok := strings.Cut(arg, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "%q is not a repository: expected owner/repo", arg)
	}
	return owner, repo, nil
}

// timeoutOf is the call's timeout, fallback without one, at most MaxTimeout.
func timeoutOf(request mcp.CallToolRequest, fallback time.Duration) (time.Duration, error) {
	arg := request.GetString("timeout", "")
	if arg == "" {
		return fallback, nil
	}
	timeout, err := time.ParseDuration(arg)
	if err != nil || timeout <= 0 || timeout > MaxTimeout {
		return 0, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "timeout must be a duration above 0 and at most %s, got %q", MaxTimeout, arg)
	}
	return timeout, nil
}
