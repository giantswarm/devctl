package renovate

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/giantswarm/micrologger"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/internal/gitremote"
	"github.com/giantswarm/devctl/v8/pkg/gen"
	"github.com/giantswarm/devctl/v8/pkg/gen/input"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/renovate"
	pkgrenovate "github.com/giantswarm/devctl/v8/pkg/renovate"
)

type runner struct {
	flag   *flag
	logger micrologger.Logger
	stdout io.Writer
	stderr io.Writer
}

func (r *runner) Run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return microerror.Mask(err)
	}

	err := r.flag.Validate()
	if err != nil {
		return microerror.Mask(err)
	}

	err = r.run(ctx, cmd, args)
	if err != nil {
		return microerror.Mask(err)
	}

	return nil
}

func (r *runner) run(ctx context.Context, cmd *cobra.Command, args []string) error {
	var err error

	// devctl initializes the repo-owned renovate-custom.json5 when absent and
	// preserves it otherwise. An entry that is not a regular file, or one that
	// cannot be inspected, fails before any output is written.
	customInfo, statErr := os.Stat("renovate-custom.json5")
	if statErr != nil && !os.IsNotExist(statErr) {
		return microerror.Mask(statErr)
	}
	if statErr == nil && !customInfo.Mode().IsRegular() {
		return microerror.Maskf(invalidConfigError, "renovate-custom.json5 must be a regular file")
	}

	// The repository name only goes into the renovate-custom.json5 extends
	// entry. Without --repo-name it is read from the origin remote, never
	// from the directory name: a worktree or a second clone named anything
	// else would extend a preset Renovate cannot resolve.
	repoName := r.flag.RepoName
	if repoName == "" {
		repoName, err = gitremote.RepoName(ctx, ".")
		if err != nil {
			return microerror.Maskf(invalidFlagError, "renovate-custom.json5 is extended as github>%s/<name>:renovate-custom.json5, and the repository name cannot be read from the origin remote: %s; pass --%s <name>", gitremote.Owner, err, flagRepoName)
		}
	}

	// A GitHub fork is scanned only when renovate.json admits it, so the fork
	// flavour writes that file and the other flavours renovate.json5; the
	// one not written is removed. A repository of another flavour can be a
	// GitHub fork too, an app forked from its upstream: once its
	// renovate.json admits the fork, it is regenerated in place, so an
	// align-files run, which passes no flavour, does not turn Renovate off.
	forkLine := r.flag.Flavours.Contains(gen.FlavourFork)
	fork := forkLine
	if !forkLine {
		content, err := os.ReadFile("renovate.json")
		if err != nil && !os.IsNotExist(err) {
			return microerror.Mask(err)
		}
		fork = pkgrenovate.EnablesFork(content)
		if fork && pkgrenovate.Disables(content) {
			// Regenerating it would turn Renovate on for this fork, and
			// renovate.json5 beside it would never be read. No error: it
			// would fail the whole align-files run of the repository.
			_, err := fmt.Fprintln(r.stderr, "renovate.json turns Renovate off (`enabled: false`) and stays as it is, nothing is generated; declare renovate: false in the repository's entry to keep Renovate off")
			if err != nil {
				return microerror.Mask(err)
			}
			return nil
		}
	}
	staleFile := "renovate.json"
	if fork {
		staleFile = "renovate.json5"
	}
	if forkLine {
		// A fork line that keeps Renovate off on purpose keeps its opt-out:
		// the generated config would admit the fork and turn Renovate on.
		// Inspect every config location devctl recognizes: the new root
		// config would also take precedence over an opt-out below .github
		// or in a .renovaterc file.
		for _, f := range pkgrenovate.ConfigPaths {
			content, err := os.ReadFile(f) // #nosec G304 -- fixed Renovate config names
			if err != nil && !os.IsNotExist(err) {
				return microerror.Mask(err)
			}
			if pkgrenovate.Disables(content) {
				return microerror.Maskf(invalidFlagError, "%s turns Renovate off for this fork (`enabled: false`) and stays as it is: Renovate skips a fork without a renovate.json that sets forkProcessing to \"enabled\" anyway; remove the opt-out first to have the fork scanned", f)
			}
		}
	} else if !fork {
		// Renovate prefers JSONC to JSON5. Do not report a successful
		// generation whose configuration Renovate would never read.
		_, err := os.Stat("renovate.jsonc")
		if err == nil {
			return microerror.Maskf(invalidFlagError, "renovate.jsonc takes precedence over generated renovate.json5; move its repo-owned rules to renovate-custom.json5 and remove renovate.jsonc before generating")
		}
		if !os.IsNotExist(err) {
			return microerror.Mask(err)
		}
	}

	var renovateInput *renovate.Renovate
	{
		c := renovate.Config{
			Interval:          r.flag.Interval,
			Language:          r.flag.Language,
			Reviewers:         r.flag.Reviewers,
			CircleCIGenerated: r.flag.CircleCIGenerated,
			RepoName:          repoName,
			HasCustomConfig:   true,
			Deprecated:        r.flag.Deprecated,
			Extends:           r.flag.Extends,
			Fork:              fork,
		}

		renovateInput, err = renovate.New(c)
		if err != nil {
			return microerror.Mask(err)
		}
	}

	var inputs []input.Input
	{
		// Initialize the preset before writing its reference. Unlike the root
		// config, this path is not regenerable: gen.Execute preserves any
		// existing repo-owned file, including one edited after initialization.
		inputs = append(inputs, input.Input{
			Path:         "renovate-custom.json5",
			TemplateBody: "// Repo-owned Renovate overrides. Edit this file; devctl preserves it.\n{}\n",
		})
		inputs = append(inputs, renovateInput.CreateRenovate())
	}

	err = gen.Execute(ctx, inputs...)
	if err != nil {
		return microerror.Mask(err)
	}

	// Renovate replaces Dependabot's version updates, except on a fork line:
	// its .github/dependabot.yml is upstream's, part of the tree it carries.
	stale := []string{staleFile}
	if !forkLine {
		stale = append(stale, ".github/dependabot.yml")
	}
	for _, f := range stale {
		err = os.Remove(f)
		if err != nil && !os.IsNotExist(err) {
			return microerror.Mask(err)
		}
	}

	return nil
}
