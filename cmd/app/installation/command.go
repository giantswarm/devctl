package installation

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/app/internal/appflag"
	"github.com/giantswarm/devctl/v8/pkg/githubapp"
)

const (
	name        = "installation <name>"
	description = "Make a GitHub App's installation match its declared installation.json."
	long        = `Make the installation of the GitHub App <name> on the giantswarm organisation
match apps/<name>/installation.json on giantswarm/github's default branch:
{"repositories": "all"} or a list of repository names.

devctl acts as the App itself, with the private key of the 1Password item
<name> in the vault --vault (written by devctl app create), read through your
signed-in 1Password CLI (op) into its own process.

  - No installation yet: the App's installation page opens with the
    organisation and the declared repositories preselected. Click "Install".
  - The installation's id goes into the item as installation-id when the
    item lacks it or holds another.
  - All repositories against a declared list, or the other way around:
    GitHub's API cannot switch that, so the installation's settings page
    opens, and devctl waits for your Save.
  - A declared list: each missing repository is added, then each other one
    removed, and the selection read back. GitHub takes these changes only
    from a classic token with the repo scope of an admin of the
    repositories, which the devctl App login is not:
    GITHUB_TOKEN="$(gh auth token)" devctl app installation <name> ...

It finishes what devctl app create left when the Install click did not come.
The output is the installation's id and the repositories it reaches; no
credential is printed.

Example:
  devctl app installation giantswarm-example --vault Engineering`
)

type Config struct {
	Stderr io.Writer
	Stdout io.Writer
}

func New(config Config) (*cobra.Command, error) {
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	if config.Stdout == nil {
		config.Stdout = os.Stdout
	}
	f := &appflag.Flags{}
	r := &runner{flag: f, stdout: config.Stdout, stderr: config.Stderr, env: f.Env}
	c := &cobra.Command{
		Use:   name,
		Short: description,
		Long:  long,
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return r.run(cmd.Context(), args)
		},
	}
	f.Init(c)
	return c, nil
}

type runner struct {
	flag   *appflag.Flags
	stdout io.Writer
	stderr io.Writer
	// env is the engine; tests inject a fake GitHub and a fake vault.
	env func(ctx context.Context, stderr io.Writer) (*githubapp.Env, error)
}

func (r *runner) run(ctx context.Context, args []string) error {
	if err := r.flag.Validate(args); err != nil {
		return err
	}
	env, err := r.env(ctx, r.stderr)
	if err != nil {
		return err
	}
	res, err := env.Install(ctx, strings.TrimSpace(args[0]))
	if res != nil {
		if _, werr := fmt.Fprint(r.stdout, res.Text()); werr != nil && err == nil {
			err = werr
		}
	}
	return err
}
