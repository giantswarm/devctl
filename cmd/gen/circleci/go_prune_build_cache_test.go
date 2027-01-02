package circleci

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/gen/input/circleci"
)

// The flag reaches the generator, and a repository without a go-build job is
// refused before anything is written.
func Test_Run_GoPruneBuildCache(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, runCommand(t, "--repo-name=example", "--language=go", "--go-prune-build-cache"))
		workflows, err := os.ReadFile(".circleci/workflows.yml")
		require.NoError(t, err)
		require.Contains(t, string(workflows), "prune_build_cache: true\n")
	})
	t.Run("another language", func(t *testing.T) {
		t.Chdir(t.TempDir())
		err := runCommand(t, "--repo-name=example", "--language=generic", "--flavour=app", "--go-prune-build-cache")
		require.True(t, circleci.IsInvalidConfig(err), "err = %v", err)
		require.ErrorContains(t, err, "GoPruneBuildCache requires Language go")
		written, err := os.ReadDir(".")
		require.NoError(t, err)
		require.Empty(t, written)
	})
}
