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

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/forgelane"
)

// AppMode is devctl serve acting as one organization's GitHub App, without
// any GitHub credential of its own: every GitHub request goes to pro's
// forge lane, which sends it with the App installation's token, and every
// MCP request carries the organization's principal token, which Callers
// verify. Writes are off: the write tools are listed with their write
// annotations, so a dry run holds and records them, and refuse to run.
type AppMode struct {
	// Lane is the lane's address, from [forgelane.ParseAddress]: the
	// GitHub REST root, and GraphQL at <Lane>graphql.
	Lane *url.URL
	// Organization is the App's organization.
	Organization string
	// Owner is the GitHub account main_status lists the repositories of
	// when its call names none: the App's home installation. Empty: the
	// call names one.
	Owner string
	// Callers verify every MCP request's token. Required.
	Callers *CallerTokens
	// LaneClient sends the observations' reports to the lane; nil is a
	// client with a 10 s timeout.
	LaneClient *http.Client
}

// Check says whether the App mode is complete.
func (a *AppMode) Check() error {
	switch {
	case a.Lane == nil:
		return errors.New("serving App mode needs the forge lane's address")
	case a.Callers == nil:
		return errors.New("serving App mode needs the callers' token verification")
	case a.Organization == "":
		return errors.New("serving App mode needs the App's organization")
	case a.Callers.Organization != a.Organization:
		return fmt.Errorf("the callers of App mode stand for %q, not the App's organization %q", a.Callers.Organization, a.Organization)
	}
	return a.Callers.Check()
}

func (a *AppMode) lane() forgelane.Lane {
	return forgelane.Lane{URL: a.Lane, Client: a.LaneClient}
}

// appCredentials are App mode's: no token, the lane authorizes every
// request, and the caller was verified before the call.
type appCredentials struct{}

// GitHubToken implements [Credentials].
func (appCredentials) GitHubToken(context.Context) (string, error) { return "", nil }

// FallbackNextPoll is an observation's next poll when the lane does not
// answer its report: the slowest pace of a blocking wait.
const FallbackNextPoll = time.Minute

// forgeCall is an App-mode call's way to the lane: the transport its GitHub
// requests go through and the key its observations are reported under.
type forgeCall struct {
	transport  *forgelane.Transport
	owner      string
	key        string
	singlePoll bool
}

// forgeCall is the lane of a call on owner's repositories in App mode, at
// the priority the call's _meta names; nil in person mode. subject identifies the
// observation it reports. A blocking wait reports only if the lane refuses a read.
func (s *Server) forgeCall(request mcp.CallToolRequest, owner, subject string, singlePoll bool) (*forgeCall, error) {
	if s.app == nil {
		return nil, nil
	}
	var named string
	if meta := request.Params.Meta; meta != nil {
		if v, ok := meta.AdditionalFields[forgelane.MetaPriority]; ok {
			named, ok = v.(string)
			if !ok {
				return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "_meta[%q] must be a string, got %v", forgelane.MetaPriority, v)
			}
		}
	}
	priority, err := forgelane.ParsePriority(named)
	if err != nil {
		return nil, err
	}
	return &forgeCall{
		transport:  &forgelane.Transport{Owner: owner, Priority: priority, Prefix: s.app.Lane.Path},
		owner:      owner,
		key:        "devctl." + request.Params.Name + ":" + subject,
		singlePoll: singlePoll,
	}, nil
}

// base is the transport under a call's retries: the lane in App mode, nil
// (http.DefaultTransport) in person mode.
func (f *forgeCall) base() http.RoundTripper {
	if f == nil {
		return nil
	}
	return f.transport
}

// retrying is the transport of a call's GitHub clients.
func (f *forgeCall) retrying(clock agentcli.Clock, progress *agentcli.Progress, warn func(string)) *agentcli.Retrying {
	return &agentcli.Retrying{Base: f.base(), Clock: clock, Progress: progress, Warn: warn}
}

// meta is the _meta of an App-mode call's result: forge, the points its
// requests cost, and for an observation nextPollMs, when to poll it again.
// An observation reports its poll to the lane, which answers its pace; a
// lane that refused the poll for a while (429) answers that while; one
// that does not answer the report leaves FallbackNextPoll and a warning.
// It is nil in person mode.
func (s *Server) meta(ctx context.Context, f *forgeCall, outcome error, warn func(string)) map[string]any {
	if f == nil {
		return nil
	}
	points := f.transport.Points()
	meta := map[string]any{"forge": points}
	var refused *forgelane.RefusedError
	if !errors.As(outcome, &refused) && !f.singlePoll {
		return meta
	}
	if refused != nil && refused.RetryAfter > 0 {
		meta["nextPollMs"] = max(refused.RetryAfter, forgelane.MinNextPoll).Milliseconds()
		return meta
	}
	state, err := s.app.lane().Observe(ctx, f.owner, f.key, points)
	if err != nil {
		warn(fmt.Sprintf("%v; the next poll is in %s", err, FallbackNextPoll))
		meta["nextPollMs"] = FallbackNextPoll.Milliseconds()
		return meta
	}
	meta["nextPollMs"] = state.NextPollMs
	return meta
}

// withMeta puts meta into result's _meta.
func withMeta(result *mcp.CallToolResult, meta map[string]any) *mcp.CallToolResult {
	if result == nil || meta == nil {
		return result
	}
	result.Meta = &mcp.Meta{AdditionalFields: meta}
	return result
}

// writesOffReason starts the reason of every write refused in App mode.
const writesOffReason = "Writes are off"

// writesOff is the handler of a write tool in App mode: an MCP error with
// devctl's document, refused (exit 5), before any GitHub request.
func writesOff(command string) server.ToolHandlerFunc {
	return func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		doc := agentcli.NewEnvelope(command, time.Now())
		result, err := answer(&doc, agentcli.VerdictGreen, agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused,
			"%s: this devctl server acts as the organization's GitHub App, whose writes are not enabled; devctl %s made no GitHub request", writesOffReason, command))
		if result != nil {
			result.IsError = true
		}
		return result, err
	}
}

// listedWrite is tool, a write, as App mode lists it: refused while writes
// are off, which its description says.
func listedWrite(tool mcp.Tool) mcp.Tool {
	tool.Description += " " + writesOffReason + " on this devctl server, which acts as the organization's GitHub App: a call is refused (exit 5) and makes no GitHub request."
	return tool
}

// listedRead describes the outcome shared by every App-mode read.
func listedRead(tool mcp.Tool) mcp.Tool {
	tool.Description += " If the forge lane refuses a read, the verdict is unavailable (exit 15). The reason carries the lane's refusal code and message. Poll again after _meta.nextPollMs."
	return tool
}

// addAppTools registers App mode's tools: the reads served through the
// lane, and the writes, listed and refused.
func (s *Server) addAppTools(releasePromote bool) {
	s.mcp.AddTool(listedRead(prGetTool()), s.prGet)
	s.mcp.AddTool(listedRead(prWaitTool(s.noProgressTimeout)), s.prWait)
	s.mcp.AddTool(listedRead(commitWaitTool(s.noProgressTimeout)), s.commitWait)
	s.mcp.AddTool(listedRead(mainStatusTool()), s.mainStatus)

	s.mcp.AddTool(listedWrite(prMergeTool(s.noProgressTimeout)), writesOff("pr merge"))
	s.mcp.AddTool(listedWrite(reservationReserveTool()), writesOff("reservation reserve"))
	s.mcp.AddTool(listedWrite(reservationExtendTool()), writesOff("reservation extend"))
	s.mcp.AddTool(listedWrite(reservationReleaseTool()), writesOff("reservation release"))
	if releasePromote {
		s.mcp.AddTool(listedWrite(releasePromoteTool(s.noProgressTimeout)), writesOff("release promote"))
	}
}
