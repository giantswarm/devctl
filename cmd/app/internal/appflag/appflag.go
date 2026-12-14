// Package appflag holds the flags app create and app installation share and
// wires the engine they run on the person's laptop.
package appflag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/authstore"
	"github.com/giantswarm/devctl/v8/pkg/githubapp"
)

// DefaultTimeout bounds the wait for each of the person's clicks.
const DefaultTimeout = 10 * time.Minute

// Flags are the flags of both commands.
type Flags struct {
	Vault             string
	Timeout           time.Duration
	GithubTokenEnvVar string
}

// Init declares the flags on cmd.
func (f *Flags) Init(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.Vault, "vault", "", "1Password vault that holds the App's item, titled with the App's name (required).")
	cmd.Flags().DurationVar(&f.Timeout, "timeout", DefaultTimeout, "How long each of your clicks on GitHub's pages is waited for.")
	cmd.Flags().StringVar(&f.GithubTokenEnvVar, "github-token-envvar", "", "Environment variable holding a GitHub token that overrides the devctl GitHub App login; empty means $DEVCTL_GITHUB_TOKEN, $GITHUB_TOKEN or $OPSCTL_GITHUB_TOKEN.")
}

// Validate checks the arguments and the flags: one App name, a vault, a
// positive timeout.
func (f *Flags) Validate(args []string) error {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New("name the App: its directory under apps/ in giantswarm/github")
	}
	if strings.TrimSpace(f.Vault) == "" {
		return errors.New("--vault names the 1Password vault of the App's item")
	}
	if f.Timeout <= 0 {
		return fmt.Errorf("--timeout must be positive, got %s", f.Timeout)
	}
	return nil
}

// Env is the engine on the person's laptop: their GitHub token, their
// browser and their 1Password CLI, progress on stderr.
func (f *Flags) Env(ctx context.Context, stderr io.Writer) (*githubapp.Env, error) {
	var envVars []string
	if f.GithubTokenEnvVar != "" {
		envVars = []string{f.GithubTokenEnvVar}
	}
	token, err := authstore.ResolveGitHub(ctx, envVars...)
	if err != nil {
		return nil, err
	}
	token.WarnOnce(stderr)
	gh, err := github.NewClient(github.WithAuthToken(token.Value), github.WithTimeout(time.Minute))
	if err != nil {
		return nil, err
	}
	return &githubapp.Env{
		GitHub:   gh,
		HTTP:     &http.Client{Timeout: time.Minute},
		Vault:    &githubapp.OnePassword{Vault: strings.TrimSpace(f.Vault)},
		Open:     authstore.OpenBrowser,
		Progress: stderr,
		Timeout:  f.Timeout,
	}, nil
}
