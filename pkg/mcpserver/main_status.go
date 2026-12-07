package mcpserver

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

const (
	mainStatusCommand      = "main status"
	mainStatusBudget       = 20 * time.Second
	mainStatusSweepTimeout = 10 * time.Minute
	mainStatusDefaultLimit = 100
	mainStatusMaxLimit     = 1000
)

func mainStatusTool() mcp.Tool {
	return mcp.NewTool(ToolMainStatus,
		mcp.WithDescription("List the check rollup of each default branch's head (green, red, pending or no_checks), skipping archived, disabled and empty repositories. "+
			"Verdict listed includes repositories in name order, total and counts across the whole account, and nextCursor when another page follows. "+
			"A call that starts a sweep or joins the first sweep waits up to 20 seconds. If the first sweep is still running, it returns pending (exit 2). "+
			"A listed answer gives sweptAt and sweeping. A call that joins a running refresh gets the last complete listing immediately with sweeping true. "+
			"A failed sweep gives unavailable (exit 15) with the lane's refusal reason, or the last complete listing with a warning. "+
			"Poll again after _meta[io.giantswarm.devctl/pollAfterMs]."),
		mcp.WithString("owner", mcp.Description("The GitHub organization or user. Defaults to the App's home account.")),
		mcp.WithInteger("limit", mcp.Description("Maximum repositories to return on this page."), mcp.DefaultNumber(mainStatusDefaultLimit), mcp.Min(1), mcp.Max(mainStatusMaxLimit)),
		mcp.WithString("cursor", mcp.Description("Return repositories strictly after this repository name (owner/repo). Use the previous page's nextCursor.")),
		readOnly(),
	)
}

type mainStatusDocument struct {
	agentcli.Envelope
	Owner        string         `json:"owner"`
	Repositories []MainStatus   `json:"repositories"`
	Counts       map[string]int `json:"counts"`
	Total        int            `json:"total"`
	NextCursor   string         `json:"nextCursor,omitempty"`
	SweptAt      time.Time      `json:"sweptAt,omitzero"`
	Sweeping     *bool          `json:"sweeping,omitempty"`
}

// MainStatus is main's verdict in one repository.
type MainStatus struct {
	Repository  string    `json:"repository"`
	Branch      string    `json:"branch"`
	SHA         string    `json:"sha"`
	CommittedAt time.Time `json:"committedAt"`
	// Verdict is green, red, pending or no_checks.
	Verdict string `json:"verdict"`
	// State is GitHub's rollup state the verdict comes from.
	State string `json:"state"`
}

var accountPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// A sweep is immutable once published under Server.sweepMu.
type mainStatusSweep struct {
	rows     []MainStatus
	counts   map[string]int
	sweptAt  time.Time
	points   prolane.Points
	nextPoll time.Time
	warnings []string
	err      error
}

type mainStatusOwner struct {
	complete *mainStatusSweep
	last     *mainStatusSweep // Includes failed attempts and their retry interval.
	running  chan struct{}
}

func (s *Server) mainStatus(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := mainStatusDocument{Envelope: agentcli.NewEnvelope(mainStatusCommand, time.Now()), Repositories: []MainStatus{}, Counts: map[string]int{}}
	meta, err := s.runMainStatus(ctx, request, &doc)
	result, err := answer(&doc, agentcli.VerdictListed, err)
	return withMeta(result, meta), err
}

func (s *Server) runMainStatus(ctx context.Context, request mcp.CallToolRequest, doc *mainStatusDocument) (map[string]any, error) {
	args := struct {
		Owner  string
		Cursor string
		Limit  int
	}{Limit: mainStatusDefaultLimit}
	if err := request.BindArguments(&args); err != nil {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "invalid main_status arguments: %v", err)
	}
	if args.Owner == "" {
		args.Owner = s.app.Owner
	}
	doc.Owner = args.Owner
	if !accountPattern.MatchString(args.Owner) {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "%q is not a GitHub account: name one as owner", args.Owner)
	}
	if args.Limit < 1 || args.Limit > mainStatusMaxLimit {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "limit must be between 1 and %d", mainStatusMaxLimit)
	}

	owner := strings.ToLower(args.Owner)
	lane, err := s.laneCall(request, owner, owner, true)
	if err != nil {
		return nil, err
	}
	state, points := s.mainStatusWithinBudget(ctx, lane)
	wait := prolane.MinNextPoll
	if state.last != nil {
		if state.running == nil {
			// Round the time left until nextPoll up to a second: time passes after the sweep, so 60000 would answer 59999.
			wait = max(wait, (state.last.nextPoll.Sub(s.clock.Now()) + time.Second - 1).Truncate(time.Second))
		}
		doc.Warnings = append(doc.Warnings, state.last.warnings...)
		err = state.last.err
	}
	meta := map[string]any{metaGitHubPointsKey: points, metaPollAfterMsKey: wait.Milliseconds()}
	if state.complete == nil {
		if err == nil {
			err = agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "the first sweep of %s is still running", owner)
		}
		return meta, err
	}
	if err != nil {
		doc.Warn("refresh failed: " + err.Error())
	}
	sweeping := state.running != nil
	doc.Sweeping, doc.SweptAt = &sweeping, state.complete.sweptAt
	state.complete.page(doc, args.Cursor, args.Limit)
	return meta, nil
}

func (s *Server) mainStatusWithinBudget(ctx context.Context, lane *laneCall) (mainStatusOwner, prolane.Points) {
	s.sweepMu.Lock()
	state := s.sweeps[lane.owner]
	if state == nil {
		state = &mainStatusOwner{}
		s.sweeps[lane.owner] = state
	}
	fresh := state.running == nil && state.last != nil && s.clock.Now().Before(state.last.nextPoll)
	refreshing := state.running != nil && state.complete != nil
	if fresh || refreshing {
		snapshot := *state
		s.sweepMu.Unlock()
		return snapshot, prolane.Points{}
	}

	wait, cancel := s.clock.Timeout(ctx, mainStatusBudget)
	defer cancel()
	var started *mainStatusSweep
	if state.running == nil {
		state.running = make(chan struct{})
		started = &mainStatusSweep{}
		go s.sweepMainStatus(lane, state, started) //nolint:gosec // G118: The owner's sweep outlives this call and has its own ten-minute timeout.
	}
	done := state.running
	s.sweepMu.Unlock()
	select {
	case <-done:
	case <-wait.Done():
	}

	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	var points prolane.Points
	if started != nil && state.last == started {
		points = started.points
	}
	return *state, points
}

func (s *Server) sweepMainStatus(lane *laneCall, state *mainStatusOwner, sweep *mainStatusSweep) {
	ctx, cancel := s.clock.Timeout(context.Background(), mainStatusSweepTimeout)
	defer cancel()
	warn := func(message string) { sweep.warnings = append(sweep.warnings, message) }
	sweep.err = s.readMainStatus(ctx, lane, sweep, warn)
	sweep.sweptAt = s.clock.Now().UTC()
	sweep.points = lane.transport.Points()
	var retryAfter time.Duration
	var refused *prolane.RefusedError
	if errors.As(sweep.err, &refused) {
		retryAfter = refused.RetryAfter
	}
	interval := s.reportPoll(ctx, lane, sweep.points, retryAfter, warn)
	sweep.nextPoll = sweep.sweptAt.Add(interval)

	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	state.last = sweep
	if sweep.err == nil {
		state.complete = sweep
	}
	close(state.running)
	state.running = nil
}

func (s *Server) readMainStatus(ctx context.Context, lane *laneCall, sweep *mainStatusSweep, warn func(string)) error {
	token, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return err
	}
	sources, err := s.sources.PRWait(ctx, token, lane.retrying(s.clock, nil, warn))
	if err != nil {
		return err
	}
	if sources.Client == nil {
		return errors.New("main_status reads with a GitHub client, and the server's sources hold none")
	}
	rollups, err := sources.Client.MainRollups(ctx, lane.owner)
	if githubclient.IsNotFound(err) {
		return agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "GitHub knows no account %s the App reads", lane.owner)
	}
	if err != nil {
		var outcome agentcli.ExitCoder
		if errors.As(err, &outcome) {
			return err
		}
		return agentcli.NewExitError(agentcli.ExitUnavailable, agentcli.VerdictUnavailable, "%v", err)
	}
	sweep.rows = make([]MainStatus, 0, len(rollups))
	sweep.counts = make(map[string]int)
	for _, r := range rollups {
		if r.Branch == "" {
			continue
		}
		status := MainStatus{Repository: r.Repository, Branch: r.Branch, SHA: r.SHA, CommittedAt: r.CommittedAt, Verdict: rollupVerdict(r.State), State: r.State}
		sweep.rows = append(sweep.rows, status)
		sweep.counts[status.Verdict]++
	}
	slices.SortFunc(sweep.rows, func(a, b MainStatus) int { return strings.Compare(a.Repository, b.Repository) })
	return nil
}

func (s *mainStatusSweep) page(doc *mainStatusDocument, cursor string, limit int) {
	doc.Counts, doc.Total = s.counts, len(s.rows)
	start := sort.Search(len(s.rows), func(i int) bool { return s.rows[i].Repository > cursor })
	end := min(start+limit, len(s.rows))
	doc.Repositories = s.rows[start:end]
	if end < len(s.rows) {
		doc.NextCursor = s.rows[end-1].Repository
	}
}

// rollupVerdict is main_status's verdict of a rollup state.
func rollupVerdict(state string) string {
	switch state {
	case "SUCCESS":
		return string(agentcli.VerdictGreen)
	case "FAILURE", "ERROR":
		return string(agentcli.VerdictRed)
	case "PENDING", "EXPECTED":
		return string(agentcli.VerdictPending)
	}
	return string(agentcli.VerdictNoChecks)
}
