package file

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/devctl/v8/pkg/gen/input/precommit/internal/params"
	"github.com/giantswarm/devctl/v8/pkg/gen/internal"
)

const (
	testSchemaRef     = "charts/lib/schemas/values.schema.json"
	testLibrarySchema = `{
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
)

// testChartPackage is a chart package of chart name at version holding files besides
// its Chart.yaml.
func testChartPackage(t *testing.T, name, version string, files map[string]string) []byte {
	t.Helper()

	all := map[string]string{"Chart.yaml": "apiVersion: v2\nname: " + name + "\nversion: " + version + "\ntype: library\n"}
	for p, c := range files {
		all[p] = c
	}
	paths := make([]string, 0, len(all))
	for p := range all {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, p := range paths {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name + "/" + p, Mode: 0o644, Size: int64(len(all[p])), Typeflag: tar.TypeReg}))
		_, err := tw.Write([]byte(all[p]))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// requestLog records the paths a test server was asked for.
type requestLog struct {
	mu    sync.Mutex
	paths []string
}

func (l *requestLog) add(p string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paths = append(l.paths, p)
}

func (l *requestLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.paths...)
}

// testHTTPRepository serves an HTTP chart repository on the loopback interface with
// chart lib at 0.1.0 and 0.2.0, both shipping testSchemaRef's schema.
func testHTTPRepository(t *testing.T) (string, *requestLog) {
	t.Helper()

	log := &requestLog{}
	packages := map[string][]byte{}
	index := "apiVersion: v1\nentries:\n  lib:\n"
	for _, version := range []string{"0.1.0", "0.2.0"} {
		file := "lib-" + version + ".tgz"
		packages["/"+file] = testChartPackage(t, "lib", version, map[string]string{"schemas/values.schema.json": testLibrarySchema})
		index += "    - name: lib\n      version: " + version + "\n      urls:\n        - " + file + "\n"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r.URL.Path)
		if r.URL.Path == "/index.yaml" {
			_, _ = w.Write([]byte(index))
			return
		}
		if pkg, ok := packages[r.URL.Path]; ok {
			_, _ = w.Write(pkg)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, log
}

// testOCIRegistry serves an OCI registry on the loopback interface with
// charts/<name>:<version> pushed the way `helm push` stores a chart.
func testOCIRegistry(t *testing.T, charts map[string][]byte) (string, *requestLog) {
	t.Helper()

	digest := func(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }
	log := &requestLog{}
	blobs := map[string][]byte{}
	manifests := map[string][]byte{}
	for ref, pkg := range charts {
		config := []byte(`{}`)
		blobs[digest(config)] = config
		blobs[digest(pkg)] = pkg
		manifest, err := json.Marshal(map[string]interface{}{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config":        map[string]interface{}{"mediaType": "application/vnd.cncf.helm.config.v1+json", "digest": digest(config), "size": len(config)},
			"layers":        []map[string]interface{}{{"mediaType": helmChartContentMediaType, "digest": digest(pkg), "size": len(pkg)}},
		})
		require.NoError(t, err)
		name, tag, _ := strings.Cut(ref, ":")
		manifests["/v2/charts/"+name+"/manifests/"+tag] = manifest
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r.URL.Path)
		if m, ok := manifests[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", digest(m))
			w.Header().Set("Content-Length", fmt.Sprint(len(m)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(m)
			}
			return
		}
		if i := strings.Index(r.URL.Path, "/blobs/"); i >= 0 {
			if b, ok := blobs[r.URL.Path[i+len("/blobs/"):]]; ok {
				w.Header().Set("Content-Length", fmt.Sprint(len(b)))
				_, _ = w.Write(b)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return "oci://" + strings.TrimPrefix(srv.URL, "http://") + "/charts", log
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

func testDependency(name, version, repository string) string {
	return "  - name: " + name + "\n    version: \"" + version + "\"\n    repository: \"" + repository + "\"\n"
}

func Test_ReadSchemaRootRef(t *testing.T) {
	dir := t.TempDir()
	writeTestChart(t, dir, "app", "name: app\n", "")

	ref, err := ReadSchemaRootRef(dir, "app")
	require.NoError(t, err)
	require.Empty(t, ref, "a chart without .schema.yaml has no ref")

	writeTestFile(t, filepath.Join(dir, "helm", "app", ".schema.yaml"), "schemaRoot:\n  additionalProperties: false\n")
	ref, err = ReadSchemaRootRef(dir, "app")
	require.NoError(t, err)
	require.Empty(t, ref)

	writeTestFile(t, filepath.Join(dir, "helm", "app", ".schema.yaml"), "schemaRoot:\n  ref: "+testSchemaRef+"\n")
	ref, err = ReadSchemaRootRef(dir, "app")
	require.NoError(t, err)
	require.Equal(t, testSchemaRef, ref)
}

func Test_ResolveSchemaDependency(t *testing.T) {
	ociRepository, ociLog := testOCIRegistry(t, map[string][]byte{
		"lib:0.2.0":   testChartPackage(t, "lib", "0.2.0", map[string]string{"schemas/values.schema.json": testLibrarySchema}),
		"other:1.0.0": testChartPackage(t, "other", "1.0.0", nil),
		"bare:1.0.0":  testChartPackage(t, "bare", "1.0.0", nil),
	})
	httpRepository, httpLog := testHTTPRepository(t)

	const header = "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n"
	// Dependencies the ref does not name: devctl must never touch them, whether it could
	// resolve them or not.
	others := testDependency("other", "1.0.0", ociRepository) + testDependency("aliased", "1.0.0", "@stable") + testDependency("named", "1.0.0", "stable")

	testCases := []struct {
		name      string
		ref       string
		chartYAML string
		lock      string
		setup     func(t *testing.T, dir string)
		want      params.SchemaDependency
		fetched   bool
		requests  func() []string
		wantPaths []string
		wantErr   string
	}{
		{
			name:      "case 0: oci:// dependency, only it is fetched",
			ref:       testSchemaRef,
			chartYAML: header + testDependency("lib", "0.2.0", ociRepository) + others,
			want:      params.SchemaDependency{Ref: testSchemaRef, Name: "lib", Dir: "helm/app/charts/lib"},
			fetched:   true,
			requests:  ociLog.get,
		},
		{
			name:      "case 1: http(s):// dependency at the version Chart.lock pins",
			ref:       testSchemaRef,
			chartYAML: header + testDependency("lib", ">=0.1.0", httpRepository) + others,
			lock:      "dependencies:\n- name: lib\n  repository: " + httpRepository + "\n  version: 0.1.0\n",
			want:      params.SchemaDependency{Ref: testSchemaRef, Name: "lib", Dir: "helm/app/charts/lib"},
			fetched:   true,
			requests:  httpLog.get,
			wantPaths: []string{"/index.yaml", "/lib-0.1.0.tgz"},
		},
		{
			name:      "case 2: http(s):// dependency without Chart.lock, the highest version the constraint allows",
			ref:       testSchemaRef,
			chartYAML: header + testDependency("lib", ">=0.1.0", httpRepository),
			want:      params.SchemaDependency{Ref: testSchemaRef, Name: "lib", Dir: "helm/app/charts/lib"},
			fetched:   true,
			requests:  httpLog.get,
			wantPaths: []string{"/index.yaml", "/lib-0.2.0.tgz"},
		},
		{
			name:      "case 3: file:// dependency",
			ref:       "charts/local-lib/schemas/values.schema.json",
			chartYAML: header + testDependency("local-lib", "0.1.0", "file://../../lib/local-lib") + others,
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "lib", "local-lib", "schemas", "values.schema.json"), testLibrarySchema)
			},
			want: params.SchemaDependency{Ref: "charts/local-lib/schemas/values.schema.json", Name: "local-lib", Dir: "helm/app/charts/local-lib", SourceDir: "lib/local-lib"},
		},
		{
			name:      "case 4: a dependency in charts/ is used as it is",
			ref:       testSchemaRef,
			chartYAML: header + testDependency("lib", "0.2.0", "http://127.0.0.1:1/unreachable"),
			setup: func(t *testing.T, dir string) {
				writeTestFile(t, filepath.Join(dir, "helm", "app", "charts", "lib", "schemas", "values.schema.json"), testLibrarySchema)
			},
			want: params.SchemaDependency{Ref: testSchemaRef, Name: "lib", Dir: "helm/app/charts/lib"},
		},
		{
			name:      "case 5: a dependency named by its alias",
			ref:       "charts/mylib/schemas/values.schema.json",
			chartYAML: header + "  - name: lib\n    alias: mylib\n    version: 0.2.0\n    repository: " + ociRepository + "\n",
			want:      params.SchemaDependency{Ref: "charts/mylib/schemas/values.schema.json", Name: "lib", Dir: "helm/app/charts/mylib"},
			fetched:   true,
		},
		{
			name:      "case 6: the ref names no dependency",
			ref:       "charts/missing/schemas/values.schema.json",
			chartYAML: header + others,
			wantErr:   `names dependency "missing", which helm/app/Chart.yaml does not declare`,
		},
		{
			name:      "case 7: the ref is not below charts/",
			ref:       "schemas/values.schema.json",
			chartYAML: header + others,
			wantErr:   "must be charts/<dependency>/<path>",
		},
		{
			name:      "case 8: the package ships no such file",
			ref:       "charts/bare/schemas/values.schema.json",
			chartYAML: header + testDependency("bare", "1.0.0", ociRepository),
			wantErr:   "ships no schemas/values.schema.json",
		},
		{
			name:      "case 9: an unreachable repository",
			ref:       testSchemaRef,
			chartYAML: header + testDependency("lib", "0.2.0", "http://127.0.0.1:1/charts"),
			wantErr:   `fetch dependency "lib" 0.2.0 of chart "app" from http://127.0.0.1:1/charts`,
		},
		{
			name:      "case 10: the named dependency's repository is referenced by name",
			ref:       testSchemaRef,
			chartYAML: header + testDependency("lib", "0.2.0", "@stable"),
			wantErr:   `repository "@stable", which devctl cannot fetch`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			before := 0
			if tc.requests != nil {
				before = len(tc.requests())
			}

			dir := filepath.Join(t.TempDir(), "repository")
			writeTestChart(t, dir, "app", tc.chartYAML, tc.lock)
			if tc.setup != nil {
				tc.setup(t, dir)
			}

			got, err := ResolveSchemaDependency(dir, "app", tc.ref)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.fetched, got.Archive != nil)
			got.Archive = nil
			require.Equal(t, tc.want, *got)

			if tc.requests != nil {
				requests := tc.requests()[before:]
				for _, p := range requests {
					require.NotContains(t, p, "other", "a dependency the ref does not name must not be requested")
				}
				if tc.wantPaths != nil {
					require.Equal(t, tc.wantPaths, requests)
				}
				require.NotEmpty(t, requests)
			}
		})
	}
}

// Test_NewCreateValuesSchemaInput_schemaDependency generates the schema of a chart whose
// .schema.yaml references a dependency's schema: its root references it, bundled into
// $defs, and is closed with unevaluatedProperties. The unpacked dependency is gone
// afterwards.
func Test_NewCreateValuesSchemaInput_schemaDependency(t *testing.T) {
	repository, _ := testHTTPRepository(t)

	dir := t.TempDir()
	writeTestChart(t, dir, "app", "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n"+testDependency("lib", "0.2.0", repository), "")
	writeTestFile(t, filepath.Join(dir, "helm", "app", "values.yaml"), "replicaCount: 1\n")
	writeTestFile(t, filepath.Join(dir, "helm", "app", "zz_generated.app-platform.values.yaml"), "managementCluster: \"\"\n")

	dep, err := ResolveSchemaDependency(dir, "app", testSchemaRef)
	require.NoError(t, err)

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

// Test_LockedDependencyPython runs the program the helm-schema hook reads a
// dependency's repository and version with.
func Test_LockedDependencyPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	const chartYAML = "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: other\n    version: 1.0.0\n    repository: https://charts.example.com\n  - name: lib\n    version: \">=0.1.0\"\n    repository: \"oci://registry.example.com/charts\"\nannotations:\n  version: 9.9.9\n"
	const lock = "dependencies:\n- name: other\n  repository: https://charts.example.com\n  version: 1.0.0\n- name: lib\n  repository: oci://registry.example.com/charts\n  version: 0.2.0\ndigest: sha256:0\ngenerated: \"2026-12-04T00:00:00Z\"\n"

	for name, tc := range map[string]struct {
		lock    string
		dep     string
		want    string
		wantErr bool
	}{
		"Chart.lock pins it": {lock: lock, dep: "lib", want: "oci://registry.example.com/charts 0.2.0\n"},
		"no Chart.lock":      {dep: "lib", want: "oci://registry.example.com/charts >=0.1.0\n"},
		"no such dependency": {lock: lock, dep: "missing", wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestChart(t, dir, "app", chartYAML, tc.lock)
			cmd := exec.Command("python3", "-c", lockedDependencyPython, filepath.Join(dir, "helm", "app"), tc.dep) // #nosec G204 -- the generated program under test
			out, err := cmd.Output()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, string(out))
		})
	}
}

// Test_HelmSchemaHook_schemaDependency runs the generated helm-schema hook of a chart
// whose .schema.yaml references a dependency's schema, with stand-ins for helm, the
// generator and schemalint: the hook pulls only that dependency at the version Chart.lock
// pins, or copies a file:// one, puts it in charts/ for the generator and removes it on
// exit, and uses a dependency directory that is already there as it is.
func Test_HelmSchemaHook_schemaDependency(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	dep := params.SchemaDependency{Ref: "charts/mylib/schemas/values.schema.json", Name: "lib", Dir: "helm/app/charts/mylib"}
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
	for _, p := range []string{"helm/app/Chart.yaml", "helm/app/Chart.lock", "helm/app/values.yaml", "helm/app/charts/mylib/schemas/pod.schema.json"} {
		require.True(t, filesRe.MatchString(p), "files %q must match %s", files, p)
	}
	require.False(t, filesRe.MatchString("helm/app/templates/deployment.yaml"))

	pkg := filepath.Join(t.TempDir(), "lib-0.2.0.tgz")
	require.NoError(t, os.WriteFile(pkg, testChartPackage(t, "lib", "0.2.0", map[string]string{"schemas/values.schema.json": testLibrarySchema}), 0o600))

	bin := t.TempDir()
	stubs := map[string]string{
		"helm": `#!/bin/sh
set -e
echo "$*" >> "$HELM_LOG"
while [ "$1" != -d ]; do shift; done
cp "$LIB_PACKAGE" "$2/"
`,
		"helm-values-schema-json": `#!/bin/sh
set -e
test -f helm/app/charts/mylib/schemas/values.schema.json
cp helm/app/values.schema.json "$4"
`,
		"schemalint": `#!/bin/sh
cp helm/app/values.schema.json "$4"
`,
	}
	for name, c := range stubs {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(c), 0o700)) // #nosec G306 -- test stand-in executables
	}

	const chartYAML = "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: other\n    version: 1.0.0\n    repository: \"@stable\"\n  - name: lib\n    alias: mylib\n    version: \">=0.1.0\"\n    repository: oci://registry.example.com/charts\n"
	const lock = "dependencies:\n- name: other\n  repository: '@stable'\n  version: 1.0.0\n- name: lib\n  repository: oci://registry.example.com/charts\n  version: 0.2.0\n"

	run := func(t *testing.T, dir, log string) (string, error) {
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
	repoDir := func(t *testing.T, chartYAML, lock string) string {
		dir := t.TempDir()
		writeTestChart(t, dir, "app", chartYAML, lock)
		writeTestFile(t, filepath.Join(dir, "helm", "app", "values.schema.json"), "{}\n")
		return dir
	}

	t.Run("pulls only the named dependency and cleans up", func(t *testing.T) {
		dir := repoDir(t, chartYAML, lock)
		log := filepath.Join(t.TempDir(), "helm.log")
		out, err := run(t, dir, log)
		require.NoError(t, err, out)

		calls, err := os.ReadFile(log) // #nosec G304 -- t.TempDir path
		require.NoError(t, err)
		require.Regexp(t, `^pull oci://registry.example.com/charts/lib --version 0.2.0 -d \S+\n$`, string(calls))
		require.NoDirExists(t, filepath.Join(dir, "helm", "app", "charts"))
	})

	t.Run("copies a file:// dependency", func(t *testing.T) {
		dir := repoDir(t, strings.ReplaceAll(chartYAML, "oci://registry.example.com/charts", "file://../../lib/lib"), "")
		writeTestFile(t, filepath.Join(dir, "lib", "lib", "schemas", "values.schema.json"), testLibrarySchema)
		log := filepath.Join(t.TempDir(), "helm.log")
		out, err := run(t, dir, log)
		require.NoError(t, err, out)
		require.NoFileExists(t, log, "a file:// dependency needs no helm")
		require.NoDirExists(t, filepath.Join(dir, "helm", "app", "charts"))
	})

	t.Run("uses a dependency directory that is there", func(t *testing.T) {
		dir := repoDir(t, chartYAML, lock)
		existing := filepath.Join(dir, "helm", "app", "charts", "mylib", "schemas", "values.schema.json")
		writeTestFile(t, existing, testLibrarySchema)
		log := filepath.Join(t.TempDir(), "helm.log")
		out, err := run(t, dir, log)
		require.NoError(t, err, out)
		require.NoFileExists(t, log)
		require.FileExists(t, existing)
	})
}
