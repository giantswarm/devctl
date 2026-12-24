package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/google/go-github/v94/github"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
)

// ToolPRGet is the pull request read's name, served to the organization's
// principal.
const ToolPRGet = "pr_get"

// prGetCommand is the command pr_get's document names.
const prGetCommand = "pr get"

func prGetTool() mcp.Tool {
	return mcp.NewTool(ToolPRGet,
		mcp.WithDescription("Read a pull request without waiting: its state, head, base, draft state, review decision, approvals, changes requested and claim marker. "+
			"Name exactly one of branch (the newest pull request of that head branch of the repository's owner, whatever its state) and number. "+
			"Answers devctl's document: verdict listed with the pull request, not_applicable (exit 3) for a branch without one; _meta[io.giantswarm.devctl/pollAfterMs] says when to read it again."),
		mcp.WithString("repository", mcp.Required(), mcp.Description("The repository, owner/repo.")),
		mcp.WithString("branch", mcp.Description("The pull request's head branch.")),
		mcp.WithInteger("number", mcp.Description("The pull request's number.")),
		readOnly(),
	)
}

// prGetDocument is pr_get's JSON.
type prGetDocument struct {
	agentcli.Envelope
	PullRequest
}

// PullRequest is a pull request as pr_get answers it.
type PullRequest struct {
	Repository     string     `json:"repository"`
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	URL            string     `json:"url"`
	Author         string     `json:"author"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"mergedAt"`
	Draft          bool       `json:"draft"`
	HeadSHA        string     `json:"headSha"`
	HeadRef        string     `json:"headRef"`
	BaseRef        string     `json:"baseRef"`
	MergeableState string     `json:"mergeableState"`
	// ReviewDecision is GitHub's of an open pull request: APPROVED,
	// CHANGES_REQUESTED or REVIEW_REQUIRED; empty when the base requires no
	// review, and for a closed one.
	ReviewDecision string `json:"reviewDecision"`
	// ApprovedBy and ChangesRequested are the reviewers whose latest
	// review approves, or requests changes.
	ApprovedBy       []string  `json:"approvedBy"`
	ChangesRequested []string  `json:"changesRequested"`
	Comments         int       `json:"comments"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
	// Claim is the winning claim marker; nil without one.
	Claim *Claim `json:"claim"`
}

// Claim is the standing claim on a pull request: the marker comment
// <!-- pro-claim {"installation":…,"organization":"…","runner":"…","host":"…","key":"…"} -->
// an App wrote. A person's comment that copies a marker is ignored, and of
// several the lowest comment id wins.
type Claim struct {
	// Ours: the winner names the App's organization.
	Ours         bool      `json:"ours"`
	Installation int64     `json:"installation"`
	Organization string    `json:"organization"`
	Runner       string    `json:"runner"`
	Host         string    `json:"host"`
	By           string    `json:"by"`
	CommentID    int64     `json:"commentId"`
	CommentURL   string    `json:"commentUrl"`
	CreatedAt    time.Time `json:"createdAt"`
	// Claims counts the standing markers.
	Claims int `json:"claims"`
}

func (s *Server) prGet(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	doc := prGetDocument{Envelope: agentcli.NewEnvelope(prGetCommand, time.Now()), PullRequest: PullRequest{ApprovedBy: []string{}, ChangesRequested: []string{}}}
	lane, err := s.runPRGet(ctx, request, &doc)
	meta := s.meta(ctx, lane, err, doc.Warn)
	result, err := answer(&doc, agentcli.VerdictListed, err)
	return withMeta(result, meta), err
}

func (s *Server) runPRGet(ctx context.Context, request mcp.CallToolRequest, doc *prGetDocument) (*laneCall, error) {
	owner, repo, err := repository(request)
	if err != nil {
		return nil, err
	}
	doc.Repository = owner + "/" + repo
	branch, number := request.GetString("branch", ""), request.GetInt("number", 0)
	if (branch == "") == (number == 0) || number < 0 {
		return nil, agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "name exactly one of branch and number, a pull request's number")
	}
	subject := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	if branch != "" {
		subject = fmt.Sprintf("%s/%s:%s", owner, repo, branch)
	}
	lane, err := s.laneCall(request, owner, subject, true)
	if err != nil {
		return nil, err
	}
	githubToken, err := s.credentials.GitHubToken(ctx)
	if err != nil {
		return nil, err
	}
	sources, err := s.sources.PRWait(ctx, githubToken, lane.retrying(s.clock, nil, doc.Warn))
	if err != nil {
		return lane, err
	}
	if sources.Client == nil {
		return lane, errors.New("pr_get reads with a GitHub client, and the server's sources hold none")
	}
	return lane, readPullRequest(ctx, sources.Client, owner, repo, branch, number, s.organization(), &doc.PullRequest)
}

// organization is the App's organization; empty on the persons' server.
func (s *Server) organization() string {
	if s.app == nil {
		return ""
	}
	return s.app.Organization
}

// readPullRequest reads the pull request of branch, or number, into pr: the
// pull request itself, for an open one its review decision, its reviews,
// and its comments when it has any.
func readPullRequest(ctx context.Context, gh *githubclient.Client, owner, repo, branch string, number int, organization string, pr *PullRequest) error {
	if branch != "" {
		newest, err := gh.NewestPullRequestForBranch(ctx, owner, repo, branch)
		if err != nil {
			return err
		}
		if newest == nil {
			return agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "no pull request of %s/%s has the head %s:%s", owner, repo, owner, branch)
		}
		number = newest.GetNumber()
	}
	p, err := gh.PullRequest(ctx, owner, repo, number)
	if githubclient.IsNotFound(err) {
		return agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, "%s/%s#%d is no pull request", owner, repo, number)
	}
	if err != nil {
		return err
	}
	pr.Number, pr.Title, pr.URL, pr.Author = p.GetNumber(), p.GetTitle(), p.GetHTMLURL(), p.GetUser().GetLogin()
	pr.State, pr.Merged, pr.Draft = p.GetState(), p.GetMerged(), p.GetDraft()
	if p.MergedAt != nil {
		pr.MergedAt = &p.MergedAt.Time
	}
	pr.HeadSHA, pr.HeadRef, pr.BaseRef = p.GetHead().GetSHA(), p.GetHead().GetRef(), p.GetBase().GetRef()
	pr.MergeableState, pr.Comments = p.GetMergeableState(), p.GetComments()
	pr.CreatedAt, pr.UpdatedAt = p.GetCreatedAt().Time, p.GetUpdatedAt().Time

	if pr.State == "open" {
		if pr.ReviewDecision, err = gh.ReviewDecision(ctx, owner, repo, number); err != nil {
			return err
		}
	}
	reviews, err := gh.PullRequestReviews(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	pr.ApprovedBy, pr.ChangesRequested = latestReviews(reviews)
	if pr.Comments > 0 {
		comments, err := gh.IssueComments(ctx, owner, repo, number)
		if err != nil {
			return err
		}
		pr.Claim = claimOf(comments, organization)
	}
	return nil
}

// latestReviews are the reviewers whose latest review approves, and those
// whose latest one requests changes, each sorted. A comment review changes
// neither; a dismissed one withdraws the reviewer's.
func latestReviews(reviews []*github.PullRequestReview) ([]string, []string) {
	latest := map[string]string{}
	for _, r := range reviews {
		switch state := r.GetState(); state {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			latest[r.GetUser().GetLogin()] = state
		}
	}
	approved, changes := []string{}, []string{}
	for login, state := range latest {
		switch state {
		case "APPROVED":
			approved = append(approved, login)
		case "CHANGES_REQUESTED":
			changes = append(changes, login)
		}
	}
	slices.Sort(approved)
	slices.Sort(changes)
	return approved, changes
}

// claimMarker is a claim marker comment's JSON.
var claimMarker = regexp.MustCompile(`(?s)<!--\s*pro-claim\s+(\{.*?\})\s*-->`)

// claimOf is the winning claim among comments: the lowest id of the
// markers an App (a bot user) wrote; nil without one. ours: it names
// organization.
func claimOf(comments []*github.IssueComment, organization string) *Claim {
	var winner *Claim
	standing := 0
	for _, c := range comments {
		if c.GetUser().GetType() != "Bot" {
			continue
		}
		match := claimMarker.FindStringSubmatch(c.GetBody())
		if match == nil {
			continue
		}
		var marker struct {
			Installation int64  `json:"installation"`
			Organization string `json:"organization"`
			Runner       string `json:"runner"`
			Host         string `json:"host"`
		}
		if json.Unmarshal([]byte(match[1]), &marker) != nil {
			continue
		}
		standing++
		if winner != nil && winner.CommentID <= c.GetID() {
			continue
		}
		winner = &Claim{
			Ours:         organization != "" && marker.Organization == organization,
			Installation: marker.Installation,
			Organization: marker.Organization,
			Runner:       marker.Runner,
			Host:         marker.Host,
			By:           c.GetUser().GetLogin(),
			CommentID:    c.GetID(),
			CommentURL:   c.GetHTMLURL(),
			CreatedAt:    c.GetCreatedAt().Time,
		}
	}
	if winner != nil {
		winner.Claims = standing
	}
	return winner
}
