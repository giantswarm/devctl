package reposetup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
// example-lib 0.1.0, a library chart that ships schemas/values.schema.json, served from
// an HTTP chart repository on the loopback interface, and whose .schema.yaml references
// that schema at its root. mask replaces the repository's URL with
// libraryRepositoryURL.
func libraryRenderer(t *testing.T) (renderer Renderer, mask func(string) string) {
	t.Helper()

	pkg := libraryPackage(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml":
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  example-lib:\n    - name: example-lib\n      version: 0.1.0\n      urls:\n        - example-lib-0.1.0.tgz\n"))
		case "/example-lib-0.1.0.tgz":
			_, _ = w.Write(pkg)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	if err := copyTree(filepath.Join("testdata", "templates"), root); err != nil {
		t.Fatalf("copy templates: %v", err)
	}
	chartDir := filepath.Join(root, "template-app", "helm", "{APP-NAME}")
	f, err := os.OpenFile(filepath.Join(chartDir, "Chart.yaml"), os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- the copy in t.TempDir()
	if err != nil {
		t.Fatalf("open Chart.yaml: %v", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("dependencies:\n  - name: example-lib\n    version: 0.1.0\n    repository: " + srv.URL + "\n"); err != nil {
		t.Fatalf("add dependency: %v", err)
	}
	if err := os.WriteFile(filepath.Join(chartDir, ".schema.yaml"), []byte("schemaRoot:\n  ref: charts/example-lib/schemas/values.schema.json\n"), 0o600); err != nil {
		t.Fatalf("write .schema.yaml: %v", err)
	}

	return Renderer{Templates: DirTemplates{Root: root}}, func(s string) string {
		return strings.ReplaceAll(s, srv.URL, libraryRepositoryURL)
	}
}

// libraryPackage is the chart package of example-lib 0.1.0.
func libraryPackage(t *testing.T) []byte {
	t.Helper()

	files := []struct{ name, content string }{
		{"Chart.yaml", "apiVersion: v2\nname: example-lib\nversion: 0.1.0\ntype: library\n"},
		{"schemas/values.schema.json", librarySchema},
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "example-lib/" + f.name, Mode: 0o644, Size: int64(len(f.content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
