package reposetup

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/chart/common"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/provenance"
	repo "helm.sh/helm/v4/pkg/repo/v1"
)

// libraryRepositoryURL stands in for the chart repository's loopback URL in a golden.
const libraryRepositoryURL = "http://chart-repository.invalid"

const librarySchema = `{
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
        "example-lib": {"type": "object"}
    }
}
`

// libraryRenderer renders from a copy of the test templates whose chart depends on
// example-lib 0.1.0, a library chart that ships schemas/values.schema.json, served
// from an HTTP chart repository on the loopback interface. mask replaces the
// repository's URL with libraryRepositoryURL.
func libraryRenderer(t *testing.T) (renderer Renderer, mask func(string) string) {
	t.Helper()

	t.Setenv("HELM_CACHE_HOME", t.TempDir())
	t.Setenv("HELM_CONFIG_HOME", t.TempDir())
	t.Setenv("HELM_DATA_HOME", t.TempDir())

	repoDir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(repoDir)))
	t.Cleanup(srv.Close)

	lib := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "example-lib", Version: "0.1.0", Type: "library"},
		Files:    []*common.File{{Name: "schemas/values.schema.json", Data: []byte(librarySchema)}},
	}
	pkg, err := chartutil.Save(lib, repoDir)
	if err != nil {
		t.Fatalf("package library chart: %v", err)
	}
	digest, err := provenance.DigestFile(pkg)
	if err != nil {
		t.Fatalf("digest library chart: %v", err)
	}
	index := repo.NewIndexFile()
	if err := index.MustAdd(lib.Metadata, filepath.Base(pkg), srv.URL, digest); err != nil {
		t.Fatalf("index library chart: %v", err)
	}
	if err := index.WriteFile(filepath.Join(repoDir, "index.yaml"), 0o600); err != nil {
		t.Fatalf("write index: %v", err)
	}

	root := t.TempDir()
	if err := copyTree(filepath.Join("testdata", "templates"), root); err != nil {
		t.Fatalf("copy templates: %v", err)
	}
	chartYAML := filepath.Join(root, "template-app", "helm", "{APP-NAME}", "Chart.yaml")
	f, err := os.OpenFile(chartYAML, os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- the copy in t.TempDir()
	if err != nil {
		t.Fatalf("open Chart.yaml: %v", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("dependencies:\n  - name: example-lib\n    version: 0.1.0\n    repository: " + srv.URL + "\n"); err != nil {
		t.Fatalf("add dependency: %v", err)
	}

	return Renderer{Templates: DirTemplates{Root: root}}, func(s string) string {
		return strings.ReplaceAll(s, srv.URL, libraryRepositoryURL)
	}
}
