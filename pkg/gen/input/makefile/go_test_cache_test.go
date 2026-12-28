package makefile

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"

	"github.com/giantswarm/devctl/v8/pkg/gen"
)

// TestGoTestKeepsCacheAcrossCommits runs the generated test target twice with
// the real go command, on two commits with the same Go files and with another
// build time: the second run takes the package from the Go test cache. The
// fixture's own test fails without the version that TEST_LDFLAGS sets, in a file
// that make includes before the generated one and in one that it includes after.
func TestGoTestKeepsCacheAcrossCommits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the generated Makefile requires a POSIX shell")
	}
	for _, tool := range []string{"make", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	cached := regexp.MustCompile(`(?m)^ok\s+github\.com/example/fixture/pkg/project\s+\(cached\)`)
	const setFlags = "TEST_LDFLAGS = -X '$(MODULE)/pkg/project.version=4.5.6'\n"

	testCases := []struct {
		name        string
		customFile  string
		wantVersion string
	}{
		{name: "case 0: default flags"},
		{name: "case 1: flags set before the generated file", customFile: "Makefile.custom.mk", wantVersion: "4.5.6"},
		{name: "case 2: flags set after the generated file", customFile: "Makefile.zzz.custom.mk", wantVersion: "4.5.6"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			run := func(name string, args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), name, args...) //nolint:gosec // test-owned commands in a temporary repository
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "MAKEFLAGS=", "TEST_LDFLAGS=",
					"GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOENV=off", "GOFLAGS=",
					"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
					"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
					"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
				)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %v: %v\n%s", name, args, err, out)
				}
				return string(out)
			}
			files := map[string]string{
				"Makefile":               "include Makefile.*.mk\n",
				"Makefile.gen.go.mk":     string(renderGoBinaryMakefile(t, gen.FlavourGeneric)),
				"go.mod":                 "module github.com/example/fixture\n\ngo 1.26.5\n",
				"pkg/project/project.go": "package project\n\nvar version, buildTimestamp, gitSHA = \"dev\", \"\", \"\"\n",
				"pkg/project/project_test.go": `package project

import "testing"

func TestVersion(t *testing.T) {
	if want := "` + tc.wantVersion + `"; want != "" && version != want {
		t.Fatalf("version = %q, want %q", version, want)
	}
}
`,
			}
			if tc.customFile != "" {
				files[tc.customFile] = setFlags
			}
			for path, body := range files {
				path = filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			run("git", "init", "--initial-branch=main")
			run("git", "add", ".")
			run("git", "commit", "-m", "fixture")
			run("git", "tag", "v1.2.3")
			run("make", "test", "RACE=", "BUILDTIMESTAMP=2026-01-01T00:00:00Z")

			run("git", "commit", "--allow-empty", "-m", "no change to a test input")
			out := run("make", "test", "RACE=", "BUILDTIMESTAMP=2026-01-02T00:00:00Z")
			if !cached.MatchString(out) {
				t.Errorf("the second make test did not use the test cache:\n%s", out)
			}
		})
	}
}
