package wait

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/authexec"
	"github.com/giantswarm/devctl/v8/pkg/authstore"
	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
)

type runner struct {
	flag   *flag
	stdout io.Writer
	stderr io.Writer
	// gate is versiongate.Check: an outdated devctl ends the run in the
	// document.
	gate func(noCache bool) error
	// The seams tests replace: the token gates (the App login for the App's
	// owners, the person's own gh login for every other owner), the renewal
	// of an App token refused mid-run, the endpoints and the clock.
	requireGitHub   func(ctx context.Context) (authstore.Token, error)
	personGitHub    func(ctx context.Context) (authstore.Token, error)
	requireCircleCI func(ctx context.Context) (authstore.Token, error)
	renewGitHub     func(ctx context.Context, rejected string) (string, error)
	endpoints       func() agentcli.Endpoints
	clock           func() (agentcli.Clock, error)
	// github is newGitHub: the clients a wait reads GitHub through.
	github func(config githubclient.Config) (prwait.GitHub, prwait.RateSource, prwait.EntryFinder, error)
}

// newGitHub is the GitHub client of config with conditional requests below
// it, its rate and the organisation's team files.
func newGitHub(config githubclient.Config) (prwait.GitHub, prwait.RateSource, prwait.EntryFinder, error) {
	github, conditional, err := githubclient.NewConditional(config)
	if err != nil {
		return nil, nil, nil, err
	}
	return github, conditional, releasewait.TeamFileEntries{GitHub: github.GitHub()}, nil
}

func (r *runner) Run(cmd *cobra.Command, args []string) error {
	ctx, stop := agentcli.InterruptContext(cmd.Context())
	defer stop()
	agentcli.IgnoreHangup()
	return r.run(ctx, args)
}

// FlagError reports a flag cobra could not parse like any other wrong call:
// the document, exit 7.
func (r *runner) FlagError(_ *cobra.Command, err error) error {
	doc := newDocument()
	return agentcli.Report(r.stdout, &doc, agentcli.VerdictGreen, agentcli.FlagError(prwait.Command, err))
}

func (r *runner) run(ctx context.Context, args []string) error {
	doc := newDocument()
	err := agentcli.Interrupted(ctx, r.wait(ctx, args, &doc))
	return agentcli.Report(r.stdout, &doc, agentcli.VerdictGreen, err)
}

func newDocument() prwait.Document {
	return prwait.NewDocument(time.Now())
}

func (r *runner) wait(ctx context.Context, args []string, doc *prwait.Document) error {
	owner, repo, number, err := agentcli.ParsePullRequest(prwait.Command, args)
	if err != nil {
		return err
	}
	doc.Repository, doc.Number = owner+"/"+repo, number
	if r.flag.Timeout <= 0 {
		return fmt.Errorf("--%s must be positive, got %s", flagTimeout, r.flag.Timeout)
	}
	failedLogLines, err := r.flag.FailedLog.TailLines()
	if err != nil {
		return err
	}
	if err := r.gate(false); err != nil {
		return err
	}
	clock, err := r.clock()
	if err != nil {
		return err
	}

	// The gate comes before the first request.
	token, err := authexec.RepositoryToken(ctx, owner, r.requireGitHub, r.personGitHub)
	if err != nil {
		return err
	}
	doc.Identity = authexec.Identity(token)
	// Only the App login renews itself; a refused gh login is the outcome.
	renew := r.renewGitHub
	if doc.Identity != authexec.IdentityApp {
		renew = nil
	}
	endpoints := r.endpoints()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	progress := agentcli.NewProgress(r.stderr, r.flag.Progress)
	// A read that fails in transit or with a 5xx is sent again, not taken
	// as the wait's outcome.
	retrying := &agentcli.Retrying{Clock: clock, Progress: progress, Warn: doc.Warn}
	github, rate, entries, err := r.github(githubclient.Config{
		Logger:      logger,
		AccessToken: token.Value,
		BaseURL:     endpoints.GitHubAPIURL,
		Transport:   retrying,
		Renew:       renew,
	})
	if err != nil {
		return err
	}

	var openCircleCI func(context.Context) (*circleciclient.Client, error)
	fromStatuses := r.flag.CircleCIFromStatuses && failedLogLines == 0
	if !fromStatuses {
		openCircleCI = func(ctx context.Context) (*circleciclient.Client, error) {
			token, err := r.requireCircleCI(ctx)
			if err != nil {
				// Without a failed log to read, the wait judges CircleCI from
				// its commit statuses, as with --circleci-from-statuses.
				if failedLogLines == 0 && errors.Is(err, authstore.ErrAuthRequired) {
					return nil, circleciclient.FromStatuses(err)
				}
				return nil, err
			}
			doc.Warn(token.Warning)
			return circleciclient.New(circleciclient.Config{
				Token:       token.Value,
				TokenSource: token.SourceName(),
				Renew: func(ctx context.Context, _ string) (string, error) {
					token, err := r.requireCircleCI(ctx)
					if err != nil {
						return "", err
					}
					doc.Warn(token.Warning)
					return token.Value, nil
				},
				BaseURL:    circleciclient.BaseURLFromAPIURL(endpoints.CircleCIAPIURL),
				HTTPClient: &http.Client{Transport: retrying},
				Logger:     logger,
			})
		}
	}
	waiter, err := prwait.New(prwait.Config{
		GitHub:               github,
		Rate:                 rate,
		CircleCI:             openCircleCI,
		CircleCIFromStatuses: fromStatuses,
		Entries:              entries,
		Clock:                clock,
		Progress:             progress,
		Timeout:              r.flag.Timeout,
		FailedLogLines:       failedLogLines,
	})
	if err != nil {
		return err
	}

	result, err := waiter.Wait(ctx, owner, repo, number)
	doc.Take(result)
	prwait.PrintFailedJobs(r.stderr, result.FailedJobs)
	return githubclient.ExplainNotFound(err, authexec.NotFoundHint(token, owner))
}
