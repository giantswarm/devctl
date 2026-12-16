package mcpserver

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/sirupsen/logrus"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prmerge"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/releasepromote"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
)

// PRWaitSources are what a pull request wait reads.
type PRWaitSources struct {
	GitHub  prwait.GitHub
	Rate    prwait.RateSource
	Entries prwait.EntryFinder
	// Client is the client behind GitHub, which the principal's pr_get,
	// commit_wait and main_status read with too; nil from a test double.
	Client *githubclient.Client
	// CircleCILogs finds the CircleCI jobs red commit statuses link and
	// reads their failed steps, for failedLog; nil reads none.
	CircleCILogs prwait.CircleCIJobs
}

// PRMergeSources are what a merge reads and writes, its release wait
// aside, which reads [Sources.ReleaseWait]'s.
type PRMergeSources struct {
	GitHub  prmerge.GitHub
	Rate    prwait.RateSource
	Entries prwait.EntryFinder
	// Policy is the repository's opt-out; nil reads the team files through
	// GitHub, a *githubclient.Client.
	Policy prmerge.Policy
	// CircleCILogs is PRWaitSources.CircleCILogs.
	CircleCILogs prwait.CircleCIJobs
}

// Sources build the clients of one call from the person's token; the
// requests go through transport.
type Sources interface {
	PRWait(ctx context.Context, token string, transport http.RoundTripper) (PRWaitSources, error)
	PRMerge(ctx context.Context, token string, transport http.RoundTripper) (PRMergeSources, error)
	ReleaseWait(ctx context.Context, token string, transport http.RoundTripper) (*releasewait.Sources, error)
	ReleasePromote(ctx context.Context, token string, transport http.RoundTripper) (*releasepromote.Sources, error)
}

// GitHubSources are the clients of GitHub and the registries at Endpoints.
// The server has no CircleCI credential, so a pull request's CircleCI state
// is the commit statuses CircleCI posts to GitHub, and a failed job's log is
// read anonymously: a public project's alone. The private registry is read
// anonymously.
type GitHubSources struct {
	Endpoints agentcli.Endpoints
	// NoAuthorization builds the GitHub clients without a token, for the
	// principal's lane, which authorizes every request itself.
	NoAuthorization bool
}

// PRWait implements [Sources].
func (g GitHubSources) PRWait(_ context.Context, token string, transport http.RoundTripper) (PRWaitSources, error) {
	github, conditional, err := g.client(token, transport)
	if err != nil {
		return PRWaitSources{}, err
	}
	logs, err := g.circleCILogs()
	if err != nil {
		return PRWaitSources{}, err
	}
	return PRWaitSources{GitHub: github, Rate: conditional, Entries: releasewait.TeamFileEntries{GitHub: github.GitHub()}, Client: github, CircleCILogs: logs}, nil
}

// PRMerge implements [Sources].
func (g GitHubSources) PRMerge(_ context.Context, token string, transport http.RoundTripper) (PRMergeSources, error) {
	github, conditional, err := g.client(token, transport)
	if err != nil {
		return PRMergeSources{}, err
	}
	logs, err := g.circleCILogs()
	if err != nil {
		return PRMergeSources{}, err
	}
	return PRMergeSources{GitHub: github, Rate: conditional, Entries: releasewait.TeamFileEntries{GitHub: github.GitHub()}, CircleCILogs: logs}, nil
}

// MaxCircleCIOutputBytes is how much of a CircleCI job's failed-step output
// the server keeps, its end, before it takes the tail.
const MaxCircleCIOutputBytes = 1 << 20

// circleCILogs is an anonymous CircleCI client. It sends through the
// default transport, never a call's: the principal's lane is GitHub's.
func (g GitHubSources) circleCILogs() (prwait.CircleCIJobs, error) {
	client, err := circleciclient.New(circleciclient.Config{
		Anonymous:      true,
		BaseURL:        circleciclient.BaseURLFromAPIURL(g.Endpoints.CircleCIAPIURL),
		MaxOutputBytes: MaxCircleCIOutputBytes,
	})
	if err != nil {
		return nil, err
	}
	return anonymousCircleCI{client}, nil
}

// anonymousCircleCI says why CircleCI hides a job: it shows a private
// project's jobs to a token alone.
type anonymousCircleCI struct {
	client *circleciclient.Client
}

// ListWorkflowJobs implements [prwait.CircleCIJobs].
func (a anonymousCircleCI) ListWorkflowJobs(ctx context.Context, workflowID string) ([]circleciclient.Job, error) {
	jobs, err := a.client.ListWorkflowJobs(ctx, workflowID)
	if circleciclient.IsNotFound(err) {
		return nil, fmt.Errorf("CircleCI shows workflow %s to a token alone, and this server holds none: a private project's logs are unreadable here", workflowID)
	}
	return jobs, err
}

// FailedStepsOutput implements [prwait.CircleCIJobs].
func (a anonymousCircleCI) FailedStepsOutput(ctx context.Context, org, repo string, number int64) (string, error) {
	output, err := a.client.FailedStepsOutput(ctx, org, repo, number)
	if circleciclient.IsNotFound(err) {
		return "", fmt.Errorf("CircleCI shows job %d of %s/%s to a token alone, and this server holds none: a private project's logs are unreadable here", number, org, repo)
	}
	return output, err
}

// ReleasePromote implements [Sources]: the person's token, never renewed.
func (g GitHubSources) ReleasePromote(_ context.Context, token string, transport http.RoundTripper) (*releasepromote.Sources, error) {
	return releasepromote.NewSources(g.Endpoints, transport, releasepromote.Credentials{
		GitHubToken: token,
		Identity:    releasepromote.Identity{Source: IdentitySource},
	})
}

// identityApp is a wait's and a merge's identity on the server: a GitHub
// App's token, the person's of their grant or, for the organization's
// principal, the workspace App installation's.
const identityApp = "app"

// IdentitySource is a promotion's identity source on the server: the token
// the platform handed over for the person.
const IdentitySource = "platform"

// client is the GitHub client of token with conditional requests below it.
func (g GitHubSources) client(token string, transport http.RoundTripper) (*githubclient.Client, *githubclient.Conditional, error) {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	return githubclient.NewConditional(githubclient.Config{
		Logger:          logger,
		AccessToken:     token,
		BaseURL:         g.Endpoints.GitHubAPIURL,
		Transport:       transport,
		NoAuthorization: g.NoAuthorization,
	})
}

// ReleaseWait implements [Sources]: no CircleCI client, the wait reads
// CircleCI through the commit statuses of the tag's commit.
func (g GitHubSources) ReleaseWait(_ context.Context, token string, transport http.RoundTripper) (*releasewait.Sources, error) {
	sources, err := releasewait.NewSources(g.Endpoints, transport, releasewait.Credentials{GitHubToken: token, NoAuthorization: g.NoAuthorization})
	if err != nil {
		return nil, err
	}
	sources.CircleCI = nil
	return sources, nil
}
