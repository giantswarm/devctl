package create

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
	name        = "create <name>"
	description = "Create a GitHub App giantswarm/github declares, its credentials into 1Password, and install it."
	long        = `Create the GitHub App <name> that giantswarm/github declares on its default
branch (apps/<name>/manifest.json and installation.json), through GitHub's
manifest flow, and install it as declared. Run it on your own laptop: GitHub's
pages open in your browser, and the credentials go into your 1Password.

  1. A page on a loopback listener posts the manifest to the giantswarm
     organisation. Click "Create GitHub App" on GitHub's page.
  2. GitHub redirects back with a one-time code, which devctl converts in
     its own process (POST /app-manifests/<code>/conversions).
  3. The answer goes into the 1Password item <name> in the vault --vault, in
     one write, through your signed-in 1Password CLI (op): app-id, client-id
     and slug as text, client-secret, private-key and webhook-secret (when
     the App has a webhook) concealed.
  4. The browser goes on to the App's installation page with the
     organisation and the declared repositories preselected. Click
     "Install"; devctl records installation-id in the same item and makes
     the installation match installation.json.

No credential is printed, logged, written to a file or put on the clipboard;
the output is the App's ids, its slug and the item's field names.

Refused before any click, nothing written: an App not declared on the default
branch, an App GitHub already knows by the name, an item of the name in the
vault, a declared repository the organisation lacks. Refused after the Create
click, nothing written: a redirect whose state is not this run's, and no
redirect within --timeout. An Install click that does not come within
--timeout leaves the credentials in the item: devctl app installation <name>
finishes the installation, and no second App is created.

GitHub is read with the devctl GitHub App login (devctl auth login), or the
token in --github-token-envvar ($DEVCTL_GITHUB_TOKEN, $GITHUB_TOKEN or
$OPSCTL_GITHUB_TOKEN) overriding it. 1Password is the op CLI signed in, through
the desktop app's integration or op signin; $OP_ACCOUNT chooses the account.

Example:
  devctl app create giantswarm-example --vault Engineering`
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
	res, err := env.Create(ctx, strings.TrimSpace(args[0]))
	if res != nil {
		if _, werr := fmt.Fprint(r.stdout, res.Text()); werr != nil && err == nil {
			err = werr
		}
	}
	return err
}
