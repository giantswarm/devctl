package circleci

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/gen/input/circleci"
)

// The flag reaches the generator: both generated files change, and a pipeline
// without a job to skip is refused before anything is written.
func Test_Run_SkipTestedTrees(t *testing.T) {
	t.Run("go repository", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, runCommand(t, "--repo-name=example", "--language=go", "--skip-tested-trees"))
		for path, want := range map[string]string{".circleci/config.yml": "git rev-parse 'HEAD^{tree}'", ".circleci/workflows.yml": "- record-tested-tree:"} {
			data, err := os.ReadFile(path) // #nosec G304 -- fixed generated paths
			require.NoError(t, err)
			require.Contains(t, string(data), want)
		}
	})
	t.Run("chart-only repository", func(t *testing.T) {
		t.Chdir(t.TempDir())
		err := runCommand(t, "--repo-name=example", "--language=generic", "--flavour=app", "--skip-tested-trees")
		require.True(t, circleci.IsInvalidConfig(err), "err = %v", err)
		require.ErrorContains(t, err, "go-build")
		written, err := os.ReadDir(".")
		require.NoError(t, err)
		require.Empty(t, written)
	})
}
