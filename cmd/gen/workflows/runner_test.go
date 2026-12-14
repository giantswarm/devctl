package workflows

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/gen"
)

// Test_Run_RepoName runs the command in a checkout named like a worktree
// (valkey-app-79) and asserts what cliff.toml's [remote.github].repo names,
// the auto-release workflow's own way of reading the repository's name.
func Test_Run_RepoName(t *testing.T) {
	testCases := []struct {
		name            string
		releaseWorkflow string
		remote          string
		repoNameFlag    string
		wantRepo        string
		wantErr         string
	}{
		{
			name:            "origin remote names the repository",
			releaseWorkflow: releaseWorkflowAutoRelease,
			remote:          "https://github.com/giantswarm/valkey-app.git",
			wantRepo:        `repo = "valkey-app"`,
		},
		{
			name:            "flag wins over the origin remote",
			releaseWorkflow: releaseWorkflowAutoRelease,
			remote:          "https://github.com/giantswarm/valkey-app.git",
			repoNameFlag:    "valkey-exporter",
			wantRepo:        `repo = "valkey-exporter"`,
		},
		{
			name:            "flag without an origin remote",
			releaseWorkflow: releaseWorkflowAutoRelease,
			repoNameFlag:    "valkey-app",
			wantRepo:        `repo = "valkey-app"`,
		},
		{
			name:            "origin remote outside giantswarm",
			releaseWorkflow: releaseWorkflowAutoRelease,
			remote:          "git@github.com:fixture-person/valkey-app.git",
			wantErr:         "pass --repo-name <name>",
		},
		{
			name:            "no origin remote",
			releaseWorkflow: releaseWorkflowAutoRelease,
			wantErr:         "pass --repo-name <name>",
		},
		{
			name: "legacy release workflow needs no name",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "valkey-app-79")
			git(t, "init", "--quiet", dir)
			if tc.remote != "" {
				git(t, "-C", dir, "remote", "add", "origin", tc.remote)
			}
			t.Chdir(dir)
			// A repository generated while devctl shipped the Changelog
			// check carries it: every gen run deletes it.
			require.NoError(t, os.MkdirAll(".github/workflows", 0o750))
			require.NoError(t, os.WriteFile(".github/workflows/zz_generated.changelog.yaml", nil, 0o600))

			releaseWorkflow := tc.releaseWorkflow
			if releaseWorkflow == "" {
				releaseWorkflow = releaseWorkflowLegacy
			}
			r := &runner{flag: &flag{
				Flavours:             gen.FlavourSlice{gen.FlavourGeneric},
				Language:             "go",
				RunSecurityScorecard: true,
				ReleaseWorkflow:      releaseWorkflow,
				RepoName:             tc.repoNameFlag,
			}}
			err := r.Run(&cobra.Command{}, nil)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NoFileExists(t, "cliff.toml")
				return
			}
			require.NoError(t, err)
			require.NoFileExists(t, ".github/workflows/zz_generated.changelog.yaml")

			if tc.wantRepo == "" {
				require.NoFileExists(t, "cliff.toml")
				return
			}
			got, err := os.ReadFile("cliff.toml")
			require.NoError(t, err)
			require.Contains(t, string(got), tc.wantRepo)
		})
	}
}

// Test_Run_ForkLine pins what a fork line gets: nothing on the legacy release
// workflow, and the release flow alone on auto-release, cut from the branch
// the line is consumed from.
func Test_Run_ForkLine(t *testing.T) {
	for _, tc := range []struct {
		releaseWorkflow string
		want            []string
	}{
		{releaseWorkflow: releaseWorkflowLegacy},
		{
			releaseWorkflow: releaseWorkflowAutoRelease,
			want: []string{
				".github/workflows/zz_generated.auto_release.yaml",
				".github/workflows/zz_generated.semantic_pull_request.yaml",
				"cliff.toml",
			},
		},
	} {
		t.Run(tc.releaseWorkflow, func(t *testing.T) {
			t.Chdir(t.TempDir())

			r := &runner{flag: &flag{
				Flavours:        gen.FlavourSlice{gen.FlavourFork},
				Language:        "go",
				ReleaseBranch:   "giantswarm",
				ReleaseWorkflow: tc.releaseWorkflow,
				RepoName:        "upstream-fork",
			}}
			require.NoError(t, r.Run(&cobra.Command{}, nil))

			var got []string
			err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					got = append(got, path)
				}
				return err
			})
			require.NoError(t, err)
			require.Equal(t, tc.want, got)

			if tc.want != nil {
				workflow, err := os.ReadFile(".github/workflows/zz_generated.auto_release.yaml")
				require.NoError(t, err)
				require.Contains(t, string(workflow), "      - giantswarm\n")
			}
		})
	}
}

// Test_Run_AutoReleaseDeclaredLegacy pins what a repository that carries the
// Auto Release files gets: a legacy run deletes them and names the
// declaration as the place to enable Auto Release, its validate-changelog
// workflow refuses them on a pull request, and an auto-release run keeps
// them without a warning.
func Test_Run_AutoReleaseDeclaredLegacy(t *testing.T) {
	for _, tc := range []struct {
		releaseWorkflow string
		wantWarning     bool
	}{
		{releaseWorkflow: releaseWorkflowLegacy, wantWarning: true},
		{releaseWorkflow: releaseWorkflowAutoRelease},
	} {
		t.Run(tc.releaseWorkflow, func(t *testing.T) {
			t.Chdir(t.TempDir())
			require.NoError(t, os.MkdirAll(".github/workflows", 0o750))
			require.NoError(t, os.WriteFile(".github/workflows/zz_generated.auto_release.yaml", []byte("name: Auto Release\n"), 0o600))
			require.NoError(t, os.WriteFile("cliff.toml", []byte("[changelog]\n"), 0o600))

			var stderr bytes.Buffer
			r := &runner{
				flag: &flag{
					Flavours:        gen.FlavourSlice{gen.FlavourGeneric},
					ReleaseBranch:   "main",
					ReleaseWorkflow: tc.releaseWorkflow,
					RepoName:        "app-catalog-cleanup-tool",
				},
				stderr: &stderr,
			}
			require.NoError(t, r.Run(&cobra.Command{}, nil))

			if !tc.wantWarning {
				require.Empty(t, stderr.String())
				require.FileExists(t, ".github/workflows/zz_generated.auto_release.yaml")
				require.FileExists(t, "cliff.toml")
				return
			}

			require.Contains(t, stderr.String(), "deleting .github/workflows/zz_generated.auto_release.yaml and cliff.toml")
			require.Contains(t, stderr.String(), "gen.ci.releaseWorkflow: auto-release")
			require.NoFileExists(t, ".github/workflows/zz_generated.auto_release.yaml")
			require.NoFileExists(t, "cliff.toml")

			workflow, err := os.ReadFile(".github/workflows/zz_generated.validate_changelog.yaml")
			require.NoError(t, err)
			require.Contains(t, string(workflow), "      - '.github/workflows/zz_generated.auto_release.yaml'\n      - 'cliff.toml'\n")
			require.Contains(t, string(workflow), "set gen.ci.releaseWorkflow: auto-release there")
		})
	}
}

func git(t *testing.T, args ...string) {
	t.Helper()

	out, err := exec.Command("git", args...).CombinedOutput() //nolint:gosec // the arguments are the test's own
	require.NoError(t, err, string(out))
}

// Test_Run_FleetMctl checks fleet gets the mctl workflows, the organization kustomizations check and the
// legacy deletions, other flavours none of them.
func Test_Run_FleetMctl(t *testing.T) {
	mctlWorkflows := []string{"close-cascade", "config", "create-mc", "init", "merge-cascade", "merge-gate", "patch-init", "validate-config", "validate-manifest"}
	legacy := []string{"op.env"}
	for _, name := range mctlWorkflows {
		legacy = append(legacy, name+".yaml")
	}

	for _, flavour := range []gen.Flavour{gen.FlavourManagementClustersFleet, gen.FlavourGeneric} {
		t.Run(flavour.String(), func(t *testing.T) {
			t.Chdir(t.TempDir())
			require.NoError(t, os.MkdirAll(".github/workflows", 0o750))
			// A stale generated check proves the generic run deletes it.
			for _, name := range append(legacy, "lint.yaml", "zz_generated.validate_organization_kustomizations.yaml") {
				require.NoError(t, os.WriteFile(filepath.Join(".github/workflows", name), []byte("name: x\n"), 0o600))
			}

			r := &runner{flag: &flag{
				Flavours:        gen.FlavourSlice{flavour},
				Language:        "generic",
				ReleaseWorkflow: releaseWorkflowLegacy,
			}}
			require.NoError(t, r.Run(&cobra.Command{}, nil))

			require.FileExists(t, ".github/workflows/lint.yaml")
			for _, name := range legacy {
				if flavour == gen.FlavourManagementClustersFleet {
					require.NoFileExists(t, filepath.Join(".github/workflows", name))
				} else {
					require.FileExists(t, filepath.Join(".github/workflows", name))
				}
			}
			generated := []string{".github/workflows/zz_generated.validate_organization_kustomizations.yaml"}
			for _, name := range mctlWorkflows {
				generated = append(generated, filepath.Join(".github/workflows", "zz_generated.mctl_"+strings.ReplaceAll(name, "-", "_")+".yaml"))
			}
			for _, path := range generated {
				if flavour == gen.FlavourManagementClustersFleet {
					require.FileExists(t, path)
				} else {
					require.NoFileExists(t, path)
				}
			}
		})
	}
}

// Test_Run_MultiImage runs the command for a multi-image repository: on
// auto-release it writes the per-image Auto Release and removes what either
// single-line flow left (cliff.toml, the legacy trio), without a repository
// name; the legacy flow is refused.
func Test_Run_MultiImage(t *testing.T) {
	t.Run("auto-release", func(t *testing.T) {
		dir := t.TempDir()
		git(t, "init", "--quiet", dir)
		t.Chdir(dir)
		require.NoError(t, os.MkdirAll(".github/workflows", 0o750))
		for _, leftover := range []string{"cliff.toml", ".github/workflows/zz_generated.create_release.yaml", ".github/workflows/zz_generated.validate_changelog.yaml"} {
			require.NoError(t, os.WriteFile(leftover, nil, 0o600))
		}

		r := &runner{flag: &flag{
			Flavours:        gen.FlavourSlice{gen.FlavourMultiImage},
			Language:        "generic",
			ReleaseWorkflow: releaseWorkflowAutoRelease,
		}}
		require.NoError(t, r.Run(&cobra.Command{}, nil))

		got, err := os.ReadFile(".github/workflows/zz_generated.auto_release.yaml")
		require.NoError(t, err)
		require.Contains(t, string(got), "Push-based release tagger of a multi-image repository")
		for _, leftover := range []string{"cliff.toml", ".github/workflows/zz_generated.create_release.yaml", ".github/workflows/zz_generated.validate_changelog.yaml"} {
			require.NoFileExists(t, leftover)
		}
	})

	t.Run("legacy is refused", func(t *testing.T) {
		f := &flag{
			Flavours:        gen.FlavourSlice{gen.FlavourMultiImage},
			ReleaseWorkflow: releaseWorkflowLegacy,
		}
		require.ErrorContains(t, f.Validate(), "requires --release-workflow=auto-release")
	})

	t.Run("patch candidates are refused", func(t *testing.T) {
		f := &flag{
			Flavours:        gen.FlavourSlice{gen.FlavourMultiImage},
			ReleaseWorkflow: releaseWorkflowAutoRelease,
			PatchCandidates: true,
		}
		require.ErrorContains(t, f.Validate(), "no candidates")
	})
}

// Test_Run_PullRequestTemplate pins that a repository whose GitHub Releases
// are the changelog stops being asked for a CHANGELOG.md edit by its pull
// request template, the rest of the template kept, and that a repository still
// on the hand-kept file is left alone.
func Test_Run_PullRequestTemplate(t *testing.T) {
	const asks = "### Why?\n\nBecause.\n\n### Checklist\n\n- [ ] CHANGELOG.md has been updated (if it exists)\n- [ ] Tests\n"
	const path = ".github/pull_request_template.md"

	setup := func(t *testing.T, template string) {
		t.Helper()
		dir := t.TempDir()
		git(t, "init", "--quiet", dir)
		t.Chdir(dir)
		require.NoError(t, os.MkdirAll(".github/workflows", 0o750))
		if template != "" {
			require.NoError(t, os.WriteFile(path, []byte(template), 0o600))
		}
	}
	run := func(t *testing.T, workflow string) {
		t.Helper()
		r := &runner{flag: &flag{
			Flavours:        gen.FlavourSlice{gen.FlavourCLI},
			Language:        "generic",
			ReleaseWorkflow: workflow,
			RepoName:        "x",
		}, stderr: io.Discard}
		require.NoError(t, r.Run(&cobra.Command{}, nil))
	}

	t.Run("auto-release drops the item and keeps the rest", func(t *testing.T) {
		setup(t, asks)
		run(t, releaseWorkflowAutoRelease)

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "### Why?\n\nBecause.\n\n### Checklist\n\n- [ ] Tests\n", string(got))
	})

	t.Run("auto-release drops the line an earlier devctl wrote", func(t *testing.T) {
		setup(t, "### Checklist\n\nThe pull request title is the release note: the release writes CHANGELOG.md, so do not edit it.\n- [ ] Tests\n")
		run(t, releaseWorkflowAutoRelease)

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "### Checklist\n\n- [ ] Tests\n", string(got))
	})

	t.Run("auto-release drops a checklist the item was alone in", func(t *testing.T) {
		setup(t, "### Why?\n\nBecause.\n\n### Checklist\n\n- [ ] Update changelog in CHANGELOG.md.\n\n### Notes\n\n")
		run(t, releaseWorkflowAutoRelease)

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "### Why?\n\nBecause.\n\n### Notes\n", string(got))
	})

	t.Run("a second run changes nothing", func(t *testing.T) {
		setup(t, asks)
		run(t, releaseWorkflowAutoRelease)
		first, err := os.ReadFile(path)
		require.NoError(t, err)
		run(t, releaseWorkflowAutoRelease)
		second, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, string(first), string(second))
	})

	t.Run("a repository without a template gets none", func(t *testing.T) {
		setup(t, "")
		run(t, releaseWorkflowAutoRelease)
		require.NoFileExists(t, path)
	})

	t.Run("legacy keeps the item", func(t *testing.T) {
		setup(t, asks)
		run(t, releaseWorkflowLegacy)

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, asks, string(got))
	})
}

// Test_Run_ChangelogPointer pins that a repository on auto-release has its
// CHANGELOG.md frozen as a pointer at its GitHub Releases, which are the
// changelog there, and that a repository without the file or still on the
// hand-kept file is left alone.
func Test_Run_ChangelogPointer(t *testing.T) {
	const path = "CHANGELOG.md"
	const kept = "# Changelog\n\n## [Unreleased]\n\n## [1.0.0] - 2026-01-01\n\n### Added\n\n- First release.\n"

	setup := func(t *testing.T, changelog string) {
		t.Helper()
		dir := t.TempDir()
		git(t, "init", "--quiet", dir)
		t.Chdir(dir)
		require.NoError(t, os.MkdirAll(".github/workflows", 0o750))
		if changelog != "" {
			require.NoError(t, os.WriteFile(path, []byte(changelog), 0o600))
		}
	}
	run := func(t *testing.T, workflow string) {
		t.Helper()
		r := &runner{flag: &flag{
			Flavours:        gen.FlavourSlice{gen.FlavourCLI},
			Language:        "generic",
			ReleaseWorkflow: workflow,
			RepoName:        "x",
		}, stderr: io.Discard}
		require.NoError(t, r.Run(&cobra.Command{}, nil))
	}

	t.Run("auto-release freezes the file as a pointer", func(t *testing.T) {
		setup(t, kept)
		run(t, releaseWorkflowAutoRelease)

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Contains(t, string(got), "<https://github.com/giantswarm/x/releases>\n")
		// markdownlint MD034 refuses a bare URL in every repository that runs it.
		require.NotRegexp(t, `(?m)^https?://`, string(got))
		require.NotContains(t, string(got), "## [")
	})

	t.Run("a repository without the file gets none", func(t *testing.T) {
		setup(t, "")
		run(t, releaseWorkflowAutoRelease)
		require.NoFileExists(t, path)
	})

	t.Run("legacy keeps the file", func(t *testing.T) {
		setup(t, kept)
		run(t, releaseWorkflowLegacy)

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, kept, string(got))
	})
}

// Test_Run_NoReleaseWorkflow pins what a repository that is never released
// gets on --release-workflow=none: no release flow, and the files of both
// flows an earlier run generated are deleted, while the flavour's other
// workflows are still generated.
func Test_Run_NoReleaseWorkflow(t *testing.T) {
	for _, flavour := range []gen.Flavour{gen.FlavourManagementClustersFleet, gen.FlavourGeneric} {
		t.Run(flavour.String(), func(t *testing.T) {
			t.Chdir(t.TempDir())
			require.NoError(t, os.MkdirAll(".github/workflows", 0o750))

			released := []string{
				".github/workflows/auto-release.yaml",
				".github/workflows/zz_generated.auto_release.yaml",
				".github/workflows/zz_generated.changelog.yaml",
				".github/workflows/zz_generated.create_release.yaml",
				".github/workflows/zz_generated.create_release_pr.yaml",
				".github/workflows/zz_generated.validate_changelog.yaml",
				"cliff.toml",
			}
			for _, path := range released {
				require.NoError(t, os.WriteFile(path, []byte("name: x\n"), 0o600))
			}

			r := &runner{flag: &flag{
				Flavours:        gen.FlavourSlice{flavour},
				Language:        "generic",
				ReleaseWorkflow: releaseWorkflowNone,
			}}
			require.NoError(t, r.Run(&cobra.Command{}, nil))

			for _, path := range released {
				require.NoFileExists(t, path)
			}
			require.FileExists(t, ".github/workflows/zz_generated.semantic_pull_request.yaml")
			if flavour == gen.FlavourManagementClustersFleet {
				require.FileExists(t, ".github/workflows/zz_generated.validate_organization_kustomizations.yaml")
			}

			// A second run changes nothing and does not fail on the files
			// that are gone already.
			require.NoError(t, r.Run(&cobra.Command{}, nil))
			for _, path := range released {
				require.NoFileExists(t, path)
			}
		})
	}
}

func Test_Flag_ReleaseWorkflowNone(t *testing.T) {
	valid := &flag{Flavours: gen.FlavourSlice{gen.FlavourManagementClustersFleet}, Language: "generic", ReleaseWorkflow: releaseWorkflowNone}
	require.NoError(t, valid.Validate())

	candidates := &flag{Flavours: gen.FlavourSlice{gen.FlavourGeneric}, Language: "generic", ReleaseWorkflow: releaseWorkflowNone, PatchCandidates: true}
	require.Error(t, candidates.Validate())

	multiImage := &flag{Flavours: gen.FlavourSlice{gen.FlavourMultiImage}, Language: "generic", ReleaseWorkflow: releaseWorkflowNone}
	require.Error(t, multiImage.Validate())

	fork := &flag{Flavours: gen.FlavourSlice{gen.FlavourFork}, Language: "go", ReleaseWorkflow: releaseWorkflowNone}
	require.Error(t, fork.Validate())

	unknown := &flag{Flavours: gen.FlavourSlice{gen.FlavourGeneric}, Language: "generic", ReleaseWorkflow: "nope"}
	require.ErrorContains(t, unknown.Validate(), releaseWorkflowNone)
}

func Test_Run_MultiImageImagesDir(t *testing.T) {
	dir := t.TempDir()
	git(t, "init", "--quiet", dir)
	t.Chdir(dir)

	r := &runner{flag: &flag{
		Flavours:        gen.FlavourSlice{gen.FlavourMultiImage},
		Language:        "generic",
		ReleaseWorkflow: releaseWorkflowAutoRelease,
		ImagesDir:       "harnesses",
	}}
	require.NoError(t, r.Run(&cobra.Command{}, nil))

	got, err := os.ReadFile(".github/workflows/zz_generated.auto_release.yaml")
	require.NoError(t, err)
	require.Contains(t, string(got), "IMAGES_DIR: harnesses\n")
}

func Test_Flag_ImagesDir(t *testing.T) {
	multiImage := func(dir string) *flag {
		return &flag{Flavours: gen.FlavourSlice{gen.FlavourMultiImage}, Language: "generic", ReleaseWorkflow: releaseWorkflowAutoRelease, ImagesDir: dir}
	}
	require.NoError(t, multiImage("").Validate())
	require.NoError(t, multiImage("harnesses").Validate())

	for _, dir := range []string{"..", "harnesses/omp", "../harnesses", "Harnesses"} {
		err := multiImage(dir).Validate()
		require.True(t, IsInvalidFlag(err), "%q: err = %v", dir, err)
	}

	other := &flag{Flavours: gen.FlavourSlice{gen.FlavourGeneric}, Language: "generic", ReleaseWorkflow: releaseWorkflowAutoRelease, ImagesDir: "harnesses"}
	require.ErrorContains(t, other.Validate(), "--images-dir only applies with --flavour multi-image")
}
