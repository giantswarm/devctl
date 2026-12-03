package workstation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Fake values in credential formats, built at run time so that no secret
// scanner takes the source for a leak.
var (
	fakeGitHubToken = "gh" + "p_" + strings.Repeat("x", 36)
	fakeJWT         = strings.Join([]string{"ey" + strings.Repeat("J", 20), "ey" + strings.Repeat("J", 20), strings.Repeat("s", 12)}, ".")
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironment(t *testing.T) {
	f := newFakeMachine(t, "linux")
	keyFile := filepath.Join(t.TempDir(), "age.txt")
	writeFile(t, keyFile, "a key file")
	for k, v := range map[string]string{ // #nosec G101 -- fake values that look like credentials
		"SOMETHING":                   fakeGitHubToken,
		"GITHUB_TOKEN":                fakeGitHubToken,
		"MY_API_KEY":                  "notarealsecret123",
		"AWS_ACCESS_KEY_ID":           "AKIAEXAMPLEEXAMPLE",
		"KITTY_PUBLIC_KEY":            "1:abcdefghijklmnop",
		"HL_INITIAL_WORKSPACE_TOKEN":  strings.Repeat("w", 16),
		"OPSCTL_GITHUB_TOKEN":         "op://Employee/OPSCTL_GITHUB_TOKEN/password",
		"SHORT_TOKEN":                 "1",
		"SOPS_AGE_KEY_FILE":           keyFile,
		"GOOGLE_APPLICATION_SECRET":   keyFile,
		"CLAUDE_CODE_MESSAGING_TOKEN": fakeJWT,
		"PATHEXT":                     ".exe",
	} {
		f.env[k] = v
	}
	writeFile(t, filepath.Join(f.checker.Home, ".zshrc"), "# secrets\nalias k=kubectl\nexport MY_API_KEY=notarealsecret123\n")
	writeFile(t, filepath.Join(f.checker.Home, ".config", "fish", "conf.d", "secrets.fish"), "set -gx MY_API_KEY notarealsecret123\n")

	r := f.checker.checkEnvironment(t.Context())
	if r.Status != StatusWarn || r.Found != "GITHUB_TOKEN, MY_API_KEY, SOMETHING" {
		t.Fatalf("%s: %s %q", r.Status, r.Found, r.Problems)
	}
	want := []Variable{
		{Name: "GITHUB_TOKEN", Format: "GitHub token"},
		{Name: "MY_API_KEY", SetIn: []string{"~/.zshrc:3", "~/.config/fish/conf.d/secrets.fish:1"}},
		{Name: "SOMETHING", Format: "GitHub token"},
	}
	for i, v := range r.Variables {
		if v.Name != want[i].Name || v.Format != want[i].Format || strings.Join(v.SetIn, " ") != strings.Join(want[i].SetIn, " ") {
			t.Errorf("variable %d: %+v, want %+v", i, v, want[i])
		}
	}
	if p := r.Problems[1]; p != "MY_API_KEY is named like a credential, set in ~/.zshrc:3 and ~/.config/fish/conf.d/secrets.fish:1." {
		t.Errorf("problem %q", p)
	}
	for _, s := range []string{"1Password", "op run -- <tool>", "devctl auth login"} {
		if !strings.Contains(fix(r), s) {
			t.Errorf("fix %q lacks %q", fix(r), s)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `{"name":"GITHUB_TOKEN","format":"GitHub token","setIn":[]}`) {
		t.Errorf("setIn is a list, empty when no startup file sets the variable: %s", b)
	}
	for _, secret := range []string{fakeGitHubToken, "notarealsecret123"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("a value is in the result: %s", b)
		}
	}
}

func TestEnvironmentClean(t *testing.T) {
	f := newFakeMachine(t, "darwin")
	f.env["HOME"] = f.checker.Home
	f.env["OP_ACCOUNT"] = "my.1password.com"
	r := f.checker.checkEnvironment(t.Context())
	if r.Status != StatusOK || r.Found != "none of 2 variables holds a credential" || r.Fix != nil {
		t.Errorf("%s: %s", r.Status, r.Found)
	}
}

func TestEnvironmentUnderOpRun(t *testing.T) {
	f := newFakeMachine(t, "darwin")
	f.parent = "op"
	f.env["GITHUB_TOKEN"] = fakeGitHubToken
	r := f.checker.checkEnvironment(t.Context())
	if r.Status != StatusSkipped || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "command devctl workstation check") {
		t.Errorf("%s: %s %q", r.Status, r.Found, r.Notes)
	}
}

func TestEnvironmentWindows(t *testing.T) {
	f := newFakeMachine(t, "windows")
	f.env["GITHUB_TOKEN"] = fakeGitHubToken
	r := f.checker.checkEnvironment(t.Context())
	if r.Status != StatusWarn || r.Problems[0] != "GITHUB_TOKEN holds a credential (GitHub token), set in your environment variables." || !strings.Contains(fix(r), "Environment Variables") {
		t.Errorf("%s: %q %q", r.Status, r.Problems, fix(r))
	}
}

func TestEnvironmentManifestRejectsABadPattern(t *testing.T) {
	doc := strings.Replace(string(embeddedManifest), `pattern: '^glpat-[A-Za-z0-9_-]{20,}$'`, `pattern: '^glpat-[('`, 1)
	if _, err := ParseManifest([]byte(doc)); err == nil || !strings.Contains(err.Error(), "environment.formats[GitLab token]") {
		t.Errorf("want an error naming the format, got %v", err)
	}
}

func TestEnvironmentManifestRejectsAnEmptyPattern(t *testing.T) {
	doc := strings.Replace(string(embeddedManifest), `pattern: '^glpat-[A-Za-z0-9_-]{20,}$'`, `pattern: ''`, 1)
	if _, err := ParseManifest([]byte(doc)); err == nil || !strings.Contains(err.Error(), "environment.formats[GitLab token]") {
		t.Errorf("want an error naming the format, got %v", err)
	}
}

// ~/.zshenv is read when ZDOTDIR moves zsh's other files, and fish's long
// flags are understood.
func TestEnvironmentSetIn(t *testing.T) {
	f := newFakeMachine(t, "darwin")
	zdot := filepath.Join(f.checker.Home, ".config", "zsh")
	f.env["ZDOTDIR"] = zdot
	writeFile(t, filepath.Join(f.checker.Home, ".zshenv"), "export ZDOTDIR=~/.config/zsh\nexport MY_API_KEY=x\n")
	writeFile(t, filepath.Join(zdot, ".zshrc"), "export MY_API_KEY=x\n")
	writeFile(t, filepath.Join(f.checker.Home, ".config", "fish", "config.fish"), "set --export --global MY_API_KEY x\nset --erase MY_API_KEY\nset -q MY_API_KEY\nset -ge MY_API_KEY\n")
	want := []string{"~/.zshenv:2", "~/.config/zsh/.zshrc:1", "~/.config/fish/config.fish:1"}
	if got := f.checker.setIn("MY_API_KEY"); !slices.Equal(got, want) {
		t.Errorf("setIn: %q, want %q", got, want)
	}
}

// A ZDOTDIR that is the home directory written another way reads
// ~/.zshenv once.
func TestEnvironmentSetInZdotdirIsHome(t *testing.T) {
	f := newFakeMachine(t, "linux")
	f.env["ZDOTDIR"] = f.checker.Home + "/"
	writeFile(t, filepath.Join(f.checker.Home, ".zshenv"), "export MY_API_KEY=x\n")
	if got := f.checker.setIn("MY_API_KEY"); !slices.Equal(got, []string{"~/.zshenv:1"}) {
		t.Errorf("setIn: %q", got)
	}
}
