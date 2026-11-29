package mcpserver

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
)

// The names of the commit tools.
const (
	ToolCommitWait = "commit_wait"
	ToolMainStatus = "main_status"
)

func commitWaitTool(noProgress time.Duration) mcp.Tool {
	return mcp.NewTool(ToolCommitWait,
		mcp.WithDescription("Wait until a commit without a pull request is green or red, in one call: pr_wait's verdict for the head of a branch (ref, the default branch when empty) or for the commit sha on it. "+
			"No context is required of a commit that is on its branch already: every check run, status, Actions run and CircleCI job of it finishes without failing. "+
			progressDescription(noProgress)+
			"With timeout 0s it answers after one poll instead. "+
			"Answers devctl's document: verdict green, red, timeout, pending, not_applicable, approval_required or auth_required, and its exitCode."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("ref", mcp.Description("The branch, its head the commit unless sha is set; default the repository's default branch.")),
		mcp.WithString("sha", mcp.Description("The commit, judged on ref, instead of the branch's head.")),
		mcp.WithString("timeout", mcp.Description(singlePollDescription(noProgress))),
		readOnly(),
	)
}

// shaPattern is a commit's id, abbreviated or full.
var shaPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

func (s *Server) commitWait(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := prwait.NewCommitDocument(time.Now())
	lane, err := s.runCommitWait(ctx, request, &doc)
	meta := s.meta(ctx, lane, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictGreen, err)
	return withMeta(result, meta), err
}

func (s *Server) runCommitWait(ctx context.Context, request mcp.CallToolRequest, doc *prwait.CommitDocument) (*laneCall, error) {
	owner, repo, err := repository(request)
	if err != nil {
		return nil, err
	}
	ref, sha := request.GetString("ref", ""), request.GetString("sha", "")
	doc.Repository, doc.Ref, doc.HeadSHA = owner+"/"+repo, ref, sha
	if strings.ContainsAny(ref, " \t\n~^:?*[\\") || strings.Contains(ref, "..") {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "%q is not a branch", ref)
	}
	if sha != "" && !shaPattern.MatchString(sha) {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "%q is not a commit: expected 7 to 40 lowercase hex digits", sha)
	}
	timeout, single, err := s.waitTimeoutOf(request, ToolCommitWait, doc.Warn)
	if err != nil {
		return nil, err
	}
	// The subject is the default branch's head, a branch's, or a commit.
	subject := owner + "/" + repo
	switch {
	case sha != "":
		subject += "@" + sha
	case ref != "":
		subject += "@" + ref
	}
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
		if sources.Client == nil {
			return errors.New("commit_wait reads with a GitHub client, and the server's sources hold none")
		}
		waiter, err := prwait.New(prwait.Config{
			GitHub:  sources.GitHub,
			Commits: sources.Client,
			Rate:    sources.Rate,
			Entries: sources.Entries,
			// The server holds no CircleCI credential.
			CircleCIFromStatuses: true,
			Clock:                s.clock,
			Progress:             progress,
			Timeout:              timeout,
			SinglePoll:           single,
		})
		if err != nil {
			return err
		}
		result, err := waiter.WaitCommit(ctx, owner, repo, ref, sha)
		if githubclient.IsNotFound(err) {
			err = agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "%v", err)
		}
		doc.Take(result)
		return err
	})
}
