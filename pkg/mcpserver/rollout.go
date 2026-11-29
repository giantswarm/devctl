package mcpserver

import (
	"context"
	"net/http"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
	"github.com/giantswarm/devctl/v8/pkg/rolloutwait"
)

// ToolRolloutWait is the rollout wait's name.
const ToolRolloutWait = "rollout_wait"

func rolloutWaitTool(noProgress time.Duration, installations []string, app bool) mcp.Tool {
	access := "The cluster is read as you, through your token exchanged at the installation's Dex. A pr that releases nothing is followed as its merge commit. "
	if app {
		access = "The server reads chart rollouts on its installation with its ServiceAccount. A pr that releases nothing answers no_release. "
	}
	return mcp.NewTool(ToolRolloutWait,
		mcp.WithDescription("Wait until a release runs on an installation, in one call: devctl rollout wait. "+
			"First its images and charts are pullable and its tag pipeline green, then every Flux HelmRelease and App CR of its charts on the installation's management cluster runs the version, Ready, its workloads rolled out. "+
			access+"Name exactly one of version and pr. "+
			progressDescription(noProgress)+
			"Answers devctl's document: verdict rolled_out, rollout_failed, pending, timeout, not_applicable, no_release, rollout_unknown or auth_required, and its exitCode."),
		mcp.WithString("installation", mcp.Required(), mcp.Description("The installation, one of: "+orNone(installations)+".")),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("version", mcp.Description("The release's version, vX.Y.Z or X.Y.Z.")),
		mcp.WithInteger("pr", mcp.Description("The merged pull request whose release to wait for.")),
		mcp.WithString("timeout", mcp.Description("The release and rollout share this budget. "+singlePollDescription(noProgress))),
		mcp.WithArray("images", mcp.WithStringItems(), mcp.Description("Images to wait for besides the ones the repository declares.")),
		mcp.WithArray("charts", mcp.WithStringItems(), mcp.Description("Charts to wait for besides the ones the repository declares, e.g. one a hand-written pipeline pushes.")),
		mcp.WithArray("helmreleases", mcp.WithStringItems(), mcp.Description("HelmReleases to wait for whatever chart they deploy, <name> or <namespace>/<name>.")),
		readOnly(),
	)
}

func (s *Server) rolloutWait(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	installation := request.GetString("installation", "")
	doc := rolloutwait.Document{Envelope: agentcli.NewEnvelope(rolloutwait.Command, time.Now()), Result: rolloutwait.NewResult(installation, installation)}
	doc.Release.Result = releasewait.NewResult(request.GetString("repository", ""))
	if !installationName.MatchString(installation) {
		return answer(&doc, rolloutwait.VerdictRolledOut, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "%q is not an installation name", installation))
	}
	signIn := "sign in to muster again, then call again"
	if s.app != nil {
		doc.Identity = identityApp
		signIn = "check the server's ServiceAccount credentials"
	}
	meta, err := s.observeRelease(ctx, request, installation, doc.Warn, func(ctx context.Context, w releaseObservation, progress *agentcli.Progress) error {
		deadline := s.clock.Now().Add(w.timeout)
		retrying := func(base http.RoundTripper) http.RoundTripper {
			return &agentcli.Retrying{Base: base, Clock: s.clock, Progress: progress, Warn: doc.Warn}
		}
		// The installation is opened before the release wait, so a refusal
		// ends the call at once rather than after the release.
		client, err := s.clusters.Open(ctx, installation, retrying)
		if err != nil {
			return err
		}
		sources, err := s.sources.ReleaseWait(ctx, w.token, w.lane.retrying(s.clock, progress, doc.Warn))
		if err != nil {
			return err
		}
		return rolloutwait.Release{
			Installation:   installation,
			KubeContext:    installation,
			Owner:          w.owner,
			Repo:           w.repo,
			Version:        w.version,
			PR:             w.pr,
			Timeout:        w.timeout,
			ReleaseTimeout: w.timeout,
			Deadline:       deadline,
			SinglePoll:     w.single,
			ReleaseOnly:    s.app != nil,
			Images:         request.GetStringSlice("images", nil),
			Charts:         request.GetStringSlice("charts", nil),
			HelmReleases:   request.GetStringSlice("helmreleases", nil),
			// The server holds no CircleCI credential.
			CircleCIFromStatuses: true,
			SignIn:               signIn,
			Sources:              sources,
			Client:               client,
			Endpoints:            s.endpoints,
			Clock:                s.clock,
			Progress:             progress,
			Warn:                 doc.Warn,
		}.Wait(ctx, &doc)
	})
	result, err := answer(&doc, rolloutwait.VerdictRolledOut, err)
	return withMeta(result, meta), err
}
