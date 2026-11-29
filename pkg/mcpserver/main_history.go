package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
)

// ToolMainHistory lists default-branch commits and their own check verdicts.
const ToolMainHistory = "main_history"

const lastGreen = "last-green"

func mainHistoryTool() mcp.Tool {
	return mcp.NewTool(ToolMainHistory,
		mcp.WithDescription("List default-branch commits oldest first with each commit's GitHub check verdict, pull request, closing issue and landing time. landedDuringPrevious flags overlapping checks. Reads one 30-commit history window without waiting. Answers listed, or not_applicable if through is outside the default branch window."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("since", mcp.DefaultString(lastGreen), mcp.Description("Exclusive lower bound, last-green or a commit SHA.")),
		mcp.WithString("through", mcp.Description("Inclusive commit SHA, default the default branch head.")),
		readOnly(),
	)
}

type mainHistoryDocument struct {
	agentcli.Envelope
	Repository string        `json:"repository"`
	Through    string        `json:"through"`
	Since      string        `json:"since"`
	LastGreen  *string       `json:"lastGreen"`
	Truncated  bool          `json:"truncated"`
	Items      []historyItem `json:"items"`
}

type historyItem struct {
	SHA                  string     `json:"sha"`
	Verdict              string     `json:"verdict"`
	PR                   *historyPR `json:"pr"`
	Issue                *string    `json:"issue"`
	LandedAt             time.Time  `json:"landedAt"`
	LandedDuringPrevious bool       `json:"landedDuringPrevious"`
}

type historyPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
}

func (s *Server) mainHistory(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := mainHistoryDocument{
		Envelope: agentcli.NewEnvelope("main history", time.Now()), Items: []historyItem{},
		Since: request.GetString("since", lastGreen), Through: request.GetString("through", ""),
	}
	ctx, cancel := context.WithTimeout(ctx, s.noProgressTimeout)
	defer cancel()
	lane, err := s.runMainHistory(ctx, request, &doc)
	meta := s.meta(ctx, lane, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictListed, err)
	return withMeta(result, meta), err
}

func (s *Server) runMainHistory(ctx context.Context, request mcp.CallToolRequest, doc *mainHistoryDocument) (*laneCall, error) {
	owner, repo, err := repository(request)
	if err != nil {
		return nil, err
	}
	doc.Repository = owner + "/" + repo
	if doc.Since != lastGreen && !shaPattern.MatchString(doc.Since) {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "since must be last-green or a commit SHA, got %q", doc.Since)
	}
	if doc.Through != "" && !shaPattern.MatchString(doc.Through) {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "through must be a commit SHA, got %q", doc.Through)
	}
	lane, err := s.laneCall(request, owner, doc.Repository, true)
	if err != nil {
		return nil, err
	}
	token, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return lane, err
	}
	sources, err := s.sources.PRWait(ctx, token, lane.base())
	if err != nil {
		return lane, err
	}
	if sources.Client == nil {
		return lane, errors.New("main_history requires a GitHub client")
	}
	commits, err := sources.Client.MainHistory(ctx, owner, repo, doc.Through)
	if err != nil {
		var outcome agentcli.ExitCoder
		if errors.As(err, &outcome) {
			return lane, err
		}
		return lane, agentcli.NewExitError(agentcli.ExitUnavailable, agentcli.VerdictUnavailable, "%v", err)
	}
	if len(commits) == 0 {
		if doc.Through != "" {
			return lane, agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "%s is outside the default branch history window of %s", doc.Through, doc.Repository)
		}
		return lane, agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "%s has no default branch head", doc.Repository)
	}
	doc.list(commits)
	return lane, nil
}

func (d *mainHistoryDocument) list(commits []githubclient.HistoryCommit) {
	d.Through = commits[0].OID
	items := []historyItem{}
	for _, commit := range commits {
		verdict := rollupVerdict(commit.StatusCheckRollup.State)
		if verdict == string(agentcli.VerdictGreen) && d.LastGreen == nil {
			d.LastGreen = &commit.OID
		}
		if (d.Since == lastGreen && d.LastGreen != nil) || strings.HasPrefix(commit.OID, d.Since) {
			break
		}
		item := historyItem{SHA: commit.OID, Verdict: verdict, LandedAt: commit.CommittedDate}
		if prs := commit.AssociatedPullRequests.Nodes; len(prs) > 0 && !prs[0].MergedAt.IsZero() {
			pr := prs[0]
			item.PR, item.LandedAt = &historyPR{Number: pr.Number, URL: pr.URL}, pr.MergedAt
			if issues := pr.ClosingIssuesReferences.Nodes; len(issues) > 0 {
				item.Issue = &issues[0].URL
			}
		}
		if parents := commit.Parents.Nodes; len(parents) > 0 {
			item.LandedDuringPrevious = d.overlaps(parents[0], item)
		}
		items = append(items, item)
	}
	d.Truncated = len(items) == len(commits)
	slices.Reverse(items)
	d.Items = items
}

// overlaps says whether item landed before its first parent's checks had
// finished. A parent whose checks never ran, or ran unfinished, counts as
// unfinished: item's own pipeline was then the first to test the parent's
// change, so a red item does not name the culprit by itself.
func (d *mainHistoryDocument) overlaps(parent githubclient.HistoryParent, item historyItem) bool {
	rollup := parent.StatusCheckRollup
	switch rollupVerdict(rollup.State) {
	case string(agentcli.VerdictPending), string(agentcli.VerdictNoChecks):
		return true
	}
	for _, check := range rollup.Contexts.Nodes {
		if check.CompletedAt.After(item.LandedAt) || check.CreatedAt.After(item.LandedAt) || (check.Status != "" && check.Status != "COMPLETED") || check.State == "PENDING" {
			return true
		}
	}
	if rollup.Contexts.PageInfo.HasNextPage {
		d.Warn(fmt.Sprintf("%s has more than %d check contexts; %s counts as landed during them", parent.OID, len(rollup.Contexts.Nodes), item.SHA))
		return true
	}
	return false
}
