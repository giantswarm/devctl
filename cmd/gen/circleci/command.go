package circleci

import (
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/giantswarm/micrologger"
	"github.com/spf13/cobra"
)

const (
	name             = "circleci"
	shortDescription = `Generates a .circleci/config.yml for giantswarm projects.`
	longDescription  = `Generates a .circleci/config.yml emitting the aligned giantswarm standard.

The pipeline is fully derived from existing signals -- there is no CI parameter
block. Jobs are selected by:

  - language go        -> architect/go-build
  - Dockerfile present -> architect/push-to-registries (buildx + split-china-push)
                          and architect/sync-china-registry
  - app flavour        -> architect/push-to-app-catalog (app-build-suite executor)
                          and architect/run-tests-with-ats (--skip-ats opts out
                          of the ATS chart tests). A kind Cluster configuration
                          at .ats/kind-config.yaml in the repo is passed to the
                          chart-test jobs as kind_config (feature gates, runtime
                          config, patches, extra nodes; repo-owned like
                          .ats/main.yaml), and --ats-resource-class sizes them.

When ATS jobs are emitted and neither .ats/main.yaml nor .ats/main.yml exists,
generation creates a repository-owned .ats/main.yaml with smoke, functional and
upgrade scenarios skipped. Add tests and remove their names from skip-steps to
enable them. Existing ATS configuration is preserved.

The optional repo-owned .circleci/config.custom.yml adds workflow job names
from chart_tests.requires to the branch execute-chart-tests dependencies.
Define and invoke those jobs in .circleci/custom.yml's build workflow on the
same branches. Release chart-test dependencies are unchanged.

--skip-tested-trees records the git tree of each pass of go-build or node-build
and skips the tests of a recorded tree on main, the release branches and, for
node-build, release tags. docs/gen.md describes it, with the two commands it
gives to the jobs of .circleci/custom.yml.

The giantswarm/architect orb is pinned to a version baked into devctl (not a
flag): a major orb bump changes the template's required job/param shape, so it
must ship as a new devctl release rather than being passed in at generation
time. Tag/branch filters follow the giantswarm convention (branch builds
validate the image, tags push multi-arch and publish the chart).`
	example = `  devctl gen circleci --repo-name mcp-kubernetes --language go --flavour app
  devctl gen circleci --repo-name crd-docs-generator --language go`
)

type Config struct {
	Logger micrologger.Logger
	Stderr io.Writer
	Stdout io.Writer
}

func New(config Config) (*cobra.Command, error) {
	if config.Logger == nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.Logger must not be empty", config)
	}
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	if config.Stdout == nil {
		config.Stdout = os.Stdout
	}

	f := &flag{}

	r := &runner{
		flag:   f,
		logger: config.Logger,
		stderr: config.Stderr,
		stdout: config.Stdout,
	}

	c := &cobra.Command{
		Use:     name,
		Args:    cobra.NoArgs,
		Short:   shortDescription,
		Long:    longDescription,
		Example: example,
		RunE:    r.Run,
	}

	f.Init(c)

	return c, nil
}
