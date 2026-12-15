// Package serve is devctl serve: the agent-facing commands as MCP tools over
// streamable HTTP.
package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/internal/versiongate"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/project"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

const (
	name        = "serve"
	description = "Serve the agent-facing commands as MCP tools over streamable HTTP."
	long        = `Serve the agent-facing commands as MCP tools over streamable HTTP, at /mcp:
pr_wait, pr_merge, pr_merge_status, release_wait and rollout_wait, and
release_promote with --release-promote. Each answers the command's JSON
document, devctl's envelope included, as structured content; the exit code
is a field, and the call is an MCP error only for auth_required.

A wait is one call: it blocks until its verdict and sends
notifications/progress on the caller's progressToken every
--progress-interval, which keeps the call alive through a gateway that
restarts its timeout on progress (muster). A wait without a progressToken,
which a client calling through muster's call_tool or muster call may send
none of, sends no progress and answers within --no-progress-timeout: the
verdict it reached by then, timeout (exit 2) while still pending, and a
warning saying so; calling again goes on. pr_merge never merges a head it
has not judged green by then.

pr_merge is devctl pr merge in one call: the wait for green, the merge with
the judged head as the expected head, then the release wait, with the CLI's
refusals. A pull request merged already answers its merge and its release
instead of exit 3, so a second call after a lost answer merges nothing.
pr_merge and release_promote carry no read-only annotation.

The server reaches GitHub through its GitHub App only. It holds no CircleCI
credential: the waits read CircleCI through the commit statuses it posts to
GitHub, and a job the revision's CircleCI configuration runs that has
posted none yet, one behind requires:, keeps a wait pending; no rerun and
no CircleCI job listing is served. It reads no keychain or credential file,
runs no version check (the deployment pins the version), writes nothing to
disk and ignores DEVCTL_TIME_SCALE.

It serves two kinds of caller at once, each request by the credential it
proves: an organization's principal with --lane, persons with --grant-app.
A request with no credential it proves is a person's without a grant when
the server serves persons, and answered 401 when it serves the principal
alone.

An organization's principal sends a bearer token of --app-caller-issuer
for the audience --app-caller-audience that one of --app-caller-clients got
as itself. For it the server acts as the App's installation through pro's
lane in the same pod: every GitHub request goes to the lane, which sends it
with the installation's token, and the server holds no GitHub credential.
A request whose bearer names one of those clients (azp), and every request
when the server serves no person, must carry such a token: anything else
is answered 401 before any lane request. Its log lines and metrics name it
client:<id>. It is served pr_get, pr_wait, commit_wait, main_status,
main_history, release_wait and ci_rerun_status, and with --app-installation
rollout_wait, which reads that installation with the local ServiceAccount.
Its writes are off: the write tools are listed and refuse. The four wait
tools with timeout 0s answer after one poll. Each observation carries
_meta[io.giantswarm.devctl/pollAfterMs], the lane's pace for polling it
again.

A person sends their grant: their user access token of the GitHub App
muster keeps as --grant-app, as the Authorization bearer (ghu_..., the
MCPServer's spec.auth.grantApp) or in X-Muster-Grant-<app> next to their
forwarded Dex token (spec.auth.providerApps). A grant sent as the bearer is
confirmed on every call as a user access token of --github-app, the App's
slug: GET /user/installations with it, kept five minutes, must list
installations, each of that App; a token of another App is auth_required
naming the App. The server acts on GitHub as the person with it, never
through the lane. The token names the caller: GitHub's user for it
(GET /user, kept five minutes), whose login and id each call's log line on
stderr and its metrics at --metrics-address name, with the repository.
Without the token, or with one GitHub refuses, every tool call is
auth_required, structured status grant_required, which muster answers with
the App's sign-in link; a repository whose owner the App is not installed
on is not_applicable.

A person's rollout_wait reads an installation's management cluster as the
person too: the server exchanges their forwarded Dex token at the
installation's Dex (RFC 8693, its connector that trusts the hub's Dex) for
a token the cluster's API accepts, so the cluster answers by the person's
access. --installations names each installation's API and Dex, and the
files of the exchange client the hub's muster presents there; the server
reads no kubeconfig and holds no credential of a cluster. A call without a
forwarded Dex token, one whose grant came as its bearer included, is
auth_required; an installation not in the file is not_applicable. It never
asks Flux to reconcile.`

	// shutdownTimeout bounds the drain of running calls on SIGTERM.
	shutdownTimeout = 30 * time.Second
)

type Config struct {
	Stderr io.Writer
}

type flag struct {
	Address           string
	MetricsAddress    string
	ProgressInterval  time.Duration
	NoProgressTimeout time.Duration
	ReleasePromote    bool
	// A person's.
	GrantApp      string
	GitHubApp     string
	Installations string
	// The organization's principal's.
	Lane            string
	AppInstallation string
	AppOrganization string
	AppOwner        string
	CallerIssuer    string
	CallerAudience  string
	CallerClients   []string
}

func New(config Config) (*cobra.Command, error) {
	c, _ := command(config)
	return c, nil
}

// command is the command of config and the flags it parses into.
func command(config Config) (*cobra.Command, *flag) {
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	f := &flag{}
	c := &cobra.Command{
		Use:   name,
		Short: description,
		Long:  long,
		Args:  cobra.NoArgs,
		// The deployment pins the version; a server never stops for a
		// newer release.
		Annotations: versiongate.Exempt(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return run(ctx, config.Stderr, f)
		},
	}
	c.Flags().StringVar(&f.Address, "address", ":8080", "Address to listen on")
	c.Flags().BoolVar(&f.ReleasePromote, "release-promote", false, "Also serve release_promote, which cuts stable releases")
	c.Flags().StringVar(&f.MetricsAddress, "metrics-address", "", "Address to serve /metrics on; empty serves none")
	c.Flags().StringVar(&f.GrantApp, "grant-app", "", "Serve persons: the provider App in muster whose grant, the person's user access token of the GitHub App, comes as the Authorization bearer or in X-Muster-Grant-<app>; empty serves no person (a person's call is auth_required, or 401 with --lane)")
	c.Flags().StringVar(&f.GitHubApp, "github-app", "", "The slug of the GitHub App behind --grant-app, which a grant sent as the bearer must be a user token of, as refusals name it; empty is --grant-app")
	c.Flags().StringVar(&f.Installations, "installations", "", "A JSON file of the installations a person's rollout_wait reads as the person, through token exchange at each one's Dex; empty: a person's rollout_wait reaches none")
	c.Flags().StringVar(&f.Lane, "lane", os.Getenv(prolane.EnvAddress), "Serve the organization's principal: pro's lane on loopback (http://127.0.0.1:8081/), which its every GitHub request goes to; default $"+prolane.EnvAddress+"; empty serves no principal")
	c.Flags().StringVar(&f.AppOrganization, "app-organization", "", "The organization's principal: the organization the server serves, whose principal (--app-caller-clients) it is")
	c.Flags().StringVar(&f.AppInstallation, "app-installation", os.Getenv("DEVCTL_APP_INSTALLATION"), "The organization's principal: the installation its rollout_wait reads with the local ServiceAccount; default $DEVCTL_APP_INSTALLATION; empty serves the principal no rollout_wait")
	c.Flags().StringVar(&f.AppOwner, "app-owner", os.Getenv("PRO_APP_OWNER"), "The organization's principal: the GitHub account of the App's home installation, the one main_status reads when its call names none; default $PRO_APP_OWNER")
	c.Flags().StringVar(&f.CallerIssuer, "app-caller-issuer", "", "The organization's principal: the Dex issuer of its tokens, whose discovery document and keys verify them")
	c.Flags().StringVar(&f.CallerAudience, "app-caller-audience", mcpserver.DefaultCallerAudience, "The organization's principal: devctl's own client at the issuer, which its token must name in aud")
	c.Flags().StringSliceVar(&f.CallerClients, "app-caller-clients", nil, "The organization's principal: its clients, comma-separated: a token must be one of them (azp) acting as itself (sub)")
	c.Flags().DurationVar(&f.ProgressInterval, "progress-interval", mcpserver.DefaultProgressInterval, "How often a wait sends notifications/progress; below the registered timeout of the gateway in front")
	c.Flags().DurationVar(&f.NoProgressTimeout, "no-progress-timeout", mcpserver.DefaultNoProgressTimeout, "How long a wait called without a progressToken runs before it answers; below the registered timeout of the gateway in front")
	return c, f
}

func run(ctx context.Context, stderr io.Writer, f *flag) error {
	config, err := configOf(f)
	if err != nil {
		return err
	}
	config.Logger = slog.New(slog.NewJSONHandler(stderr, nil))
	if f.MetricsAddress != "" {
		registry := prometheus.NewRegistry()
		metrics, err := mcpserver.NewMetrics(registry)
		if err != nil {
			return err
		}
		config.Metrics = metrics
		stopMetrics, err := serveMetrics(f.MetricsAddress, registry)
		if err != nil {
			return err
		}
		defer stopMetrics()
	}
	s := mcpserver.New(config)
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	listener, err := net.Listen("tcp", f.Address)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(stderr, "devctl %s serves MCP at http://%s/mcp\n", project.Version(), listener.Addr())
	if app := config.App; app != nil {
		fmt.Fprintf(stderr, "serving the principal clients %s of %s for %s, as the GitHub App's installation through pro's lane at %s\n",
			strings.Join(app.Callers.Clients, ", "), app.Callers.Issuer, app.Organization, app.Lane)
	}
	if f.GrantApp != "" {
		fmt.Fprintf(stderr, "serving persons with their grant of the GitHub App %s, the Authorization bearer or %s%s\n",
			gitHubApp(f), mcpserver.GrantHeaderPrefix, f.GrantApp)
	}

	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		return err
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// configOf is the server's configuration the flags name, without its
// logger and metrics: the organization's principal with --lane, persons with
// --grant-app, both with both.
func configOf(f *flag) (mcpserver.Config, error) {
	if f.ProgressInterval <= 0 {
		return mcpserver.Config{}, fmt.Errorf("--progress-interval must be positive, got %s", f.ProgressInterval)
	}
	if f.NoProgressTimeout <= 0 {
		return mcpserver.Config{}, fmt.Errorf("--no-progress-timeout must be positive, got %s", f.NoProgressTimeout)
	}
	endpoints := agentcli.EndpointsFromEnv()
	config := mcpserver.Config{
		Version:           project.Version(),
		Endpoints:         endpoints,
		ProgressInterval:  f.ProgressInterval,
		NoProgressTimeout: f.NoProgressTimeout,
		ReleasePromote:    f.ReleasePromote,
	}
	app, err := principal(f)
	if err != nil {
		return mcpserver.Config{}, err
	}
	config.App = app
	if f.GrantApp != "" {
		config.Credentials = mcpserver.MusterGrant{
			App:           f.GrantApp,
			GitHubApp:     f.GitHubApp,
			Users:         &mcpserver.GitHubUsers{BaseURL: endpoints.GitHubAPIURL},
			Installations: &mcpserver.GitHubInstallations{BaseURL: endpoints.GitHubAPIURL},
		}
	}
	if f.Installations != "" {
		clusters, err := mcpserver.ReadInstallations(f.Installations)
		if err != nil {
			return mcpserver.Config{}, err
		}
		config.Clusters = clusters
	}
	return config, nil
}

// principal is the organization's principal the flags serve; nil without
// --lane, which its other flags then must not be set without. A person's
// --installations needs --grant-app when --lane is set: without it the
// server serves the principal alone, whose rollout_wait is
// --app-installation's.
func principal(f *flag) (*mcpserver.AppMode, error) {
	if f.Lane == "" {
		if f.AppInstallation != "" {
			return nil, errors.New("--app-installation requires --lane")
		}
		if f.AppOrganization != "" || f.CallerIssuer != "" || len(f.CallerClients) > 0 {
			return nil, errors.New("--app-organization, --app-caller-issuer and --app-caller-clients serve the organization's principal, which --lane turns on")
		}
		return nil, nil
	}
	if f.Installations != "" && f.GrantApp == "" {
		return nil, errors.New("--installations is a person's rollout_wait, and without --grant-app this server serves the organization's principal alone: set --grant-app, or --app-installation for the principal's rollout_wait")
	}
	lane, err := prolane.ParseAddress(f.Lane)
	if err != nil {
		return nil, err
	}
	app := &mcpserver.AppMode{
		Lane:         lane,
		Installation: f.AppInstallation,
		Organization: f.AppOrganization,
		Owner:        f.AppOwner,
		Callers: &mcpserver.CallerTokens{
			Issuer:       f.CallerIssuer,
			Audience:     f.CallerAudience,
			Clients:      f.CallerClients,
			Organization: f.AppOrganization,
		},
	}
	if err := app.Check(); err != nil {
		return nil, fmt.Errorf("%w: set --app-organization, --app-caller-issuer and --app-caller-clients", err)
	}
	return app, nil
}

// gitHubApp is the GitHub App a person's grant is of, as the flags name it.
func gitHubApp(f *flag) string {
	if f.GitHubApp != "" {
		return f.GitHubApp
	}
	return f.GrantApp
}

// serveMetrics serves registry's metrics at /metrics on address until the
// returned stop is called.
func serveMetrics(address string, registry *prometheus.Registry) (func(), error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(listener) }()
	return func() { _ = srv.Close() }, nil
}
