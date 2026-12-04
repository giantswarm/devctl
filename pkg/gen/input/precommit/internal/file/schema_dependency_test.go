package file

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v4/pkg/chart/common"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/provenance"
	repo "helm.sh/helm/v4/pkg/repo/v1"

	"github.com/giantswarm/devctl/v8/pkg/gen/input/precommit/internal/params"
	"github.com/giantswarm/devctl/v8/pkg/gen/internal"
)

const testLibrarySchema = `{
    "$schema": "https://json-schema.org/draft/2020-12/schema",
    "type": "object",
    "properties": {
        "image": {
            "type": "object",
            "properties": {
                "repository": {"type": "string"}
            },
            "additionalProperties": false
        },
        "lib": {"type": "object"}
    }
}
`

// testChartRepository serves an HTTP chart repository on the loopback interface with
// chart "lib" at version 0.1.0, which ships no schema, and 0.2.0, which does. It points
// Helm's configuration and caches at the test's own directories.
func testChartRepository(t *testing.T) string {
	t.Helper()

	t.Setenv("HELM_CACHE_HOME", t.TempDir())
	t.Setenv("HELM_CONFIG_HOME", t.TempDir())
	t.Setenv("HELM_DATA_HOME", t.TempDir())

	dir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)

	index := repo.NewIndexFile()
	for version, schema := range map[string]string{"0.1.0": "", "0.2.0": testLibrarySchema} {
		lib := &chart.Chart{Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "lib", Version: version, Type: "library"}}
		if schema != "" {
			lib.Files = append(lib.Files, &common.File{Name: librarySchemaPath, Data: []byte(schema)})
		}
		pkg, err := chartutil.Save(lib, dir)
		require.NoError(t, err)
		digest, err := provenance.DigestFile(pkg)
		require.NoError(t, err)
		require.NoError(t, index.MustAdd(lib.Metadata, filepath.Base(pkg), srv.URL, digest))
	}
	require.NoError(t, index.WriteFile(filepath.Join(dir, "index.yaml"), 0o600))

	return srv.URL
}

// writeTestChart writes helm/<name>/ under dir with chartYAML and, when lock is not
// empty, Chart.lock.
func writeTestChart(t *testing.T, dir, name, chartYAML, lock string) {
	t.Helper()

	chartDir := filepath.Join(dir, "helm", name)
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "Chart.yaml"), []byte(chartYAML), 0o600))
	if lock != "" {
		require.NoError(t, os.WriteFile(filepath.Join(chartDir, "Chart.lock"), []byte(lock), 0o600))
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func Test_FindSchemaDependency(t *testing.T) {
	repository := testChartRepository(t)

	const header = "apiVersion: v2\nname: app\nversion: 0.1.0\n"
	dependency := func(name, version, repository string) string {
		return "  - name: " + name + "\n    version: \"" + version + "\"\n    repository: \"" + repository + "\"\n"
	}
	lock := func(version string) string {
		return "dependencies:\n  - name: lib\n    repository: " + repository + "\n    version: " + version + "\ndigest: sha256:0\n"
	}

	testCases := []struct {
		name      string
		chartYAML string
		lock      string
		setup     func(t *testing.T, dir string)
		want      *params.SchemaDependency
		wantErr   string
	}{
		{
			name:      "case 0: no dependencies",
			chartYAML: header,
		},
		{
			name:      "case 1: the version Chart.lock pins ships the schema",
			chartYAML: header + "dependencies:\n" + dependency("lib", ">=0.1.0", repository),
			lock:      lock("0.2.0"),
			want: &params.SchemaDependency{
				Name:             "lib",
				Ref:              "charts/lib/schemas/values.schema.json",
				Dir:              "helm/app/charts/lib",
				HTTPRepositories: []string{repository},
			},
		},
		{
			name:      "case 2: the version Chart.lock pins ships no schema",
			chartYAML: header + "dependencies:\n" + dependency("lib", ">=0.1.0", repository),
			lock:      lock("0.1.0"),
		},
		{
			name:      "case 3: without Chart.lock, the Chart.yaml version",
			chartYAML: header + "dependencies:\n" + dependency("lib", "0.2.0", repository),
			want: &params.SchemaDependency{
				Name:             "lib",
				Ref:              "charts/lib/schemas/values.schema.json",
				Dir:              "helm/app/charts/lib",
				HTTPRepositories: []string{repository},
			},
		},
		{
			name:      "case 4: a file:// dependency is read where it is",
			chartYAML: header + "dependencies:\n" + dependency("local-lib", "0.1.0", "file://../../lib/local-lib"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "lib", "local-lib", librarySchemaPath), testLibrarySchema)
			},
			want: &params.SchemaDependency{
				Name: "local-lib",
				Ref:  "../../lib/local-lib/schemas/values.schema.json",
				Dir:  "lib/local-lib",
			},
		},
		{
			name:      "case 5: a file:// dependency without a schema",
			chartYAML: header + "dependencies:\n" + dependency("local-lib", "0.1.0", "file://../../lib/local-lib"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "lib", "local-lib", "Chart.yaml"), "name: local-lib\n")
			},
		},
		{
			name:      "case 6: a dependency in charts/ is read there and not fetched",
			chartYAML: header + "dependencies:\n" + dependency("vendored", "1.0.0", "https://127.0.0.1:1/unreachable"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "helm", "app", "charts", "vendored", librarySchemaPath), testLibrarySchema)
			},
			want: &params.SchemaDependency{
				Name: "vendored",
				Ref:  "charts/vendored/schemas/values.schema.json",
				Dir:  "helm/app/charts/vendored",
			},
		},
		{
			name: "case 7: two dependencies ship a schema",
			chartYAML: header + "dependencies:\n" + dependency("lib", "0.2.0", repository) +
				dependency("local-lib", "0.1.0", "file://../../lib/local-lib"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "lib", "local-lib", librarySchemaPath), testLibrarySchema)
			},
			wantErr: "lib, local-lib",
		},
		{
			name: "case 8: a fetched schema dependency next to a file:// one",
			chartYAML: header + "dependencies:\n" + dependency("lib", "0.2.0", repository) +
				dependency("local-lib", "0.1.0", "file://../../lib/local-lib"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "lib", "local-lib", "Chart.yaml"), "name: local-lib\n")
			},
			wantErr: `dependency "local-lib" has repository "file://../../lib/local-lib"`,
		},
		{
			name:      "case 9: an unreachable repository",
			chartYAML: header + "dependencies:\n" + dependency("lib", "0.2.0", "http://127.0.0.1:1/charts"),
			wantErr:   `fetch dependency "lib" 0.2.0 of chart "app" from http://127.0.0.1:1/charts`,
		},
		{
			name:      "case 10: a repository by name",
			chartYAML: header + "dependencies:\n" + dependency("lib", "0.2.0", "@stable"),
			wantErr:   `repository "@stable", which devctl cannot fetch`,
		},
		{
			name:      "case 11: a file:// schema dependency outside the repository",
			chartYAML: header + "dependencies:\n" + dependency("outside", "0.1.0", "file://../../../outside"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "..", "outside", librarySchemaPath), testLibrarySchema)
			},
			wantErr: "outside the repository",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "repository")
			writeTestChart(t, dir, "app", tc.chartYAML, tc.lock)
			if tc.setup != nil {
				tc.setup(t, dir)
			}

			got, err := FindSchemaDependency(dir, "app")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)

			if tc.want == nil {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, tc.want.Name, got.Name)
			require.Equal(t, tc.want.Ref, got.Ref)
			require.Equal(t, tc.want.Dir, got.Dir)
			require.Equal(t, tc.want.HTTPRepositories, got.HTTPRepositories)
			require.Equal(t, tc.want.Dir == "helm/app/charts/lib", got.Fetched())
		})
	}
}

// Test_NewCreateValuesSchemaInput_schemaDependency generates the schema of a chart whose
// dependency ships one: its root references the dependency's schema, bundled into $defs,
// and is closed with unevaluatedProperties, so a library key is accepted and an unknown
// key is not. The unpacked dependency is gone afterwards.
func Test_NewCreateValuesSchemaInput_schemaDependency(t *testing.T) {
	repository := testChartRepository(t)

	dir := t.TempDir()
	writeTestChart(t, dir, "app", "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: lib\n    version: 0.2.0\n    repository: "+repository+"\n", "")
	writeTestFile(t, filepath.Join(dir, "helm", "app", "values.yaml"), "replicaCount: 1\n")
	writeTestFile(t, filepath.Join(dir, "helm", "app", "zz_generated.app-platform.values.yaml"), "managementCluster: \"\"\n")

	dep, err := FindSchemaDependency(dir, "app")
	require.NoError(t, err)
	require.NotNil(t, dep)
	require.True(t, dep.Fetched())

	t.Chdir(dir)
	p := params.Params{K8sSchemaVersion: "v1.33.1", SchemaDependencies: map[string]params.SchemaDependency{"app": *dep}}
	got, err := NewCreateValuesSchemaInput(p, "app").Generate(t.Context())
	require.NoError(t, err)

	var schema map[string]interface{}
	require.NoError(t, json.Unmarshal(got, &schema))
	require.Equal(t, "#/$defs/values.schema.json", schema["$ref"])
	require.Equal(t, false, schema["unevaluatedProperties"])
	require.NotContains(t, schema, "additionalProperties")
	defs, ok := schema["$defs"].(map[string]interface{})
	require.True(t, ok, "the dependency's schema must be bundled into $defs:\n%s", got)
	require.Contains(t, defs, "values.schema.json")
	require.Contains(t, schema["properties"], "replicaCount")

	require.NoDirExists(t, filepath.Join("helm", "app", "charts"), "the unpacked dependency must be removed")
}

// Test_unpackSchemaDependency_existing refuses to unpack over a directory that is
// already there, and leaves it alone.
func Test_unpackSchemaDependency_existing(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "helm", "app", "charts", "lib", "keep")
	writeTestFile(t, existing, "keep\n")

	_, err := unpackSchemaDependency(dir, params.SchemaDependency{Name: "lib", Dir: "helm/app/charts/lib", Archive: []byte{0}})
	require.ErrorContains(t, err, "exists")
	require.FileExists(t, existing)
}

// Test_HelmSchemaHook_schemaDependency runs the generated helm-schema hook of a chart
// whose schema dependency is fetched, with stand-ins for helm, the generator and
// schemalint: the hook adds the HTTP repositories, builds the dependencies from a copy
// of Chart.yaml and Chart.lock, unpacks the dependency for the generator and removes it
// on exit, and refuses to touch a dependency directory that is already there.
func Test_HelmSchemaHook_schemaDependency(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	dep := params.SchemaDependency{
		Name:             "lib",
		Ref:              "charts/lib/schemas/values.schema.json",
		Dir:              "helm/app/charts/lib",
		Archive:          []byte{},
		HTTPRepositories: []string{"https://charts.example.com/"},
	}
	in := NewCreatePreCommitConfigInput(params.Params{
		Language:           "generic",
		Flavors:            []string{helmchartFlavor},
		HelmCharts:         []string{"app"},
		HelmVersion:        "v4.3.1",
		SchemaDependencies: map[string]params.SchemaDependency{"app": dep},
	})
	var rendered bytes.Buffer
	require.NoError(t, internal.Execute(t.Context(), &rendered, in))

	var config struct {
		Repos []struct {
			Hooks []struct {
				ID                     string   `yaml:"id"`
				Files                  string   `yaml:"files"`
				AdditionalDependencies []string `yaml:"additional_dependencies"`
				Args                   []string `yaml:"args"`
			} `yaml:"hooks"`
		} `yaml:"repos"`
	}
	require.NoError(t, yaml.Unmarshal(rendered.Bytes(), &config))
	var files, script string
	var additional []string
	for _, r := range config.Repos {
		for _, h := range r.Hooks {
			if h.ID == "helm-schema-app" {
				files, additional, script = h.Files, h.AdditionalDependencies, h.Args[0]
			}
		}
	}
	require.NotEmpty(t, script, "no helm-schema-app hook in\n%s", rendered.String())
	require.Contains(t, additional, "helm.sh/helm/v4/cmd/helm@v4.3.1")
	filesRe := regexp.MustCompile(files)
	for _, path := range []string{"helm/app/Chart.yaml", "helm/app/Chart.lock", "helm/app/values.yaml"} {
		require.True(t, filesRe.MatchString(path), "files %q must match %s", files, path)
	}
	require.False(t, filesRe.MatchString("helm/app/templates/deployment.yaml"))

	lib := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "lib", Version: "0.2.0", Type: "library"},
		Files:    []*common.File{{Name: librarySchemaPath, Data: []byte(testLibrarySchema)}},
	}
	pkg, err := chartutil.Save(lib, t.TempDir())
	require.NoError(t, err)

	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "helm.log")
	stubs := map[string]string{
		"helm": `#!/bin/sh
set -e
echo "$*" >> "$HELM_LOG"
if [ "$1" = dependency ]; then
  test -f "$3/Chart.yaml"
  test -f "$3/Chart.lock"
  mkdir -p "$3/charts"
  cp "$LIB_PACKAGE" "$3/charts/"
fi
`,
		"helm-values-schema-json": `#!/bin/sh
set -e
test -f helm/app/charts/lib/schemas/values.schema.json
cp helm/app/values.schema.json "$4"
`,
		"schemalint": `#!/bin/sh
cp helm/app/values.schema.json "$4"
`,
	}
	for name, content := range stubs {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(content), 0o700)) // #nosec G306 -- test stand-in executables
	}

	run := func(t *testing.T, dir string) (string, error) {
		cmd := exec.Command("sh", "-c", script) // #nosec G204 -- the rendered hook script under test
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"HELM_LOG="+log,
			"LIB_PACKAGE="+pkg,
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	repoDir := func(t *testing.T) string {
		dir := t.TempDir()
		writeTestChart(t, dir, "app", "apiVersion: v2\nname: app\nversion: 0.1.0\n", "dependencies: []\n")
		writeTestFile(t, filepath.Join(dir, "helm", "app", "values.schema.json"), "{}\n")
		return dir
	}

	t.Run("fetches, unpacks and cleans up", func(t *testing.T) {
		dir := repoDir(t)
		out, err := run(t, dir)
		require.NoError(t, err, out)

		calls, err := os.ReadFile(log) // #nosec G304 -- t.TempDir path
		require.NoError(t, err)
		require.Contains(t, string(calls), "repo add dependency-0 https://charts.example.com/")
		require.Contains(t, string(calls), "dependency build ")
		require.NoDirExists(t, filepath.Join(dir, "helm", "app", "charts"))
	})

	t.Run("refuses an existing dependency directory", func(t *testing.T) {
		dir := repoDir(t)
		existing := filepath.Join(dir, "helm", "app", "charts", "lib", "keep")
		writeTestFile(t, existing, "keep\n")

		out, err := run(t, dir)
		require.Error(t, err)
		require.Contains(t, out, "helm/app/charts/lib exists")
		require.FileExists(t, existing)
	})
}
