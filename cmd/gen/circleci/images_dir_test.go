package circleci

import (
	"io"
	"os"
	"testing"

	"github.com/giantswarm/micrologger"
	"github.com/stretchr/testify/require"
)

func runCommand(t *testing.T, args ...string) error {
	t.Helper()

	logger, err := micrologger.New(micrologger.Config{IOWriter: io.Discard})
	require.NoError(t, err)
	cmd, err := New(Config{Logger: logger, Stdout: io.Discard, Stderr: io.Discard})
	require.NoError(t, err)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	return cmd.ExecuteContext(t.Context())
}

func Test_Run_ImagesDir(t *testing.T) {
	t.Chdir(t.TempDir())

	require.NoError(t, runCommand(t, "--repo-name=harness-images", "--language=generic", "--flavour=multi-image", "--images-dir=harnesses"))

	setup, err := os.ReadFile(".circleci/config.yml")
	require.NoError(t, err)
	require.Contains(t, string(setup), "IMAGES_DIR: harnesses\n")
	workflows, err := os.ReadFile(".circleci/workflows.yml")
	require.NoError(t, err)
	require.Contains(t, string(workflows), "dockerfile: ./harnesses/__IMAGE__/Dockerfile")
}

func Test_Flag_ImagesDir(t *testing.T) {
	for _, tc := range []struct {
		name    string
		flavour string
		dir     string
		valid   bool
	}{
		{name: "default", flavour: "multi-image", valid: true},
		{name: "named", flavour: "multi-image", dir: "harnesses", valid: true},
		{name: "nested", flavour: "multi-image", dir: "harnesses/omp"},
		{name: "parent", flavour: "multi-image", dir: ".."},
		{name: "another flavour", flavour: "app", dir: "harnesses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			err := runCommand(t, "--repo-name=harness-images", "--language=generic", "--flavour="+tc.flavour, "--images-dir="+tc.dir)
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.True(t, IsInvalidFlag(err), "err = %v", err)
			require.ErrorContains(t, err, "--images-dir")
			require.NoFileExists(t, ".circleci/workflows.yml")
		})
	}
}
