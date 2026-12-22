package renovate

import (
	"os"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/gen"
	pkgrenovate "github.com/giantswarm/devctl/v8/pkg/renovate"
)

// An app forked from its upstream is a GitHub fork without being a fork
// line. One run with the fork flavour admits it, and the align-files runs
// after it, which pass no flavour, keep the file that does.
func Test_Run_AlignKeepsAdmittedFork(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir(".github", 0o750))
	require.NoError(t, os.WriteFile(".github/dependabot.yml", []byte("version: 2\n"), 0o600))
	require.NoError(t, os.WriteFile("renovate.json5", []byte("{}\n"), 0o600))

	run := func(flavours gen.FlavourSlice) {
		t.Helper()
		r := &runner{flag: &flag{Language: "python", RepoName: "some-app", CircleCIGenerated: true, Reviewers: []string{"team:team-rocket"}, Flavours: flavours}}
		require.NoError(t, r.Run(&cobra.Command{}, nil))
	}

	run(gen.FlavourSlice{gen.FlavourFork})
	admitted, err := os.ReadFile("renovate.json")
	require.NoError(t, err)
	require.Contains(t, string(admitted), `"forkProcessing": "enabled",`)

	run(nil)
	kept, err := os.ReadFile("renovate.json")
	require.NoError(t, err)
	require.Equal(t, string(admitted), string(kept))
	require.NoFileExists(t, "renovate.json5")
	// Its dependabot.yml is not an upstream's to keep, unlike a fork line's.
	require.NoFileExists(t, ".github/dependabot.yml")
}

// Without a flavour, renovate.json alone decides which file is written.
func Test_Run_NoFlavour(t *testing.T) {
	testCases := []struct {
		name     string
		existing map[string]string
		wantFork bool
		wantErr  string
	}{
		{name: "admitted fork", existing: map[string]string{"renovate.json": `{"forkProcessing": "enabled"}`}, wantFork: true},
		{name: "admitted by the legacy key", existing: map[string]string{"renovate.json": `{"includeForks": true}`}, wantFork: true},
		{name: "renovate.json outranks renovate.jsonc", existing: map[string]string{"renovate.json": `{"forkProcessing": "enabled"}`, "renovate.jsonc": "{}"}, wantFork: true},
		{name: "renovate.json that admits no fork", existing: map[string]string{"renovate.json": `{"forkProcessing": "disabled"}`}},
		{name: "the key in renovate.json5 admits no fork", existing: map[string]string{"renovate.json5": `{forkProcessing: 'enabled'}`}},
		{name: "no configuration"},
		{name: "renovate.jsonc still blocks renovate.json5", existing: map[string]string{"renovate.jsonc": "{}"}, wantErr: "renovate.jsonc takes precedence"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for name, content := range tc.existing {
				require.NoError(t, os.WriteFile(name, []byte(content), 0o600))
			}
			r := &runner{flag: &flag{Language: "go", RepoName: "some-app"}}
			err := r.Run(&cobra.Command{}, nil)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)

			want, gone := "renovate.json5", "renovate.json"
			if tc.wantFork {
				want, gone = gone, want
			}
			got, err := os.ReadFile(want) // #nosec G304 -- one of two fixed names
			require.NoError(t, err)
			require.NoFileExists(t, gone)
			require.Equal(t, tc.wantFork, pkgrenovate.EnablesFork(got))
		})
	}
}
