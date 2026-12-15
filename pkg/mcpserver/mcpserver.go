// Package mcpserver is devctl serve: the agent-facing commands as MCP tools
// over streamable HTTP. It reaches GitHub through its GitHub App only and
// serves two kinds of caller, each request by the credential it proves: an
// organization's principal ([AppMode]), for which it acts as the App's
// installation through pro's lane, and a person ([MusterGrant]), for whom
// it acts with their user access token of the App.
//
// A tool answers with the command's JSON document, devctl's envelope
// included, as structured content: the exit code is a field, and the call is
// an MCP error only for auth_required. A wait is one call that blocks until
// its verdict and sends notifications/progress on the caller's progressToken
// meanwhile, at an interval below the server's registered timeout, so the
// gateway restarts that timeout on each.
//
// What only a laptop needs is not here: no version gate, no keychain or
// other credential store, no detached merge state on disk, no SIGHUP
// handling and no DEVCTL_TIME_SCALE.
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"k8s.io/client-go/rest"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mergejob"
	"github.com/giantswarm/devctl/v8/pkg/prlifecycle"
)

// Name is the server's name in its MCP implementation info.
const Name = "devctl"

// DefaultProgressInterval is how often a wait reports progress: below
// muster's default registered timeout of 30 s with headroom.
const DefaultProgressInterval = 10 * time.Second

// DefaultNoProgressTimeout bounds a wait called without a progressToken,
// which no progress keeps alive: below muster's default registered timeout of
// 30 s with headroom for pr_merge's merge call.
const DefaultNoProgressTimeout = 20 * time.Second

// MaxTimeout bounds a wait's own timeout: below the hour muster keeps a
// progress-kept call alive at most, so the wait ends with devctl's own
// timeout verdict, not the gateway's.
const MaxTimeout = 55 * time.Minute

// DefaultTimeout bounds a wait whose call names no timeout. It stays below the
// CLI's default so pr_merge's CI and release waits fit in MaxTimeout together.
const DefaultTimeout = 30 * time.Minute

// Credentials answer the GitHub token of the person a call is made for.
type Credentials interface {
	// GitHubToken is the person's token for the call in ctx; an
	// [agentcli.ExitCoder] of [agentcli.ExitAuthRequired] when the server
	// holds none for them.
	GitHubToken(ctx context.Context) (string, error)
}

// NoCredentials is the server with no hand-over of a person's token: every
// call that reads GitHub is auth_required.
type NoCredentials struct{}

// GitHubToken implements [Credentials].
func (NoCredentials) GitHubToken(context.Context) (string, error) {
	return "", agentcli.NewExitError(agentcli.ExitAuthRequired, agentcli.VerdictAuthRequired,
		"this devctl server has no GitHub token for you: it is handed over by the platform once you signed in to its GitHub App")
}

// Config configures a Server.
type Config struct {
	// Version is the version the server reports: the binary's.
	Version string
	// Credentials answer the person's GitHub token; nil is [NoCredentials].
	Credentials Credentials
	// Clusters open an installation's management cluster as the person;
	// nil is [NoClusters].
	Clusters Clusters
	// Sources build the clients a wait reads with; nil is [GitHubSources]
	// over Endpoints.
	Sources Sources
	// Endpoints are GitHub's and the registries'; zero is
	// [agentcli.DefaultEndpoints].
	Endpoints agentcli.Endpoints
	// Clock is the waits' clock; nil is the wall clock at scale 1, never
	// DEVCTL_TIME_SCALE.
	Clock *agentcli.Clock
	// ProgressInterval is how often a wait reports progress; zero is
	// DefaultProgressInterval.
	ProgressInterval time.Duration
	// NoProgressTimeout bounds a wait called without a progressToken, so
	// it answers within the gateway's registered timeout; zero is
	// DefaultNoProgressTimeout.
	NoProgressTimeout time.Duration
	// Checkouts clone the GitOps repository of a reservation call; nil is
	// [GitCheckouts] from GitHub into the system's temporary directory.
	Checkouts Checkouts
	// Merges are the merges of this server pr_merge_status reads; nil is an
	// empty [mergejob.Memory]. pr_merge records its merges in them when they
	// take a Put, as a Memory does. Nothing is kept on disk.
	Merges mergejob.Jobs
	// ReleasePromote serves release_promote, the selector of the one tool
	// that cuts a stable release; off, the tool is not listed.
	ReleasePromote bool
	// Metrics count the calls; nil counts none.
	Metrics *Metrics
	// Logger logs one line per call; nil logs nothing.
	Logger *slog.Logger
	// App, when set, serves the organization's principal: its every GitHub
	// request goes to the lane, its rollout_wait reads App.Installation, and
	// its every MCP request needs the token App.Callers verify;
	// Credentials, Clusters and Sources are not used for it. With
	// Credentials set too, the server serves persons besides, with
	// Credentials, Clusters and Sources, each request by the credential it
	// proves (see [Server.Handler]); without, the principal alone.
	// [AppMode.Check] must pass.
	App *AppMode
}

// recorder is a [mergejob.Jobs] pr_merge records its merges in.
type recorder interface {
	Put(mergejob.Status)
}

// Server is devctl serve's MCP server.
type Server struct {
	mcp              *server.MCPServer
	credentials      Credentials
	clusters         Clusters
	sources          Sources
	checkouts        Checkouts
	endpoints        agentcli.Endpoints
	clock            agentcli.Clock
	progressInterval time.Duration
	// noProgressTimeout bounds a wait called without a progressToken.
	noProgressTimeout time.Duration
	merges            mergejob.Jobs
	metrics           *Metrics
	logger            *slog.Logger
	// app is set on the organization's principal's server, nil on the
	// persons'.
	app *AppMode
	// principals is the organization's principal's server when this one,
	// the persons', serves it too: [Server.Handler] routes each request to
	// one of the two.
	principals *Server
	// sweepMu guards the principal's per-owner main_status state.
	sweepMu sync.Mutex
	sweeps  map[string]*mainStatusOwner
	// pulls serialize writes to one pull request or head branch.
	pulls pulls
}

// New returns the server of config with its tools registered: the
// organization's principal's with config.App, the persons' without, and
// with config.App and config.Credentials both, the persons' that routes the
// principal's requests to its own.
func New(config Config) *Server {
	if config.App == nil || config.Credentials == nil {
		return newServer(config)
	}
	persons := config
	persons.App = nil
	s := newServer(persons)
	s.principals = newServer(config)
	return s
}

// newServer returns the server of one kind of caller: the organization's
// principal's with config.App, the persons' without.
func newServer(config Config) *Server {
	if config.Credentials == nil {
		config.Credentials = NoCredentials{}
	}
	if config.Clusters == nil {
		config.Clusters = NoClusters{}
	}
	if config.Checkouts == nil {
		config.Checkouts = GitCheckouts{}
	}
	if config.Endpoints == (agentcli.Endpoints{}) {
		config.Endpoints = agentcli.DefaultEndpoints()
	}
	if config.App != nil {
		// No person's token: the lane is GitHub, and it authorizes every
		// request with the App installation's token.
		config.Credentials, config.Clusters = appCredentials{}, NoClusters{}
		if config.App.Installation != "" {
			inCluster := config.App.InClusterConfig
			if inCluster == nil {
				inCluster = rest.InClusterConfig
			}
			config.Clusters = localCluster{name: config.App.Installation, config: inCluster}
		}
		config.Endpoints.GitHubAPIURL = strings.TrimRight(config.App.Lane.String(), "/")
		config.Sources = GitHubSources{Endpoints: config.Endpoints, NoAuthorization: true}
	}
	if config.Sources == nil {
		config.Sources = GitHubSources{Endpoints: config.Endpoints}
	}
	clock := agentcli.NewClock(1, time.Now)
	if config.Clock != nil {
		clock = *config.Clock
	}
	if config.ProgressInterval <= 0 {
		config.ProgressInterval = DefaultProgressInterval
	}
	if config.NoProgressTimeout <= 0 {
		config.NoProgressTimeout = DefaultNoProgressTimeout
	}
	if config.Merges == nil {
		config.Merges = &mergejob.Memory{}
	}
	if config.Logger == nil {
		config.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	s := &Server{
		credentials:       config.Credentials,
		clusters:          config.Clusters,
		sources:           config.Sources,
		checkouts:         config.Checkouts,
		endpoints:         config.Endpoints,
		clock:             clock,
		progressInterval:  config.ProgressInterval,
		noProgressTimeout: config.NoProgressTimeout,
		merges:            config.Merges,
		metrics:           config.Metrics,
		logger:            config.Logger,
		app:               config.App,
	}
	s.mcp = server.NewMCPServer(Name, config.Version, server.WithToolCapabilities(false), server.WithIcons(Icon()), server.WithToolHandlerMiddleware(s.observe))
	if s.app != nil {
		s.sweeps = make(map[string]*mainStatusOwner)
		s.addAppTools(config.ReleasePromote)
		return s
	}
	s.mcp.AddTool(ciRerunTool(), s.ciRerun)
	s.mcp.AddTool(ciRerunStatusTool(), s.ciRerunStatus)
	s.mcp.AddTool(prWaitTool(s.noProgressTimeout), s.prWait)
	s.mcp.AddTool(mainHistoryTool(), s.mainHistory)
	s.mcp.AddTool(prOpenTool(), s.prLifecycle(prlifecycle.Open))
	s.mcp.AddTool(prReadyTool(), s.prLifecycle(prlifecycle.Ready))
	s.mcp.AddTool(prCloseTool(), s.prLifecycle(prlifecycle.Close))
	s.mcp.AddTool(prRevertTool(), s.prLifecycle(prlifecycle.Revert))
	s.mcp.AddTool(prMergeTool(s.noProgressTimeout), s.prMerge)
	s.mcp.AddTool(prMergeStatusTool(), s.prMergeStatus)
	s.mcp.AddTool(releaseWaitTool(s.noProgressTimeout, false), s.releaseWait)
	s.mcp.AddTool(rolloutWaitTool(s.noProgressTimeout, s.clusters.Installations(), false), s.rolloutWait)
	s.mcp.AddTool(reservationReserveTool(), s.reservationReserve)
	s.mcp.AddTool(reservationListTool(), s.reservationList)
	s.mcp.AddTool(reservationExtendTool(), s.reservationExtend)
	s.mcp.AddTool(reservationReleaseTool(), s.reservationRelease)
	if config.ReleasePromote {
		s.mcp.AddTool(releasePromoteTool(s.noProgressTimeout), s.releasePromote)
	}
	return s
}

// Handler is the streamable HTTP handler of the server, at every path.
//
// A person's sessions and listings need no grant, so a person who has not
// granted the App yet sees the tools; every tool call is refused without
// one. Every request of the organization's principal needs its token,
// listings included: one that does not verify is answered 401 before any
// tool runs. A server of both routes each request by the credential it
// carries ([principalRequest]): the principal's to the principal's server,
// any other to the persons', so a request with no credential it proves is
// a person's without a grant.
func (s *Server) Handler() http.Handler {
	h := server.NewStreamableHTTPServer(s.mcp, server.WithHTTPContextFunc(httpContext))
	switch {
	case s.app != nil:
		return s.verifyCallers(s.app.Callers, h)
	case s.principals == nil:
		return h
	}
	principals, callers := s.principals.Handler(), s.principals.app.Callers
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if principalRequest(r, callers) {
			principals.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// principalRequest says whether r, on a server of both callers, is the
// organization's principal's: its bearer is no GitHub token, it carries no
// person's grant, and its bearer claims one of the principal clients
// ([CallerTokens.claimed]). The claim picks the proof alone: the
// principal's server verifies the token in full, and a person's request,
// a forwarded Dex token next to a grant included, never reaches the lane.
func principalRequest(r *http.Request, callers *CallerTokens) bool {
	bearer := bearerOf(r)
	if bearer == "" || isGitHubToken(bearer) || len(grantsOf(r)) > 0 {
		return false
	}
	return callers.claimed(bearer)
}

// MCP is the server's MCP server, for in-process clients: the persons' on
// a server of both callers.
func (s *Server) MCP() *server.MCPServer { return s.mcp }

// answer finishes doc with err, the outcome of its command, and returns it as
// the tool's result: structured content and its JSON as text, an MCP error
// only for auth_required.
func answer(doc agentcli.Document, ok agentcli.Verdict, err error) (*mcp.CallToolResult, error) {
	text, err := finish(doc, ok, err)
	if err != nil {
		return nil, err
	}
	return resultOf(doc, text)
}

// finish finishes doc with err, the outcome of its command, and returns its
// JSON.
func finish(doc agentcli.Document, ok agentcli.Verdict, err error) ([]byte, error) {
	doc.Finish(time.Now(), ok, err)
	text, merr := json.Marshal(doc)
	if merr != nil {
		return nil, fmt.Errorf("encoding the document: %w", merr)
	}
	return text, nil
}

// resultOf is the tool result of doc, finished, and text, its JSON.
func resultOf(doc agentcli.Document, text []byte) (*mcp.CallToolResult, error) {
	// The structured content is the JSON object the text carries.
	var structured map[string]any
	if err := json.Unmarshal(text, &structured); err != nil {
		return nil, fmt.Errorf("decoding the document: %w", err)
	}
	result := mcp.NewToolResultStructured(structured, string(text))
	result.IsError = agentcli.Exit(doc.Err()) == agentcli.ExitAuthRequired
	return result, nil
}

// writes is the annotation of a tool that changes GitHub: no read-only hint,
// so a read-only preset leaves it out. idempotent says a second call with
// the same arguments changes nothing more.
func writes(idempotent bool) mcp.ToolOption {
	return mcp.WithToolAnnotation(mcp.ToolAnnotation{
		ReadOnlyHint:    mcp.ToBoolPtr(false),
		DestructiveHint: mcp.ToBoolPtr(false),
		IdempotentHint:  mcp.ToBoolPtr(idempotent),
		OpenWorldHint:   mcp.ToBoolPtr(true),
	})
}

// readOnly is the annotation of a tool that changes nothing: the waits and
// pr_merge_status.
func readOnly() mcp.ToolOption {
	return mcp.WithToolAnnotation(mcp.ToolAnnotation{
		ReadOnlyHint:    mcp.ToBoolPtr(true),
		DestructiveHint: mcp.ToBoolPtr(false),
		IdempotentHint:  mcp.ToBoolPtr(true),
		OpenWorldHint:   mcp.ToBoolPtr(true),
	})
}
