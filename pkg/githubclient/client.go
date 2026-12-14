package githubclient

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/giantswarm/microerror"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/google/go-github/v93/github"
	"github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
)

type Config struct {
	Logger      *logrus.Logger
	AccessToken string
	DryRun      bool
	// BaseURL points the client at another GitHub API host (an enterprise
	// instance, a test double); empty means api.github.com.
	BaseURL string
	// Transport sends the requests, under the token the client adds; nil
	// means http.DefaultTransport. A caller counting the requests builds
	// its counter here.
	Transport http.RoundTripper
	// Renew is asked for another token when GitHub answers 401 to the one an
	// API request carried (an expired or superseded App user token): the
	// request is sent once more with the token it returns, and an error it
	// returns is the request's. Nil sends every request with AccessToken.
	Renew func(ctx context.Context, rejected string) (string, error)
	// NoAuthorization sends every request without a token, for a proxy at
	// BaseURL that authorizes them itself (devctl serve's App mode, whose
	// requests pro's lane sends with the App installation's token).
	// AccessToken and Renew must then be empty.
	NoAuthorization bool
}

type Client struct {
	logger      *logrus.Logger
	accessToken string
	workDir     string
	dryRun      bool
	ghClient    *github.Client
	// download fetches what an API answer redirects to, a signed URL, with
	// the transport underneath and without the token.
	download *http.Client
}

func New(config Config) (*Client, error) {
	if config.Logger == nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.Logger must not be empty", config)
	}
	switch {
	case config.NoAuthorization && (config.AccessToken != "" || config.Renew != nil):
		return nil, microerror.Maskf(invalidConfigError, "%T.NoAuthorization excludes AccessToken and Renew", config)
	case !config.NoAuthorization && config.AccessToken == "":
		return nil, microerror.Maskf(invalidConfigError, "%T.AccessToken must not be empty", config)
	}

	base := config.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	var transport http.RoundTripper = &oauth2.Transport{
		Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: config.AccessToken}),
		Base:   base,
	}
	switch {
	case config.NoAuthorization:
		transport = base
	case config.Renew != nil:
		transport = &reauthorizing{base: base, renew: config.Renew, token: config.AccessToken}
	}
	if config.DryRun {
		transport = &dryRunTransport{inner: transport, logger: config.Logger}
		config.Logger.Info("[dry-run] GitHub API mutations will be skipped")
	}

	opts := []github.ClientOptionsFunc{github.WithHTTPClient(&http.Client{Transport: transport})}
	if config.BaseURL != "" {
		opts = append(opts, github.WithEnterpriseURLs(config.BaseURL, config.BaseURL))
	}
	ghClient, err := github.NewClient(opts...)
	if err != nil {
		return nil, microerror.Mask(err)
	}

	c := &Client{
		dryRun:      config.DryRun,
		logger:      config.Logger,
		accessToken: config.AccessToken,
		ghClient:    ghClient,
		download:    &http.Client{Transport: base, Timeout: 2 * time.Minute},
	}

	return c, nil
}

func (c *Client) CloneRepository(ctx context.Context, owner, repo, workDir string) error {
	c.workDir = workDir
	_, err := git.PlainClone(workDir, false, &git.CloneOptions{
		URL:      fmt.Sprintf("https://github.com/%s/%s", owner, repo),
		Auth:     c.gitAuth(),
		Progress: os.Stdout,
	})

	return microerror.Mask(err)
}

// gitAuth is the token as git's HTTP basic auth, sent the way a token in the
// remote URL would be. It stays out of the URL so that no git error, which
// quotes the URL, and no .git/config carries it.
func (c *Client) gitAuth() *githttp.BasicAuth {
	return &githttp.BasicAuth{Username: c.accessToken}
}

func (c *Client) CreateBranch(ctx context.Context, newBranch string) error {
	repo, err := git.PlainOpen(c.workDir)
	if err != nil {
		return microerror.Mask(err)
	}

	// Get the current HEAD
	head, err := repo.Head()
	if err != nil {
		return microerror.Mask(err)
	}

	// Create and checkout new branch
	worktree, err := repo.Worktree()
	if err != nil {
		return microerror.Mask(err)
	}

	c.logger.Infof("creating new branch %s", newBranch)
	err = worktree.Checkout(&git.CheckoutOptions{
		Branch: plumbing.NewBranchReferenceName(newBranch),
		Create: true,
		Hash:   head.Hash(),
	})
	if err != nil {
		return microerror.Mask(err)
	}

	c.logger.Infof("created branch %s", newBranch)
	return nil
}

func (c *Client) CommitAndPush(ctx context.Context, owner, repo, branch, message string) error {
	gitRepo, err := git.PlainOpen(c.workDir)
	if err != nil {
		return microerror.Mask(err)
	}

	// Get the worktree
	worktree, err := gitRepo.Worktree()
	if err != nil {
		return microerror.Mask(err)
	}

	// Stage all changes
	_, err = worktree.Add(".")
	if err != nil {
		return microerror.Mask(err)
	}

	// Commit changes
	_, err = worktree.Commit(message, &git.CommitOptions{})
	if err != nil {
		return microerror.Mask(err)
	}

	// Push changes
	err = gitRepo.Push(&git.PushOptions{
		RemoteName: "origin",
		Auth:       c.gitAuth(),
		RefSpecs:   []config.RefSpec{config.RefSpec(fmt.Sprintf("refs/heads/%s:refs/heads/%s", branch, branch))},
	})
	if err != nil {
		return microerror.Mask(err)
	}

	c.logger.Infof("pushed changes to branch %s", branch)
	return nil
}

func (c *Client) CreatePullRequest(ctx context.Context, owner, repo, head, title string) (*github.PullRequest, error) {
	client := c.GetUnderlyingClient(ctx)
	newPR := github.CreatePullRequest{
		Title: new(title),
		Head:  head,
		Base:  "main",
		Body:  new(title),
	}

	pr, _, err := client.PullRequests.Create(ctx, owner, repo, newPR)
	if err != nil {
		return nil, microerror.Mask(err)
	}

	return pr, nil
}

func (c *Client) WaitForPRMerge(ctx context.Context, owner, repo string, prNumber int, timeout time.Duration) error {
	client := c.GetUnderlyingClient(ctx)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		pr, _, err := client.PullRequests.Get(ctx, owner, repo, prNumber)
		if err != nil {
			return microerror.Mask(err)
		}

		if pr.Merged != nil && *pr.Merged {
			c.logger.Infof("PR #%d was merged", prNumber)
			return nil
		}

		select {
		case <-ticker.C:
			c.logger.Infof("Waiting for PR #%d to be merged", prNumber)
		case <-ctx.Done():
			return microerror.Maskf(invalidConfigError, "PR #%d was not merged within %v", prNumber, timeout)
		}
	}
}

// GetUnderlyingClient returns the underlying go-github client.
func (c *Client) GetUnderlyingClient(ctx context.Context) *github.Client {
	return c.ghClient
}
