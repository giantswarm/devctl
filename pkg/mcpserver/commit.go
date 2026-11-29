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

// The names of the commit tools, served in App mode.
const (
	ToolCommitWait = "commit_wait"
	ToolMainStatus = "main_status"
)

// mainStatusCommand is the command main_status's document names.
const mainStatusCommand = "main status"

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
	forge, err := s.runCommitWait(ctx, request, &doc)
	meta := s.meta(ctx, forge, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictGreen, err)
	return withMeta(result, meta), err
}

func (s *Server) runCommitWait(ctx context.Context, request mcp.CallToolRequest, doc *prwait.CommitDocument) (*forgeCall, error) {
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
	forge, err := s.forgeCall(request, owner, subject, single)
	if err != nil {
		return nil, err
	}
	githubToken, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return nil, err
	}
	doc.Identity = identityApp
	return forge, s.keepAlive(ctx, progressToken(request), subject, func(progress *agentcli.Progress) error {
		sources, err := s.sources.PRWait(ctx, githubToken, forge.retrying(s.clock, progress, doc.Warn))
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

func mainStatusTool() mcp.Tool {
	return mcp.NewTool(ToolMainStatus,
		mcp.WithDescription("Read main's verdict in every repository of an account the App reads, without waiting: GitHub's check rollup of the head of each one's default branch, "+
			"green, red, pending or no_checks, archived and empty repositories left out. Each GraphQL query reads up to 25 repositories. If GitHub cannot supply a page, poll again after _meta.nextPollMs (unavailable, exit 15). "+
			"Answers devctl's document: verdict listed with repositories, each with its head and verdict, and the count of each verdict; in App mode _meta.nextPollMs says when to read it again."),
		mcp.WithString("owner", mcp.Description("The account, an organization or user; default the App's home installation's account.")),
		readOnly(),
	)
}

// mainStatusDocument is main_status's JSON.
type mainStatusDocument struct {
	agentcli.Envelope
	Owner        string         `json:"owner"`
	Repositories []MainStatus   `json:"repositories"`
	Counts       map[string]int `json:"counts"`
}

// MainStatus is main's verdict in one repository.
type MainStatus struct {
	Repository  string    `json:"repository"`
	Branch      string    `json:"branch"`
	SHA         string    `json:"sha"`
	CommittedAt time.Time `json:"committedAt"`
	// Verdict is green, red, pending or no_checks.
	Verdict string `json:"verdict"`
	// State is GitHub's rollup state the verdict comes from: SUCCESS,
	// FAILURE, ERROR, PENDING or EXPECTED; empty when nothing reported.
	State string `json:"state"`
}

// accountPattern is a GitHub account's login.
var accountPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

func (s *Server) mainStatus(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := mainStatusDocument{Envelope: agentcli.NewEnvelope(mainStatusCommand, time.Now()), Repositories: []MainStatus{}, Counts: map[string]int{}}
	forge, err := s.runMainStatus(ctx, request, &doc)
	meta := s.meta(ctx, forge, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictListed, err)
	return withMeta(result, meta), err
}

func (s *Server) runMainStatus(ctx context.Context, request mcp.CallToolRequest, doc *mainStatusDocument) (*forgeCall, error) {
	owner := request.GetString("owner", "")
	if owner == "" && s.app != nil {
		owner = s.app.Owner
	}
	doc.Owner = owner
	if !accountPattern.MatchString(owner) {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "%q is not a GitHub account: name one as owner", owner)
	}
	forge, err := s.forgeCall(request, owner, owner, true)
	if err != nil {
		return nil, err
	}
	githubToken, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return nil, err
	}
	sources, err := s.sources.PRWait(ctx, githubToken, forge.retrying(s.clock, nil, doc.Warn))
	if err != nil {
		return forge, err
	}
	if sources.Client == nil {
		return forge, errors.New("main_status reads with a GitHub client, and the server's sources hold none")
	}
	rollups, err := sources.Client.MainRollups(ctx, owner)
	if githubclient.IsNotFound(err) {
		return forge, agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "GitHub knows no account %s the App reads", owner)
	}
	if err != nil {
		var outcome agentcli.ExitCoder
		if errors.As(err, &outcome) {
			return forge, err
		}
		return forge, agentcli.NewExitError(agentcli.ExitUnavailable, agentcli.VerdictUnavailable, "%v", err)
	}
	for _, r := range rollups {
		if r.Branch == "" {
			continue
		}
		status := MainStatus{Repository: r.Repository, Branch: r.Branch, SHA: r.SHA, CommittedAt: r.CommittedAt, Verdict: rollupVerdict(r.State), State: r.State}
		doc.Repositories = append(doc.Repositories, status)
		doc.Counts[status.Verdict]++
	}
	return forge, nil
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
