// Package prlifecycle opens, readies, closes and reverts pull requests through GitHub.
package prlifecycle

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
)

const openState = "open"

const (
	Open   = "pr open"
	Ready  = "pr ready"
	Close  = "pr close"
	Revert = "pr revert"
)

// Request holds the arguments shared by the command and its tool. Draft and
// KeepBranch take their defaults (true) from the command or tool schema.
type Request struct {
	Command, Repository                      string
	Branch, Issue, Assignee, Comment, Commit string
	Number                                   int
	Draft, KeepBranch                        bool
}

type Document struct {
	agentcli.Envelope
	Repository  string       `json:"repository"`
	Identity    string       `json:"identity,omitempty"`
	PullRequest *PullRequest `json:"pullRequest,omitempty"`
	// Conflict is set for pr revert's opened, listed and conflict only.
	Conflict *bool `json:"conflict,omitempty"`
}

type PullRequest struct {
	Number  int    `json:"number"`
	URL     string `json:"url"`
	HeadSHA string `json:"headSha"`
	Draft   *bool  `json:"draft,omitempty"`
	State   string `json:"state,omitempty"`
}

func (q Request) Document() Document {
	return Document{Envelope: agentcli.NewEnvelope(q.Command, time.Now()), Repository: q.Repository}
}

var (
	repoPath   = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9._-]+$`)
	issueURL   = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9-]+)/([a-zA-Z0-9._-]+)/issues/([1-9][0-9]*)$`)
	shaPattern = regexp.MustCompile(`^[[:xdigit:]]{7,40}$`)
)

func (q Request) validate() error {
	_, repo, ok := strings.Cut(q.Repository, "/")
	if !ok || !repoPath.MatchString(q.Repository) || repo == "." || repo == ".." {
		return fmt.Errorf("repository must be owner/repo, got %q", q.Repository)
	}
	switch q.Command {
	case Ready, Close:
		if q.Number <= 0 {
			return fmt.Errorf("number must be a positive pull request number, got %d", q.Number)
		}
	case Open, Revert:
		if err := plumbing.NewBranchReferenceName(q.Branch).Validate(); err != nil {
			return fmt.Errorf("invalid branch %q: %w", q.Branch, err)
		}
		if q.Issue != "" {
			if _, _, _, err := parseIssue(q.Issue); err != nil {
				return err
			}
		}
		if q.Command == Revert && !shaPattern.MatchString(q.Commit) {
			return fmt.Errorf("commit must be a commit SHA, got %q", q.Commit)
		}
	default:
		return fmt.Errorf("unknown pull request command %q", q.Command)
	}
	return nil
}

func parseIssue(raw string) (string, string, int, error) {
	m := issueURL.FindStringSubmatch(raw)
	if m != nil && m[2] != "." && m[2] != ".." {
		n, err := strconv.Atoi(m[3])
		if err == nil {
			return m[1], m[2], n, nil
		}
	}
	return "", "", 0, fmt.Errorf("issue must be a GitHub issue URL, got %q", raw)
}

// ClientFor supplies the caller's client and identity after the arguments are checked.
type ClientFor func(ctx context.Context, owner string, warn func(string)) (*githubclient.Client, string, error)

func (q Request) Run(ctx context.Context, doc *Document, clientFor ClientFor) error {
	if err := q.validate(); err != nil {
		return err
	}
	owner, name, _ := strings.Cut(q.Repository, "/")
	client, identity, err := clientFor(ctx, owner, doc.Warn)
	if err != nil {
		return err
	}
	doc.Identity = identity
	r := repository{client, owner, name}
	var pr *github.PullRequest
	switch q.Command {
	case Open:
		pr, doc.Verdict, err = r.open(ctx, q)
	case Ready:
		pr, err = r.ready(ctx, q.Number)
		doc.Verdict = VerdictReady
	case Close:
		pr, err = r.close(ctx, q)
		doc.Verdict = VerdictClosed
	case Revert:
		pr, doc.Verdict, err = r.revert(ctx, q)
		// conflict answers only whether the revert applied: a result that
		// tells neither (refused, a failed request or cleanup) carries none.
		switch {
		case doc.Verdict == VerdictConflict:
			doc.Conflict = new(true)
		case err == nil:
			doc.Conflict = new(false)
		}
	}
	if pr != nil {
		doc.PullRequest = &PullRequest{Number: pr.GetNumber(), URL: pr.GetHTMLURL(), HeadSHA: pr.GetHead().GetSHA()}
		if q.Command != Revert {
			doc.PullRequest.Draft, doc.PullRequest.State = new(pr.GetDraft()), pr.GetState()
		}
	}
	if err != nil {
		return &agentcli.RemoteError{Err: err}
	}
	return nil
}

const (
	VerdictOpened   agentcli.Verdict = "opened"
	VerdictReady    agentcli.Verdict = "ready"
	VerdictClosed   agentcli.Verdict = "closed"
	VerdictConflict agentcli.Verdict = "conflict"
)

type repository struct {
	*githubclient.Client
	owner, name string
}

func refused(format string, args ...any) error {
	return agentcli.NewExitError(agentcli.ExitRefused, agentcli.VerdictRefused, format, args...)
}

func subject(message string) string {
	line, _, _ := strings.Cut(message, "\n")
	return strings.TrimSpace(line)
}

func (r repository) openForBranch(ctx context.Context, branch string) (*github.PullRequest, error) {
	opts := &github.PullRequestListOptions{State: openState, Head: r.owner + ":" + branch, ListOptions: github.ListOptions{PerPage: 100}}
	for {
		prs, resp, err := r.GitHub().PullRequests.List(ctx, r.owner, r.name, opts)
		if err != nil {
			return nil, err
		}
		for _, pr := range prs {
			if strings.EqualFold(pr.GetHead().GetRepo().GetFullName(), r.owner+"/"+r.name) {
				return pr, nil
			}
		}
		if resp.NextPage == 0 {
			return nil, nil
		}
		opts.Page = resp.NextPage
	}
}

// createPull also handles two callers that both found no open pull request.
func (r repository) createPull(ctx context.Context, base, branch, title, body string, draft bool) (*github.PullRequest, agentcli.Verdict, error) {
	pr, resp, err := r.GitHub().PullRequests.Create(ctx, r.owner, r.name, github.CreatePullRequest{
		Base: base, Head: branch, Title: &title, Body: &body, Draft: &draft,
	})
	if err != nil && resp != nil && resp.StatusCode == http.StatusUnprocessableEntity {
		if existing, findErr := r.openForBranch(ctx, branch); findErr == nil && existing != nil {
			return existing, agentcli.VerdictListed, nil
		}
	}
	return pr, VerdictOpened, err
}
