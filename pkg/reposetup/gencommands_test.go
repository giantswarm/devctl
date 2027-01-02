package reposetup

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// A fork line carries its upstream's files plus the carried patches: no
// generator runs for it and generated CI has no job for it, whatever its
// language. On auto-release its release flow alone is generated, cut from
// the branch it declares as default.
func TestGenCommandsNothingForAForkLine(t *testing.T) {
	fork := Fields{Name: "upstream-fork", Gen: &GenFields{Flavours: []string{"fork"}, Language: "go"}}
	require.Empty(t, genCommands(fork, genContext{}))
	require.False(t, hasCIJob(fork))

	released := Fields{Name: "upstream-fork", DefaultBranch: "giantswarm",
		Gen: &GenFields{Flavours: []string{"fork"}, Language: "go", CI: &CIFields{ReleaseWorkflow: releaseWorkflowAutoRelease}}}
	require.Equal(t, [][]string{{"devctl", "gen", "workflows", "--flavour", "fork", "--language", "go", "--repo-name", "upstream-fork",
		"--release-workflow", "auto-release", "--release-branch", "giantswarm"}}, genCommands(released, genContext{}))
	require.False(t, hasCIJob(released))

	released.Gen.CI.MaintenanceBranches = true
	require.Equal(t, [][]string{{"devctl", "gen", "workflows", "--flavour", "fork", "--language", "go", "--repo-name", "upstream-fork",
		"--release-workflow", "auto-release", "--release-branch", "giantswarm", "--maintenance-branches"}}, genCommands(released, genContext{}))
	// A pinned devctl that predates the flag renders without it.
	predates := genContext{Knows: func(_, flag string) bool { return flag != "--maintenance-branches" }}
	require.NotContains(t, genCommands(released, predates)[0], "--maintenance-branches")

	released.Gen.CI.MaintenanceBranches = false
	released.Gen.CI.PatchCandidates = true
	require.Equal(t, [][]string{{"devctl", "gen", "workflows", "--flavour", "fork", "--language", "go", "--repo-name", "upstream-fork",
		"--release-workflow", "auto-release", "--release-branch", "giantswarm", "--patch-candidates"}}, genCommands(released, genContext{}))
	predates = genContext{Knows: func(_, flag string) bool { return flag != "--patch-candidates" }}
	require.NotContains(t, genCommands(released, predates)[0], "--patch-candidates")

	// none on a fork line renders nothing either: only the auto-release flow
	// is ever rendered for a fork line.
	released.Gen.CI.PatchCandidates = false
	released.Gen.CI.ReleaseWorkflow = "none"
	require.Empty(t, genCommands(released, genContext{}))

	service := Fields{Name: "service", Gen: &GenFields{Flavours: []string{"app"}, Language: "go"}}
	require.NotEmpty(t, genCommands(service, genContext{}))
	require.True(t, hasCIJob(service))
}

// The chart unit tests are generated for every app repository unless the
// entry switches it off, and the flag is only passed to a devctl that knows
// it: align-files probes --help before passing a flag its pinned devctl may
// predate.
func TestGenCommandsChartTests(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name  string
		field *bool
		knows bool
		want  bool // the workflows line carries --chart-tests=false
	}{
		{name: "unset", knows: true},
		{name: "on", field: &on, knows: true},
		{name: "off", field: &off, knows: true, want: true},
		{name: "off, devctl predates the flag", field: &off},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fields := Fields{Name: "example", Gen: &GenFields{Flavours: []string{"app"}, Language: "generic", ChartTests: tc.field}}
			knows := func(generator, flag string) bool { return tc.knows || flag != "--chart-tests" }
			var workflows []string
			for _, c := range genCommands(fields, genContext{Knows: knows}) {
				if c[2] == genWorkflows {
					workflows = c
				}
			}
			require.NotNil(t, workflows)
			require.Equal(t, tc.want, slices.Contains(workflows, "--chart-tests=false"), workflows)
		})
	}
}

// The README link check is generated for every app repository unless the
// entry switches it off, and the flag is only passed to a devctl that knows
// it: align-files probes --help before passing a flag its pinned devctl may
// predate.
func TestGenCommandsCheckReadmeLinks(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name  string
		field *bool
		knows bool
		want  bool // the workflows line carries --check-readme-links=false
	}{
		{name: "unset", knows: true},
		{name: "on", field: &on, knows: true},
		{name: "off", field: &off, knows: true, want: true},
		{name: "off, devctl predates the flag", field: &off},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fields := Fields{Name: "example", Gen: &GenFields{Flavours: []string{"app"}, Language: "generic", CheckReadmeLinks: tc.field}}
			knows := func(generator, flag string) bool { return tc.knows || flag != "--check-readme-links" }
			var workflows []string
			for _, c := range genCommands(fields, genContext{Knows: knows}) {
				if c[2] == genWorkflows {
					workflows = c
				}
			}
			require.NotNil(t, workflows)
			require.Equal(t, tc.want, slices.Contains(workflows, "--check-readme-links=false"), workflows)
		})
	}
}

// Every declaration that generates at all gets the Renovate line, last;
// --circleci-generated follows gen.ci.generate. A fork line, an entry
// without gen and one that declares renovate: false get none.
func TestGenCommandsRenovate(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name   string
		fields Fields
		want   []string // nil: no Renovate line
	}{
		{
			name:   "generated CI",
			fields: Fields{Name: "service", Gen: &GenFields{Flavours: []string{"app"}, Language: "go", CI: &CIFields{Generate: &on}}},
			want:   []string{"devctl", "gen", "renovate", "--language", "go", "--circleci-generated", "--repo-name", "service"},
		},
		{
			name:   "no generated CI",
			fields: Fields{Name: "configs", Gen: &GenFields{Flavours: []string{"generic"}, Language: "generic", CI: &CIFields{Generate: &off}}},
			want:   []string{"devctl", "gen", "renovate", "--language", "generic", "--repo-name", "configs"},
		},
		{
			name:   "no gen.ci",
			fields: Fields{Name: "tool", Gen: &GenFields{Flavours: []string{"generic"}, Language: "python"}},
			want:   []string{"devctl", "gen", "renovate", "--language", "python", "--repo-name", "tool"},
		},
		{
			name: "no generated CI, deprecated, with chore reviewers",
			fields: Fields{Name: "configs", Lifecycle: lifecycleDeprecated, ChoreReviewers: []string{"team:team-honeybadger"},
				Gen: &GenFields{Flavours: []string{"customer"}, Language: "generic", CI: &CIFields{Generate: &off}}},
			want: []string{"devctl", "gen", "renovate", "--language", "generic", "--repo-name", "configs", "--deprecated", "-r", "team:team-honeybadger"},
		},
		{
			name: "extra presets",
			fields: Fields{Name: "service", Gen: &GenFields{Flavours: []string{"app"}, Language: "go", CI: &CIFields{Generate: &on},
				Renovate: &RenovateFields{Extends: []string{"flux.json5", "disable-vendir.json5"}}}},
			want: []string{"devctl", "gen", "renovate", "--language", "go", "--circleci-generated", "--repo-name", "service", "--extends", "flux.json5", "--extends", "disable-vendir.json5"},
		},
		{
			name:   "renovate: true is the default",
			fields: Fields{Name: "tool", Renovate: &on, Gen: &GenFields{Flavours: []string{"generic"}, Language: "python"}},
			want:   []string{"devctl", "gen", "renovate", "--language", "python", "--repo-name", "tool"},
		},
		{
			name:   "renovate: false",
			fields: Fields{Name: "sandbox", Renovate: &off, Gen: &GenFields{Flavours: []string{"app"}, Language: "go", CI: &CIFields{Generate: &on}}},
		},
		{
			name:   "fork line",
			fields: Fields{Name: "upstream-fork", Gen: &GenFields{Flavours: []string{"fork"}, Language: "go"}},
		},
		{
			name:   "no gen",
			fields: Fields{Name: "plain"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commands := genCommands(tc.fields, genContext{})
			var got []string
			for _, c := range commands {
				if c[2] == genRenovate {
					got = c
				}
			}
			require.Equal(t, tc.want, got)
			if tc.want != nil {
				require.Equal(t, tc.want, commands[len(commands)-1], "Renovate is the last line, as align-files runs it")
			}
		})
	}
}

// Every gen.ci key of the embedded schema reaches the `devctl gen circleci`
// line the scaffold runs as the flag its description names, as align-files
// passes it: a key the schema admits and the scaffold drops leaves a created
// repository's first CircleCI configuration short of what the entry
// declares.
func TestGenCommandsPassEveryGenCIKey(t *testing.T) {
	var schema struct {
		Items struct {
			Properties struct {
				Gen struct {
					Properties struct {
						CI schemaNode `json:"ci"`
					} `json:"properties"`
				} `json:"gen"`
			} `json:"properties"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(embeddedSchema, &schema))

	// The keys that are no flag of the CircleCI generator.
	notCircleCIFlags := map[string]bool{
		"generate":              true, // turns the line on
		"releaseWorkflow":       true, // a flag of gen workflows
		"maintenanceBranches":   true, // a flag of gen workflows
		"patchCandidates":       true, // a flag of gen workflows
		"requireCircleCIChecks": true, // the protection step's
		"atsBranchOnly":         true, // deprecated, the generator ignores it
		"templateContent":       true, // the reconciler's: no pipeline to generate
	}
	flagName := regexp.MustCompile(`(?:^|[^a-z0-9-])(--[a-z0-9]+(?:-[a-z0-9]+)*)`)

	var keys int
	var walk func(path []string, n schemaNode)
	walk = func(path []string, n schemaNode) {
		for key, p := range n.Properties {
			at := append(append([]string{}, path...), key)
			if p.Type == "object" && len(p.Properties) > 0 {
				walk(at, p)
				continue
			}
			if len(at) == 1 && notCircleCIFlags[key] {
				continue
			}
			keys++
			m := flagName.FindStringSubmatch(p.Description)
			require.NotNil(t, m, "gen.ci.%s names no flag in its description", strings.Join(at, "."))

			ci := map[string]any{"generate": true}
			leaf := ci
			for _, k := range at[:len(at)-1] {
				next := map[string]any{}
				leaf[k] = next
				leaf = next
			}
			leaf[key] = sampleValue(p)
			doc, err := yaml.Marshal(map[string]any{"name": "sample", "gen": map[string]any{"flavours": []string{"app"}, "language": "go", "ci": ci}})
			require.NoError(t, err)
			var f Fields
			require.NoError(t, yaml.Unmarshal(doc, &f))

			line := circleCILine(genCommands(f, genContext{}))
			require.NotNil(t, line, "no gen circleci line for gen.ci.%s", strings.Join(at, "."))
			found := false
			for _, arg := range line {
				if arg == m[1] || strings.HasPrefix(arg, m[1]+"=") {
					found = true
				}
			}
			require.True(t, found, "gen.ci.%s does not reach the gen circleci line as %s: %v", strings.Join(at, "."), m[1], line)
		}
	}
	walk(nil, schema.Items.Properties.Gen.Properties.CI)
	require.NotZero(t, keys)
}

// schemaNode is the part of a JSON schema node the key walk reads.
type schemaNode struct {
	Type        string                `json:"type"`
	Description string                `json:"description"`
	Properties  map[string]schemaNode `json:"properties"`
}

// sampleValue is a value of the schema type that turns the key on.
func sampleValue(n schemaNode) any {
	switch n.Type {
	case "boolean":
		return true
	case "object":
		return map[string]string{"linux/arm64": "arm.large"}
	default:
		return "sample"
	}
}

func circleCILine(commands [][]string) []string {
	for _, c := range commands {
		if len(c) > 2 && c[2] == genCircleCI {
			return c
		}
	}
	return nil
}

// A repository that is never released declares gen.ci.releaseWorkflow none,
// which gen workflows receives as is.
func TestGenCommandsReleaseWorkflowNone(t *testing.T) {
	gitops := Fields{Name: "acme-management-clusters", Gen: &GenFields{Flavours: []string{"fleet"}, Language: "generic", CI: &CIFields{ReleaseWorkflow: "none"}}}

	var workflows []string
	for _, cmd := range genCommands(gitops, genContext{}) {
		if len(cmd) > 2 && cmd[1] == "gen" && cmd[2] == "workflows" {
			workflows = cmd
		}
	}
	require.NotEmpty(t, workflows)
	require.Contains(t, strings.Join(workflows, " "), "--release-workflow none")
}

// The image directory of a multi-image repository is passed to both
// generators that read it, and only to a devctl that knows the flag.
func TestGenCommandsImagesDir(t *testing.T) {
	on := true
	fields := Fields{Name: "harness-images", Gen: &GenFields{Flavours: []string{"multi-image"}, Language: "generic",
		CI: &CIFields{Generate: &on, ReleaseWorkflow: releaseWorkflowAutoRelease, ImagesDir: "harnesses"}}}

	lines := func(knows bool) map[string][]string {
		byGenerator := map[string][]string{}
		for _, c := range genCommands(fields, genContext{Knows: func(_, flag string) bool { return knows || flag != "--images-dir" }}) {
			byGenerator[c[2]] = c
		}
		return byGenerator
	}

	for _, generator := range []string{genWorkflows, genCircleCI} {
		require.Contains(t, strings.Join(lines(true)[generator], " "), "--images-dir harnesses", generator)
		require.NotContains(t, lines(false)[generator], "--images-dir", generator)
	}

	fields.Gen.CI.ImagesDir = ""
	for _, generator := range []string{genWorkflows, genCircleCI} {
		require.NotContains(t, lines(true)[generator], "--images-dir", generator)
	}
}

// gen.ci.go.pruneBuildCache is passed only when it is true, and only to a
// devctl that knows the flag. That the key reaches its flag at all is
// TestGenCommandsPassEveryGenCIKey's.
func TestGenCommandsGoPruneBuildCache(t *testing.T) {
	const flag = "--go-prune-build-cache"
	line := func(value string, knows bool) []string {
		var f Fields
		require.NoError(t, yaml.Unmarshal([]byte("{name: service, gen: {flavours: [app], language: go, ci: {generate: true, go: {pruneBuildCache: "+value+"}}}}"), &f))
		return circleCILine(genCommands(f, genContext{Knows: func(_, name string) bool { return knows || name != flag }}))
	}

	require.Contains(t, line("true", true), flag)
	require.NotContains(t, line("false", true), flag)
	require.NotContains(t, line("true", false), flag)
}
