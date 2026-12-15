package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"k8s.io/client-go/rest"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

const (
	metaGitHubPointsKey = "io.giantswarm.devctl/githubPoints"
	metaPollAfterMsKey  = "io.giantswarm.devctl/pollAfterMs"
)

// AppMode is devctl serve serving one organization's principal as the
// installation's workspace GitHub App, without any GitHub credential of its
// own: every GitHub request of the principal's goes to pro's lane, which
// sends it with the App installation's token, and every MCP request of the
// principal's carries its token, which Callers verify. The principal's
// writes are off: the write tools are listed with their write annotations,
// so a caller can tell them from the reads, and refuse to run.
type AppMode struct {
	// Lane is the lane's address, from [prolane.ParseAddress]: the
	// GitHub REST root, and GraphQL at <Lane>graphql.
	Lane *url.URL
	// Organization is the App's organization.
	Organization string
	// Owner is the GitHub account main_status lists the repositories of
	// when its call names none: the App's home installation. Empty: the
	// call names one.
	Owner string
	// Installation enables rollout_wait for this installation only.
	Installation string
	// InClusterConfig supplies its ServiceAccount configuration. Nil uses rest.InClusterConfig.
	InClusterConfig func() (*rest.Config, error)
	// Callers verify every MCP request's token. Required.
	Callers *CallerTokens
	// LaneClient sends the observations' reports to the lane; nil is a
	// client with a 10 s timeout.
	LaneClient *http.Client
}

// Check says whether the principal's configuration is complete.
func (a *AppMode) Check() error {
	switch {
	case a.Installation != "" && !installationName.MatchString(a.Installation):
		return fmt.Errorf("--app-installation %q is not an installation name", a.Installation)
	case a.Lane == nil:
		return errors.New("serving the organization's principal needs pro's lane address")
	case a.Callers == nil:
		return errors.New("serving the organization's principal needs the callers' token verification")
	case a.Organization == "":
		return errors.New("serving the organization's principal needs the App's organization")
	case a.Callers.Organization != a.Organization:
		return fmt.Errorf("the principal clients stand for %q, not the App's organization %q", a.Callers.Organization, a.Organization)
	}
	return a.Callers.Check()
}

func (a *AppMode) lane() prolane.Lane {
	return prolane.Lane{URL: a.Lane, Client: a.LaneClient}
}

// appCredentials are the principal's: no token, the lane authorizes every
// request, and the caller was verified before the call.
type appCredentials struct{}

// GitHubToken implements [Credentials].
func (appCredentials) GitHubToken(context.Context) (string, error) { return "", nil }

// FallbackNextPoll is an observation's next poll when the lane does not
// answer its report: the slowest pace of a blocking wait.
const FallbackNextPoll = time.Minute

// laneCall is the principal's call's way to the lane: the transport its
// GitHub requests go through and the key its observations are reported
// under.
type laneCall struct {
	transport  *prolane.Transport
	owner      string
	key        string
	singlePoll bool
}

// laneCall is the lane of the principal's call on owner's repositories, at
// the priority the call's _meta names; nil on the persons' server. subject
// identifies the observation it reports. A blocking wait reports only if the
// lane refuses a read.
func (s *Server) laneCall(request mcp.CallToolRequest, owner, subject string, singlePoll bool) (*laneCall, error) {
	if s.app == nil {
		return nil, nil
	}
	var named string
	if meta := request.Params.Meta; meta != nil {
		if v, ok := meta.AdditionalFields[prolane.MetaPriority]; ok {
			named, ok = v.(string)
			if !ok {
				return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "_meta[%q] must be a string, got %v", prolane.MetaPriority, v)
			}
		}
	}
	priority, err := prolane.ParsePriority(named)
	if err != nil {
		return nil, err
	}
	return &laneCall{
		transport:  &prolane.Transport{Owner: owner, Priority: priority, Prefix: s.app.Lane.Path},
		owner:      owner,
		key:        "devctl." + request.Params.Name + ":" + subject,
		singlePoll: singlePoll,
	}, nil
}

// base is the transport under a call's retries: the lane for the
// principal, nil (http.DefaultTransport) for a person.
func (f *laneCall) base() http.RoundTripper {
	if f == nil {
		return nil
	}
	return f.transport
}

// retrying is the transport of a call's GitHub clients.
func (f *laneCall) retrying(clock agentcli.Clock, progress *agentcli.Progress, warn func(string)) *agentcli.Retrying {
	return &agentcli.Retrying{Base: f.base(), Clock: clock, Progress: progress, Warn: warn}
}

// meta is the _meta of the principal's call's result: the GitHub request cost
// and the delay before polling an observation again, under devctl's namespace.
// An observation reports its poll to the lane, which answers its pace; a
// lane that refused the poll for a while (429) answers that while; one
// that does not answer the report leaves FallbackNextPoll and a warning.
// It is nil for a person's call.
func (s *Server) meta(ctx context.Context, f *laneCall, outcome error, warn func(string)) map[string]any {
	if f == nil {
		return nil
	}
	points := f.transport.Points()
	meta := map[string]any{metaGitHubPointsKey: points}
	var refused *prolane.RefusedError
	if !errors.As(outcome, &refused) && !f.singlePoll {
		return meta
	}
	if refused != nil && refused.RetryAfter > 0 {
		meta[metaPollAfterMsKey] = max(refused.RetryAfter, prolane.MinNextPoll).Milliseconds()
		return meta
	}
	meta[metaPollAfterMsKey] = s.reportPoll(ctx, f, points, 0, warn).Milliseconds()
	return meta
}

// reportPoll reports the full poll cost even when a refused page names
// its own retry interval.
func (s *Server) reportPoll(ctx context.Context, f *laneCall, points prolane.Points, retryAfter time.Duration, warn func(string)) time.Duration {
	state, err := s.app.lane().Observe(ctx, f.owner, f.key, points)
	interval := time.Duration(state.NextPollMs) * time.Millisecond
	if retryAfter > 0 {
		interval = max(retryAfter, prolane.MinNextPoll)
	} else if err != nil {
		interval = FallbackNextPoll
	}
	if err != nil {
		warn(fmt.Sprintf("%v; the next poll is in %s", err, interval))
	}
	return interval
}

// withMeta puts meta into result's _meta.
func withMeta(result *mcp.CallToolResult, meta map[string]any) *mcp.CallToolResult {
	if result == nil || meta == nil {
		return result
	}
	result.Meta = &mcp.Meta{AdditionalFields: meta}
	return result
}

// writesOffReason starts the reason of every write of the principal's
// refused.
const writesOffReason = "Writes are off"

// writesOff is the handler of the principal's write tool: an MCP error with
// devctl's document, refused (exit 5), before any GitHub request.
func writesOff(command string) server.ToolHandlerFunc {
	return func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		doc := agentcli.NewEnvelope(command, time.Now())
		result, err := answer(&doc, agentcli.VerdictGreen, agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused,
			"%s: this devctl server acts for the organization's principal as the workspace GitHub App, whose writes are not enabled; devctl %s made no GitHub request", writesOffReason, command))
		if result != nil {
			result.IsError = true
		}
		return result, err
	}
}

// listedWrite is tool, a write, as the principal's server lists it: refused
// while writes are off, which its description says.
func listedWrite(tool mcp.Tool) mcp.Tool {
	tool.Description += " " + writesOffReason + " for the organization's principal, for which this devctl server acts as the workspace GitHub App: a call is refused (exit 5) and makes no GitHub request."
	return tool
}

// listedRead describes the outcome shared by every read of the principal's.
func listedRead(tool mcp.Tool) mcp.Tool {
	tool.Description += " If pro's lane refuses a read, the verdict is unavailable (exit 15), or pending (exit 2) for a wait's single poll the busy lane defers (429). The reason carries the lane's refusal code and message. Poll again after _meta[io.giantswarm.devctl/pollAfterMs]."
	return tool
}

// addAppTools registers the principal's tools: the reads served through the
// lane, and the writes, listed and refused.
func (s *Server) addAppTools(releasePromote bool) {
	s.mcp.AddTool(listedRead(prGetTool()), s.prGet)
	s.mcp.AddTool(listedRead(prWaitTool(s.noProgressTimeout)), s.prWait)
	s.mcp.AddTool(listedRead(commitWaitTool(s.noProgressTimeout)), s.commitWait)
	s.mcp.AddTool(mainStatusTool(), s.mainStatus)
	s.mcp.AddTool(listedRead(mainHistoryTool()), s.mainHistory)
	s.mcp.AddTool(listedRead(releaseWaitTool(s.noProgressTimeout, true)), s.releaseWait)
	if s.app.Installation != "" {
		s.mcp.AddTool(listedRead(rolloutWaitTool(s.noProgressTimeout, s.clusters.Installations(), true)), s.rolloutWait)
	}
	s.mcp.AddTool(listedRead(ciRerunStatusTool()), s.ciRerunStatus)

	s.mcp.AddTool(listedWrite(ciRerunTool()), writesOff("ci rerun"))
	s.mcp.AddTool(listedWrite(prOpenTool()), writesOff("pr open"))
	s.mcp.AddTool(listedWrite(prReadyTool()), writesOff("pr ready"))
	s.mcp.AddTool(listedWrite(prCloseTool()), writesOff("pr close"))
	s.mcp.AddTool(listedWrite(prRevertTool()), writesOff("pr revert"))
	s.mcp.AddTool(listedWrite(prMergeTool(s.noProgressTimeout)), writesOff("pr merge"))
	s.mcp.AddTool(listedWrite(reservationReserveTool()), writesOff("reservation reserve"))
	s.mcp.AddTool(listedWrite(reservationExtendTool()), writesOff("reservation extend"))
	s.mcp.AddTool(listedWrite(reservationReleaseTool()), writesOff("reservation release"))
	if releasePromote {
		s.mcp.AddTool(listedWrite(releasePromoteTool(s.noProgressTimeout)), writesOff("release promote"))
	}
}
