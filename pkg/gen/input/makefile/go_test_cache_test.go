package makefile

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"

	"github.com/giantswarm/devctl/v8/internal/gittest"
	"github.com/giantswarm/devctl/v8/pkg/gen"
)

// TestGoTestCache runs the generated test target twice with the real go command,
// on two commits with the same Go files and with another build time. The second
// run takes the package from the Go test cache outside CI, and in CI only with
// TEST_CACHE_IN_CI. The fixture's own test fails without the version that
// TEST_LDFLAGS sets. The cases set the two variables in a file that make includes
// before the generated one and in one that it includes after.
func TestGoTestCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the generated Makefile requires a POSIX shell")
	}
	for _, tool := range []string{"make", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	result := regexp.MustCompile(`(?m)^ok\s+github\.com/example/fixture/pkg/project\s+(\(cached\))?`)
	const custom = "TEST_LDFLAGS = -X '$(MODULE)/pkg/project.version=4.5.6'\nTEST_CACHE_IN_CI = true\n"

	testCases := []struct {
		name        string
		ci          string
		customFile  string
		wantVersion string
		wantCached  bool
	}{
		{name: "case 0: outside CI", wantCached: true},
		{name: "case 1: CI=false", ci: "false", wantCached: true},
		{name: "case 2: in CI", ci: "true"},
		{name: "case 3: in CI, variables set before the generated file", ci: "true", customFile: "Makefile.custom.mk", wantVersion: "4.5.6", wantCached: true},
		{name: "case 4: in CI, variables set after the generated file", ci: "true", customFile: "Makefile.zzz.custom.mk", wantVersion: "4.5.6", wantCached: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, key := range []string{"LDFLAGS", "TEST_LDFLAGS", "TEST_CACHE_IN_CI", "TEST_NO_CACHE", "MAKEFILES", "GNUMAKEFLAGS"} {
				t.Setenv(key, "") // restores the caller's value at cleanup
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			makeTest := func(buildTimestamp string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "make", "test", "RACE=", "BUILDTIMESTAMP="+buildTimestamp) //nolint:gosec // the arguments are the test's own
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "CI="+tc.ci, "MAKEFLAGS=", "GODEBUG=", "GOFLAGS=",
					"GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOENV=off")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("make test: %v\n%s", err, out)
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
				files[tc.customFile] = custom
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
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			// RunGit also takes the caller's git variables out of the environment that make gets.
			gittest.RunGit(t, dir, "init")
			gittest.RunGit(t, dir, "add", ".")
			gittest.RunGit(t, dir, "commit", "-m", "fixture")
			gittest.RunGit(t, dir, "tag", "v1.2.3")
			makeTest("2026-01-01T00:00:00Z")

			gittest.RunGit(t, dir, "commit", "--allow-empty", "-m", "no change to a test input")
			out := makeTest("2026-01-02T00:00:00Z")
			match := result.FindStringSubmatch(out)
			if match == nil {
				t.Fatalf("no result of the package:\n%s", out)
			}
			if got := match[1] != ""; got != tc.wantCached {
				t.Errorf("second make test: result from the test cache = %t, want %t\n%s", got, tc.wantCached, out)
			}
		})
	}
}
