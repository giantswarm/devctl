package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prlifecycle"
)

const (
	ToolPROpen   = "pr_open"
	ToolPRReady  = "pr_ready"
	ToolPRClose  = "pr_close"
	ToolPRRevert = "pr_revert"
)

func lifecycleRepository() mcp.ToolOption {
	return mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo."))
}

func lifecycleNumber() mcp.ToolOption {
	return mcp.WithInteger("number", mcp.Required(), mcp.Description("The pull request's number."))
}

func prOpenTool() mcp.Tool {
	return mcp.NewTool(ToolPROpen,
		mcp.WithDescription("Open a pull request onto the default branch. Answers opened or listed with the existing pull request, not_applicable for a missing branch, or refused if no commits are ahead."),
		lifecycleRepository(),
		mcp.WithString("branch", mcp.Required(), mcp.Description("The head branch in this repository.")),
		mcp.WithBoolean("draft", mcp.DefaultBool(true), mcp.Description("Open a draft (default true).")),
		mcp.WithString("issue", mcp.Description("Optional GitHub issue URL for the title and a Towards link. Without an issue the head commit supplies the title.")),
		mcp.WithString("assignee", mcp.Description("Optional GitHub login to assign to a new pull request.")),
		writes(true))
}

func prReadyTool() mcp.Tool {
	return mcp.NewTool(ToolPRReady,
		mcp.WithDescription("Mark an open draft ready for review. An already-ready pull request also answers ready. Closed and merged pull requests are refused."),
		lifecycleRepository(), lifecycleNumber(), writes(true))
}

func prCloseTool() mcp.Tool {
	return mcp.NewTool(ToolPRClose,
		mcp.WithDescription("Close a pull request. An already-closed pull request also answers closed. Merged pull requests are refused."),
		lifecycleRepository(), lifecycleNumber(),
		mcp.WithBoolean("keepBranch", mcp.DefaultBool(true), mcp.Description("Keep the head branch (default true). False deletes it when it belongs to this repository.")),
		mcp.WithString("comment", mcp.Description("Optional reason to post before closing.")),
		writes(true))
}

func prRevertTool() mcp.Tool {
	return mcp.NewTool(ToolPRRevert,
		mcp.WithDescription("Open a ready pull request reverting a commit on the default branch. Answers opened or listed with the pull request and conflict false, or conflict with conflict true after cleaning up the branch."),
		lifecycleRepository(),
		mcp.WithString("commit", mcp.Required(), mcp.Description("SHA of the default-branch commit to revert.")),
		mcp.WithString("branch", mcp.Required(), mcp.Description("New branch for the revert. An open pull request for this head is returned on retry.")),
		writes(true))
}

func (s *Server) prLifecycle(command string) server.ToolHandlerFunc {
	return func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		q := prlifecycle.Request{
			Command: command, Repository: request.GetString("repository", ""), Number: request.GetInt("number", 0),
			Branch: request.GetString("branch", ""), Issue: request.GetString("issue", ""), Assignee: request.GetString("assignee", ""),
			Draft: request.GetBool("draft", true), KeepBranch: request.GetBool("keepBranch", true),
			Comment: request.GetString("comment", ""), Commit: request.GetString("commit", ""),
		}
		doc := q.Document()
		err := s.runLifecycle(ctx, q, &doc)
		return answer(&doc, doc.Verdict, err)
	}
}

// Serialize calls on one head or PR. In particular two cancellations must
// not both read an open PR and post the same reason before either closes it.
func (s *Server) runLifecycle(ctx context.Context, q prlifecycle.Request, doc *prlifecycle.Document) error {
	repository := strings.ToLower(q.Repository)
	key := fmt.Sprintf("%s#%d", repository, q.Number)
	if q.Command == prlifecycle.Open || q.Command == prlifecycle.Revert {
		key = repository + ":" + q.Branch
	}
	unlock, err := s.pulls.lock(ctx, key, true, nil)
	if err != nil {
		return err
	}
	defer unlock()
	return q.Run(ctx, doc, s.lifecycleClient)
}

func (s *Server) lifecycleClient(ctx context.Context, _ string, warn func(string)) (*githubclient.Client, string, error) {
	token, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return nil, "", err
	}
	sources, err := s.sources.PRWait(ctx, token, &agentcli.Retrying{Clock: s.clock, Warn: warn})
	if err == nil && sources.Client == nil {
		err = errors.New("pull request writes require a GitHub client")
	}
	return sources.Client, identityApp, err
}
