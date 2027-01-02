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

// TestGoTestCache runs the generated test target three times with the real go
// command: twice on one commit with one build time, then on a new commit with the
// same Go files and another build time. The fixture's own test writes one byte to
// a file outside the module each time it runs, so the size of that file tells how
// often Go ran it: once when the later results come from the test cache, which the
// last output must then say. The fixture's test also fails when it is linked with
// other values than expected.
func TestGoTestCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the generated Makefile requires a POSIX shell")
	}
	for _, tool := range []string{"make", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	cached := regexp.MustCompile(`(?m)^ok\s+github\.com/example/fixture/pkg/project\s+\(cached\)`)
	const (
		before    = "Makefile.custom.mk"     // make includes it before the generated file
		after     = "Makefile.zzz.custom.mk" // and this one after it
		cacheOn   = "TEST_CACHE = on\n"
		cacheOff  = "TEST_CACHE = off\n"
		linkFlags = "TEST_LDFLAGS = -X '$(MODULE)/pkg/project.version=4.5.6'\n"
	)

	testCases := []struct {
		name        string
		ci          string
		goflags     string
		customFile  string
		custom      string
		wantVersion string
		wantRuns    int64
	}{
		{name: "case 0: outside CI", wantVersion: "dev", wantRuns: 1},
		{name: "case 1: CI=false is outside CI", ci: "false", wantVersion: "dev", wantRuns: 1},
		{name: "case 2: in CI", ci: "true", wantVersion: "dev", wantRuns: 3},
		{name: "case 3: a blank CI is in CI", ci: " ", wantVersion: "dev", wantRuns: 3},
		{name: "case 4: on in CI, set before", ci: "true", customFile: before, custom: cacheOn, wantVersion: "dev", wantRuns: 1},
		{name: "case 5: on in CI, set after", ci: "true", customFile: after, custom: cacheOn, wantVersion: "dev", wantRuns: 1},
		{name: "case 6: off outside CI, set before", customFile: before, custom: cacheOff, wantVersion: "dev", wantRuns: 3},
		{name: "case 7: off outside CI, set after", customFile: after, custom: cacheOff, wantVersion: "dev", wantRuns: 3},
		{name: "case 8: another value is off", customFile: after, custom: "TEST_CACHE = on off\n", wantVersion: "dev", wantRuns: 3},
		{name: "case 9: link flags in CI, set before", ci: "true", customFile: before, custom: linkFlags, wantVersion: "4.5.6", wantRuns: 3},
		{name: "case 10: link flags outside CI, set after", customFile: after, custom: linkFlags, wantVersion: "4.5.6", wantRuns: 1},
		{name: "case 11: a count in GOFLAGS stays", ci: "true", goflags: "-p=2 -count=5", wantVersion: "dev", wantRuns: 15},
		{name: "case 12: the other name of the count", ci: "true", goflags: "-test.count=5", wantVersion: "dev", wantRuns: 15},
		{name: "case 13: GOFLAGS without a count", ci: "true", goflags: "-p=2", wantVersion: "dev", wantRuns: 3},
		{name: "case 14: a value that contains on", customFile: after, custom: "TEST_CACHE = onxxon\n", wantVersion: "dev", wantRuns: 3},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runs := filepath.Join(t.TempDir(), "runs")
			for _, key := range []string{"LDFLAGS", "TEST_LDFLAGS", "TEST_CACHE", "MAKEFILES", "GNUMAKEFLAGS"} {
				t.Setenv(key, "") // restores the caller's value at cleanup
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			makeTest := func(buildTimestamp string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "make", "test", "RACE=", "BUILDTIMESTAMP="+buildTimestamp) //nolint:gosec // the arguments are the test's own
				cmd.Dir = dir
				// An empty CI is the same as none for the recipe.
				cmd.Env = append(os.Environ(), "CI="+tc.ci, "GOFLAGS="+tc.goflags, "MAKEFLAGS=", "GODEBUG=",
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
				"pkg/project/project.go": "package project\n\nvar version, buildTimestamp, gitSHA = \"dev\", \"none\", \"none\"\n",
				"pkg/project/project_test.go": `package project

import (
	"os"
	"testing"
)

func TestLinkedValues(t *testing.T) {
	if version != "` + tc.wantVersion + `" || buildTimestamp != "none" || gitSHA != "none" {
		t.Fatalf("version = %q, buildTimestamp = %q, gitSHA = %q", version, buildTimestamp, gitSHA)
	}
	f, err := os.OpenFile("` + runs + `", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("x"); err != nil {
		t.Fatal(err)
	}
}
`,
			}
			if tc.customFile != "" {
				files[tc.customFile] = tc.custom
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
			makeTest("2026-01-01T00:00:00Z")

			gittest.RunGit(t, dir, "commit", "--allow-empty", "-m", "no change to a test input")
			out := makeTest("2026-01-02T00:00:00Z")
			if wantCached := tc.wantRuns == 1; cached.MatchString(out) != wantCached {
				t.Errorf("last result from the test cache = %t, want %t:\n%s", !wantCached, wantCached, out)
			}

			info, err := os.Stat(runs)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() != tc.wantRuns {
				t.Errorf("Go ran the fixture's test %d times in three make test, want %d", info.Size(), tc.wantRuns)
			}
		})
	}
}
