package workstation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// fix is a result's fix as one text: its commands, one per line, then its
// text.
func fix(r Result) string {
	if r.Fix == nil {
		return ""
	}
	s := strings.Join(r.Fix.Commands, "\n")
	if r.Fix.Text != "" {
		s = strings.TrimPrefix(s+"\n"+r.Fix.Text, "\n")
	}
	return s
}

// output is what a fake tool prints.
type output struct {
	stdout, stderr string
	err            error
}

// fakeMachine is a Checker over temporary directories: tools are files in
// bin directories on PATH, their build information and output are given.
type fakeMachine struct {
	env       map[string]string
	t         *testing.T
	checker   *Checker
	buildInfo map[string]*buildinfo.BuildInfo
	outputs   map[string]output
	imports   map[string][]string
	ran       []string
	path      []string
	// parent is the name of the program that started devctl.
	parent string
}

func newFakeMachine(t *testing.T, goos string) *fakeMachine {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake PATH relies on executable bits")
	}
	m, err := DefaultManifest()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMachine{
		t:         t,
		env:       map[string]string{},
		buildInfo: map[string]*buildinfo.BuildInfo{},
		outputs:   map[string]output{},
		imports:   map[string][]string{},
	}
	f.checker = &Checker{
		Manifest: m,
		OS:       goos,
		Arch:     "arm64",
		Home:     t.TempDir(),
		Getenv: func(k string) string {
			if k == "PATH" {
				return strings.Join(f.path, string(os.PathListSeparator))
			}
			return f.env[k]
		},
		Run: func(_ context.Context, name string, args ...string) (string, string, error) {
			key := strings.TrimSpace(name + " " + strings.Join(args, " "))
			f.ran = append(f.ran, key)
			o, ok := f.outputs[key]
			if !ok {
				return "", "", fmt.Errorf("%s: not faked", key)
			}
			return o.stdout, o.stderr, o.err
		},
		ReadBuildInfo: func(path string) (*buildinfo.BuildInfo, error) {
			if bi, ok := f.buildInfo[path]; ok {
				return bi, nil
			}
			return nil, errors.New("not a Go executable")
		},
		ImportedLibraries: func(path string) ([]string, error) {
			if libs, ok := f.imports[path]; ok {
				return libs, nil
			}
			return nil, errors.New("not a Mach-O file")
		},
		HTTP: http.DefaultClient,
		Environ: func() []string {
			var kv []string
			for k, v := range f.env {
				kv = append(kv, k+"="+v)
			}
			sort.Strings(kv)
			return kv
		},
		ParentName: func(context.Context) string { return f.parent },
	}
	return f
}

// bin adds a directory to the end of PATH.
func (f *fakeMachine) bin() string {
	dir := f.t.TempDir()
	f.path = append(f.path, dir)
	return dir
}

// tool writes an executable at dir/name with content.
func (f *fakeMachine) tool(dir, name, content string) string {
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil { // #nosec G306 -- an executable fixture
		f.t.Fatal(err)
	}
	return path
}

// goTool writes a Go binary built with goVersion, main module version
// mainVersion, and optional settings.
func (f *fakeMachine) goTool(dir, name, goVersion, mainVersion string, settings ...debug.BuildSetting) string {
	path := f.tool(dir, name, "binary")
	f.buildInfo[path] = &buildinfo.BuildInfo{GoVersion: goVersion, Main: debug.Module{Version: mainVersion}, Settings: settings}
	return path
}

func (f *fakeMachine) out(stdout string, cmd ...string) {
	f.outputs[strings.Join(cmd, " ")] = output{stdout: stdout}
}

func (f *fakeMachine) stderr(stderr string, cmd ...string) {
	f.outputs[strings.Join(cmd, " ")] = output{stderr: stderr}
}

func onlyTool(f *fakeMachine, name string) Tool {
	for _, t := range f.checker.Manifest.GoBinaries.Tools {
		if t.Name == name {
			return t
		}
	}
	f.t.Fatalf("no tool %s in the manifest", name)
	return Tool{}
}

func TestDefaultManifestParses(t *testing.T) {
	m, err := DefaultManifest()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range m.GoBinaries.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"kubectl", "helm", "flux", "devctl", "opsctl", "tsh", "cilium", "hubble", "kubectl-gs", "muster", "mctl", "agentlab", "mcp-kubernetes", "marge", "konfigure", "platformctl", "mcp-prometheus", "mcp-capi", "op", "gh"} {
		if !names[want] {
			t.Errorf("manifest lacks %s", want)
		}
	}
}

func TestParseManifestRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown field": "bogus: 1\n",
		"bad version":   string(embeddedManifest) + "\n" + "# end\n",
	} {
		t.Run(name, func(t *testing.T) {
			if name == "bad version" {
				doc = strings.Replace(doc, `minGoVersion: "1.24"`, `minGoVersion: "soon"`, 1)
			}
			if _, err := ParseManifest([]byte(doc)); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestVersions(t *testing.T) {
	for _, tc := range []struct {
		found, minimum string
		want           bool
	}{
		{"go1.24.0", "1.24", true},
		{"go1.23.6", "1.24", false},
		{"devel go1.25-abcdef", "1.24", true},
		{"OpenSSH_10.6p2, OpenSSL 4.1.1", "10.6", true},
		{"OpenSSH_9.9p1, LibreSSL 3.3.6", "10.6", false},
		{"OpenSSL 3.5.10 1 Dec 2026", "3.5", true},
		{"10.0.3 (build 6610)", "10.0.3", true},
		{"v2.5.1", "2.7.0", false},
		{"(devel)", "1.0", false},
	} {
		if got := atLeast(tc.found, tc.minimum); got != tc.want {
			t.Errorf("atLeast(%q, %q) = %v, want %v", tc.found, tc.minimum, got, tc.want)
		}
	}
}

func TestGoBinary(t *testing.T) {
	t.Run("not on PATH", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if r.Status != StatusSkipped || r.ID != "go-binary/helm" {
			t.Errorf("got %s %s", r.ID, r.Status)
		}
	})

	t.Run("new enough", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		f.goTool(f.bin(), "helm", "go1.27.4", "v4.3.2")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if r.Status != StatusOK || fix(r) != "" || !r.Copies[0].HybridKex || r.Copies[0].Version != "4.3.2" {
			t.Errorf("got %+v", r)
		}
	})

	t.Run("old Go fails with the install command", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		path := f.goTool(f.bin(), "helm", "go1.23.6", "")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		// The copy is no Homebrew one: the update leaves it shadowing.
		if r.Status != StatusFail || fix(r) != "brew install helm\nrm "+path || r.Path != path {
			t.Errorf("got %s fix %q", r.Status, fix(r))
		}
	})

	t.Run("windows install command", func(t *testing.T) {
		f := newFakeMachine(t, "windows")
		f.goTool(f.bin(), "helm", "go1.22.0", "")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if !strings.HasPrefix(fix(r), "winget install --id Helm.Helm\n") {
			t.Errorf("fix %q", fix(r))
		}
	})

	t.Run("no install command for the OS points to the docs", func(t *testing.T) {
		f := newFakeMachine(t, "windows")
		f.goTool(f.bin(), "cilium", "go1.22.0", "")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "cilium"))
		if !strings.HasPrefix(fix(r), "see https://") {
			t.Errorf("fix %q", fix(r))
		}
	})

	t.Run("go line before 1.24 turns ML-KEM off", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		f.goTool(f.bin(), "helm", "go1.25.1", "", debug.BuildSetting{Key: "DefaultGODEBUG", Value: "asynctimerchan=1,tlsmlkem=0,x509keypairleaf=0"})
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if r.Status != StatusFail || !strings.Contains(r.Problems[0], "tlsmlkem=0") {
			t.Errorf("got %s %q", r.Status, r.Problems)
		}
	})

	t.Run("stale copy shadows a newer one", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		stale := f.goTool(f.bin(), "flux", "go1.23.6", "v2.5.1")
		newer := f.goTool(f.bin(), "flux", "go1.27.1", "v2.8.0")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "flux"))
		if r.Status != StatusFail || fix(r) != "rm "+stale {
			t.Errorf("got %s fix %q", r.Status, fix(r))
		}
		if len(r.Copies) != 2 || r.Copies[0].Shadowed || !r.Copies[1].Shadowed || r.Copies[1].Path != newer {
			t.Errorf("copies %+v", r.Copies)
		}
		if !strings.Contains(r.Found, "1 more on PATH") {
			t.Errorf("found %q", r.Found)
		}
	})

	t.Run("shadowed older copy warns", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		f.goTool(f.bin(), "helm", "go1.27.1", "")
		old := f.goTool(f.bin(), "helm", "go1.21.0", "")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if r.Status != StatusWarn || !strings.Contains(r.Problems[0], old) || fix(r) != "rm "+old {
			t.Errorf("got %s %q fix %q", r.Status, r.Problems, fix(r))
		}
	})

	t.Run("a directory twice on PATH counts once", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		dir := f.bin()
		f.goTool(dir, "helm", "go1.27.1", "")
		f.path = append(f.path, dir)
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if len(r.Copies) != 1 {
			t.Errorf("copies %+v", r.Copies)
		}
	})

	t.Run("not a Go binary warns and suggests no removal", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		f.tool(f.bin(), "helm", "\x7fELF")
		f.goTool(f.bin(), "helm", "go1.27.1", "")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if r.Status != StatusWarn || strings.Contains(fix(r), "rm ") || !strings.Contains(r.Found, "not a Go binary") {
			t.Errorf("got %s fix %q found %q", r.Status, fix(r), r.Found)
		}
	})

	t.Run("a version manager's shim gets no install", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		f.tool(f.bin(), "helm", "#!/bin/sh\nexec mise x -- helm \"$@\"\n")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
		if r.Status != StatusWarn || !r.Copies[0].Script || r.Found != r.Path+": a script" || len(r.Fix.Commands) != 0 || !strings.Contains(r.Fix.Text, "version manager") {
			t.Errorf("got %s found %q fix %+v", r.Status, r.Found, r.Fix)
		}
	})

	t.Run("an older shadowed flux is not taken for a newer one", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		first := f.goTool(f.bin(), "flux", "go1.24.6", "(devel)")
		f.out("flux version 2.6.0\n", first, "--version")
		second := f.goTool(f.bin(), "flux", "go1.24.6", "(devel)")
		f.out("flux version 2.5.1\n", second, "--version")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "flux"))
		if !strings.HasPrefix(fix(r), "brew install fluxcd/tap/flux\n") || r.Copies[1].Version != "2.5.1" {
			t.Errorf("fix %q copies %+v", fix(r), r.Copies)
		}
	})

	t.Run("a newer shadowed flux runs once the first is removed", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		first := f.goTool(f.bin(), "flux", "go1.24.6", "(devel)")
		f.out("flux version 2.6.0\n", first, "--version")
		second := f.goTool(f.bin(), "flux", "go1.24.6", "(devel)")
		f.out("flux version 2.7.3\n", second, "--version")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "flux"))
		if fix(r) != "rm "+first {
			t.Errorf("fix %q", fix(r))
		}
	})

	t.Run("minimum version read from the tool's output", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		path := f.goTool(f.bin(), "flux", "go1.24.6", "(devel)")
		f.out("flux version 2.6.4\n", path, "--version")
		r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "flux"))
		if r.Status != StatusWarn || r.Copies[0].Version != "2.6.4" || !strings.HasPrefix(fix(r), "brew install fluxcd/tap/flux\n") {
			t.Errorf("got %s version %q fix %q", r.Status, r.Copies[0].Version, fix(r))
		}
	})
}

func TestOpenSSH(t *testing.T) {
	config := "user git\nkexalgorithms mlkem768x25519-sha256,sntrup761x25519-sha512,curve25519-sha256\n"
	kex := "curve25519-sha256\nsntrup761x25519-sha512\nmlkem768x25519-sha256\n"
	for _, tc := range []struct {
		name               string
		banner, kex, gconf string
		want               map[string]Status
		fix                string
	}{
		{"current", "OpenSSH_10.6p2, OpenSSL 3.5.0", kex, config, map[string]Status{KindOpenSSH: StatusOK, KindSSHKex: StatusOK}, ""},
		{"old", "OpenSSH_9.6p1, LibreSSL 3.3.6", "curve25519-sha256\n", config, map[string]Status{KindOpenSSH: StatusFail, KindSSHKex: StatusFail}, "brew install openssh"},
		{"config drops the kex", "OpenSSH_10.6p2", kex, "kexalgorithms curve25519-sha256\n", map[string]Status{KindOpenSSH: StatusOK, KindSSHKex: StatusFail}, "KexAlgorithms"},
		{"no version", "ssh wrapper", kex, config, map[string]Status{KindOpenSSH: StatusFail, KindSSHKex: StatusOK}, "brew install openssh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeMachine(t, "darwin")
			ssh := f.tool(f.bin(), "ssh", "")
			f.stderr(tc.banner+"\n", ssh, "-V")
			f.out(tc.kex, ssh, "-Q", "kex")
			f.out(tc.gconf, ssh, "-G", "github.com")
			for _, r := range f.checker.checkOpenSSH(t.Context()) {
				if r.Status != tc.want[r.ID] {
					t.Errorf("%s: %s, want %s (%s)", r.ID, r.Status, tc.want[r.ID], r.Found)
				}
				if r.Status == StatusFail && !strings.Contains(fix(r), tc.fix) {
					t.Errorf("%s: fix %q lacks %q", r.ID, fix(r), tc.fix)
				}
				for _, p := range r.Problems {
					if strings.Contains(p, "OpenSSH  ") {
						t.Errorf("%s: problem without a version: %q", r.ID, p)
					}
				}
			}
		})
	}
}

func TestTLS(t *testing.T) {
	t.Run("LibreSSL openssl fails", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		openssl := f.tool(f.bin(), "openssl", "")
		f.out("LibreSSL 3.3.6\n", openssl, "version")
		r := f.checker.checkOpenSSL(t.Context())
		if r.Status != StatusFail || !strings.Contains(fix(r), "openssl@3") {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("the PATH line goes to the user's shell's profile, once", func(t *testing.T) {
		for _, tc := range []struct{ goos, shell, want string }{
			{"darwin", "/bin/zsh", `brew install openssl@3` + "\n" + `grep -qsF '$(brew --prefix openssl@3)/bin' ~/.zshrc || echo 'export PATH="$(brew --prefix openssl@3)/bin:$PATH"' >> ~/.zshrc` + "\nThen open a new shell."},
			{"darwin", "/bin/bash", "~/.bash_profile"},
			{"linux", "/usr/bin/bash", "~/.bashrc"},
			{"linux", "/usr/bin/fish", "brew install openssl@3\nfish_add_path $(brew --prefix openssl@3)/bin"},
			{"linux", "", "brew install openssl@3\nThen put $(brew --prefix openssl@3)/bin first on PATH in your shell's profile, and open a new shell."},
			{"windows", "", "winget install --id ShiningLight.OpenSSL.Light"},
		} {
			f := newFakeMachine(t, tc.goos)
			f.env["SHELL"] = tc.shell
			openssl := f.tool(f.bin(), "openssl", "")
			f.out("LibreSSL 3.3.6\n", openssl, "version")
			if r := f.checker.checkOpenSSL(t.Context()); !strings.Contains(fix(r), tc.want) {
				t.Errorf("%s %s: fix %q lacks %q", tc.goos, tc.shell, fix(r), tc.want)
			}
		}
	})
	t.Run("OpenSSL 3.5 passes", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		openssl := f.tool(f.bin(), "openssl", "")
		f.out("OpenSSL 3.5.10 1 Dec 2026 (Library: OpenSSL 3.5.10 1 Dec 2026)\n", openssl, "version")
		if r := f.checker.checkOpenSSL(t.Context()); r.Status != StatusOK || r.Found != openssl+": OpenSSL 3.5.10" {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("the library is judged when it differs", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		openssl := f.tool(f.bin(), "openssl", "")
		f.out("OpenSSL 3.5.1 1 Jul 2025 (Library: OpenSSL 3.0.13 30 Jan 2024)\n", openssl, "version")
		if r := f.checker.checkOpenSSL(t.Context()); r.Status != StatusFail || r.Found != openssl+": OpenSSL 3.5.1, library OpenSSL 3.0.13" || !strings.Contains(r.Problems[0], "OpenSSL 3.0.13") {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("curl's default backend", func(t *testing.T) {
		for line, want := range map[string]string{
			"curl 8.7.1 (x86_64-apple-darwin26.0) libcurl/8.7.1 (SecureTransport) LibreSSL/3.3.6 zlib/1.2.12": "LibreSSL/3.3.6",
			"curl 8.17.0 (aarch64-apple-darwin25) libcurl/8.17.0 OpenSSL/3.6.0 zlib/1.2.12 brotli/1.1.0":      "OpenSSL/3.6.0",
			"curl 8.13.0 (Windows) libcurl/8.13.0 Schannel zlib/1.3.1 WinIDN":                                 "Schannel",
		} {
			if got := curlTLSLibrary(line); got != want {
				t.Errorf("curlTLSLibrary(%q) = %q, want %q", line, got, want)
			}
		}
	})
	// gitWithSystemCurl is a macOS git whose HTTPS helper links the system
	// libcurl, and the command that asks it how it rewrites GitHub's URLs.
	gitWithSystemCurl := func(t *testing.T) (*fakeMachine, []string) {
		f := newFakeMachine(t, "darwin")
		git := f.tool(f.bin(), "git", "")
		f.out("/opt/git-core\n", git, "--exec-path")
		f.imports["/opt/git-core/git-remote-https"] = []string{"/usr/lib/libz.1.dylib", "/usr/lib/libcurl.4.dylib"}
		return f, []string{git, "-C", "/", "ls-remote", "--get-url", "https://github.com/example/example"}
	}
	t.Run("git links the system libcurl and doesn't rewrite GitHub", func(t *testing.T) {
		f, probe := gitWithSystemCurl(t)
		f.out("https://github.com/example/example\n", probe...)
		r := f.checker.checkGitHTTPS(t.Context())
		if r.Status != StatusWarn || !strings.Contains(fix(r), "insteadOf") || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "for all of https://github.com/") {
			t.Errorf("got %+v", r)
		}
		if !slices.Contains(f.ran, strings.Join(probe, " ")) {
			t.Errorf("ran %q, want the probe %q", f.ran, strings.Join(probe, " "))
		}
	})
	t.Run("git links the system libcurl and the probe fails", func(t *testing.T) {
		f, probe := gitWithSystemCurl(t)
		f.outputs[strings.Join(probe, " ")] = output{stderr: "fatal: unable to access '/': Operation not permitted\n", err: errors.New("exit status 128")}
		r := f.checker.checkGitHTTPS(t.Context())
		if r.Status != StatusWarn || !strings.Contains(fix(r), "insteadOf") || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "unknown: exit status 128: fatal: unable to access") {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("git's error quotes a rule with a token, so it's left out", func(t *testing.T) {
		f, probe := gitWithSystemCurl(t)
		f.outputs[strings.Join(probe, " ")] = output{stderr: "fatal: bad config variable 'url.https://x-access-token:ghp_secret@github.com/.insteadof' in file '/home/u/.gitconfig' at line 3\n", err: errors.New("exit status 128")} //nolint:gosec // a fake token, to check that it's redacted
		r := f.checker.checkGitHTTPS(t.Context())
		if r.Status != StatusWarn || len(r.Notes) != 1 || r.Notes[0] != "Whether git rewrites GitHub's HTTPS URLs is unknown: exit status 128." {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("git links the system libcurl and the probe prints nothing", func(t *testing.T) {
		f, probe := gitWithSystemCurl(t)
		f.out("\n", probe...)
		r := f.checker.checkGitHTTPS(t.Context())
		if r.Status != StatusWarn || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "printed no URL") {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("git rewrites GitHub's URL to one with a token", func(t *testing.T) {
		f, probe := gitWithSystemCurl(t)
		f.out("https://x-access-token:ghp_secret@github.com/example/example\n", probe...)
		r := f.checker.checkGitHTTPS(t.Context())
		if r.Status != StatusWarn || len(r.Notes) != 1 || strings.Contains(r.Notes[0], "ghp_secret") || strings.Contains(r.Notes[0], "x-access-token") || !strings.Contains(r.Notes[0], "https://***@github.com/example/example") {
			t.Errorf("got %+v", r)
		}
		// The suggested rule changes nothing while a rule for exactly
		// https://github.com/ comes first; one for a shorter prefix can stay.
		if !strings.Contains(fix(r), "insteadOf") || !strings.Contains(fix(r), "Before you run the command: if a url.<base>.insteadOf rule for exactly https://github.com/ is set, remove it first") || !strings.Contains(fix(r), "git prefers the longest match") || !strings.Contains(fix(r), "--show-origin") {
			t.Errorf("fix %q", fix(r))
		}
	})
	for rewritten, want := range map[string]Status{
		"git@github.com:example/example\n":             StatusOK,
		"github.com:example/example\n":                 StatusOK,
		"ssh://git@github.com/example/example\n":       StatusOK,
		"git+ssh://git@github.com/example/example\n":   StatusOK,
		"https://mirror.example.com/example/example\n": StatusWarn,
		"http://github.com/example/example\n":          StatusWarn,
		"git://github.com/example/example\n":           StatusWarn,
		"file:///srv/mirror/example/example\n":         StatusWarn,
		"/srv/mirror/example/example\n":                StatusWarn,
		"SSH://git@github.com/example/example\n":       StatusWarn,
		"ssh::github.com/example/example\n":            StatusWarn,
	} {
		t.Run("git rewrites GitHub's URL to "+strings.TrimSpace(rewritten), func(t *testing.T) {
			f, probe := gitWithSystemCurl(t)
			f.out(rewritten, probe...)
			r := f.checker.checkGitHTTPS(t.Context())
			if r.Status != want {
				t.Errorf("status %s, want %s: %+v", r.Status, want, r)
			}
			// ok names the rewrite and that other hosts still use
			// LibreSSL; warn names the rewrite that isn't SSH.
			if len(r.Notes) == 0 || !strings.Contains(r.Notes[0], strings.TrimSpace(rewritten)) {
				t.Errorf("notes %q don't name %q", r.Notes, strings.TrimSpace(rewritten))
			}
			if want == StatusOK && (r.Fix != nil || len(r.Notes) != 2) {
				t.Errorf("got %+v", r)
			}
		})
	}
	t.Run("git is only checked on macOS", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		if r := f.checker.checkGitHTTPS(t.Context()); r.Status != StatusSkipped {
			t.Errorf("got %+v", r)
		}
	})
}

func TestTeleport(t *testing.T) {
	autoUpdate := false
	toolsVersion := "18.11.14"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/webapi/ping" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"server_version":"18.11.13","auto_update":{"tools_version":%q,"tools_auto_update":%t}}`, toolsVersion, autoUpdate)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		goos, client string
		autoUpdate   bool
		want         Status
		fix          string
	}{
		{"darwin", "18.6.1", false, StatusFail, "curl -fsSLO https://cdn.teleport.dev/teleport-18.11.14.pkg\nsudo installer -pkg teleport-18.11.14.pkg -target /\nrm teleport-18.11.14.pkg"},
		{"linux", "18.6.1", false, StatusFail, "curl -fsSL https://cdn.teleport.dev/install.sh | bash -s 18.11.14"},
		{"windows", "18.6.1", false, StatusFail, "download https://cdn.teleport.dev/teleport-v18.11.14-windows-amd64-bin.zip and put its tsh.exe first on PATH"},
		{"darwin", "18.6.1", true, StatusFail, "tsh update"},
		{"darwin", "18.11.2", false, StatusOK, ""},
		{"darwin", "19.0.0", true, StatusWarn, "tsh update"},
	} {
		t.Run(fmt.Sprintf("%s %s auto-update %t", tc.goos, tc.client, tc.autoUpdate), func(t *testing.T) {
			autoUpdate = tc.autoUpdate
			f := newFakeMachine(t, tc.goos)
			f.checker.Manifest.Teleport.PingURL = srv.URL + "/webapi/ping"
			tsh := f.tool(f.bin(), "tsh", "")
			f.out(`{"version":"`+tc.client+`","gitref":"v`+tc.client+`","runtime":"go1.24.11"}`, tsh, "version", "--client", "--format=json")
			r := f.checker.checkTeleport(t.Context())
			if r.Status != tc.want || fix(r) != tc.fix {
				t.Errorf("got %s fix %q, want %s fix %q", r.Status, fix(r), tc.want, tc.fix)
			}
			if !tc.autoUpdate && tc.want != StatusOK && !strings.Contains(strings.Join(r.Notes, " "), "tsh update changes nothing") {
				t.Errorf("notes %q", r.Notes)
			}
		})
	}

	t.Run("tsh is held to the client version the cluster names", func(t *testing.T) {
		toolsVersion = "18.10.2"
		defer func() { toolsVersion = "18.11.14" }()
		f := newFakeMachine(t, "linux")
		f.checker.Manifest.Teleport.PingURL = srv.URL + "/webapi/ping"
		tsh := f.tool(f.bin(), "tsh", "")
		f.out(`{"version":"18.10.2"}`, tsh, "version", "--client", "--format=json")
		r := f.checker.checkTeleport(t.Context())
		if r.Status != StatusOK || !strings.HasSuffix(r.Found, "cluster 18.11.13, client version 18.10.2") {
			t.Errorf("got %s found %q", r.Status, r.Found)
		}
	})

	t.Run("unreachable cluster warns", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		f.checker.Manifest.Teleport.PingURL = srv.URL + "/missing"
		tsh := f.tool(f.bin(), "tsh", "")
		f.out("Teleport v18.6.1 git:v18.6.1-0-g05b9362 go1.24.11\n", tsh, "version")
		r := f.checker.checkTeleport(t.Context())
		if r.Status != StatusWarn || !strings.Contains(r.Found, "18.6.1") {
			t.Errorf("got %+v", r)
		}
	})
}

func TestTunnelblick(t *testing.T) {
	newApp := func(t *testing.T, f *fakeMachine, version, defaultBuild string) {
		t.Helper()
		app := filepath.Join(t.TempDir(), "Tunnelblick.app")
		openvpn := filepath.Join(app, "Contents", "Resources", "openvpn")
		if err := os.MkdirAll(openvpn, 0o750); err != nil {
			t.Fatal(err)
		}
		plist := filepath.Join(app, "Contents", "Info.plist")
		if err := os.WriteFile(plist, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(defaultBuild+"/openvpn", filepath.Join(openvpn, "default")); err != nil {
			t.Fatal(err)
		}
		f.checker.Manifest.VPN.Tunnelblick.App = app
		f.out(version+"\n", "/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", plist)
	}
	prefs := func(entries ...string) string {
		return `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>SUFeedURL</key><array><string>ignored</string></array>
` + strings.Join(entries, "\n") + `
<key>lastLaunchTime</key><date>2026-12-01T10:00:00Z</date>
</dict></plist>`
	}

	t.Run("current", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		newApp(t, f, "10.0.3 (build 6610)", "openvpn-2.7.9-openssl-3.5.9")
		f.out(prefs(`<key>gs-openvpnVersion</key><string></string>`), "/usr/bin/defaults", "export", "net.tunnelblick.tunnelblick", "-")
		if r := f.checker.checkVPN(t.Context()); r.Status != StatusOK {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("old Tunnelblick and default build", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		newApp(t, f, "4.0.1 (build 5971)", "openvpn-2.6.12-openssl-3.0.15")
		r := f.checker.checkVPN(t.Context())
		if r.Status != StatusFail || fix(r) != "brew upgrade --cask tunnelblick" || len(r.Problems) != 2 {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("a connection pins an old build", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		newApp(t, f, "10.0.3", "openvpn-2.7.9-openssl-3.5.9")
		f.out(prefs(`<key>gs-vpn-openvpnVersion</key><string>2.6.23-openssl-1.1.1w</string>`), "/usr/bin/defaults", "export", "net.tunnelblick.tunnelblick", "-")
		r := f.checker.checkVPN(t.Context())
		if r.Status != StatusFail || !strings.Contains(r.Problems[0], `"gs-vpn"`) || !strings.Contains(fix(r), "OpenVPN version") {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("not installed", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		f.checker.Manifest.VPN.Tunnelblick.App = filepath.Join(t.TempDir(), "Tunnelblick.app")
		if r := f.checker.checkVPN(t.Context()); r.Status != StatusSkipped {
			t.Errorf("got %+v", r)
		}
	})
}

func TestOpenVPN(t *testing.T) {
	for library, want := range map[string]Status{
		"OpenSSL 3.0.13 30 Jan 2024, LZO 2.10": StatusFail,
		"OpenSSL 3.5.1 1 Jul 2025, LZO 2.10":   StatusOK,
	} {
		f := newFakeMachine(t, "linux")
		openvpn := f.tool(f.bin(), "openvpn", "")
		f.out("OpenVPN 2.6.12 x86_64-pc-linux-gnu [SSL (OpenSSL)] [LZO] [LZ4]\nlibrary versions: "+library+"\n", openvpn, "--version")
		if r := f.checker.checkVPN(t.Context()); r.Status != want {
			t.Errorf("%s: got %s (%s)", library, r.Status, r.Found)
		}
	}
	f := newFakeMachine(t, "windows")
	if r := f.checker.checkVPN(t.Context()); r.Status != StatusSkipped {
		t.Errorf("windows: got %s", r.Status)
	}
}

func TestCloudCLI(t *testing.T) {
	t.Run("az wrapper script", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		python := "/opt/homebrew/Cellar/azure-cli/2.80.0/libexec/bin/python"
		f.tool(f.bin(), "az", "#!/usr/bin/env bash\n\""+python+"\" -Im azure.cli \"$@\"\n")
		f.out("OpenSSL 3.0.15 3 Sep 2024\n", python, "-I", "-c", "import ssl; print(ssl.OPENSSL_VERSION)")
		r := f.checker.checkCloudCLI(t.Context(), f.checker.Manifest.CloudCLIs.Tools[1])
		if r.ID != "cloud-cli/az" || r.Status != StatusFail || fix(r) != "brew upgrade azure-cli" {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("aws shebang", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		python := "/opt/homebrew/Cellar/awscli/2.43.2/libexec/bin/python"
		f.tool(f.bin(), "aws", "#!"+python+"\nimport awscli\n")
		f.out("OpenSSL 3.6.0 1 Oct 2025\n", python, "-I", "-c", "import ssl; print(ssl.OPENSSL_VERSION)")
		if r := f.checker.checkCloudCLI(t.Context(), f.checker.Manifest.CloudCLIs.Tools[0]); r.Status != StatusOK {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("bundled binary is skipped", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		f.tool(f.bin(), "aws", "\x7fELF\x00\x00binary")
		if r := f.checker.checkCloudCLI(t.Context(), f.checker.Manifest.CloudCLIs.Tools[0]); r.Status != StatusSkipped {
			t.Errorf("got %+v", r)
		}
	})
}

// sshFixture is a home with SSH keys, an agent, and a GitHub account
// serving the public keys of the login "me".
type sshFixture struct {
	f                         *fakeMachine
	ed, rsa                   ssh.PublicKey
	gitHubAuth, gitHubSigning []string
}

func newSSHFixture(t *testing.T) *sshFixture {
	t.Helper()
	x := &sshFixture{f: newFakeMachine(t, "linux")}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if x.ed, err = ssh.NewPublicKey(edPub); err != nil {
		t.Fatal(err)
	}
	if x.rsa, err = ssh.NewPublicKey(&rsaKey.PublicKey); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(x.f.checker.Home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	x.write(t, "id_rsa.pub", authorized(x.rsa)+" me@laptop")
	x.write(t, "broken.pub", "not a key")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var keys []string
		switch r.URL.Path {
		case "/users/me/keys":
			keys = x.gitHubAuth
		case "/users/me/ssh_signing_keys":
			keys = x.gitHubSigning
		default:
			http.NotFound(w, r)
			return
		}
		var body []map[string]any
		for i, k := range keys {
			body = append(body, map[string]any{"id": 100 + i, "key": strings.TrimSpace(k)})
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	x.f.checker.GitHubAPIURL = srv.URL
	x.f.checker.GitHubLogin = func(context.Context) (string, string, error) { return "me", "", nil }
	return x
}

func (x *sshFixture) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(x.f.checker.Home, ".ssh", name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ssh puts an ssh that knows keyTypes and an ssh-add with agent on PATH.
func (x *sshFixture) ssh(agent string, keyTypes ...string) {
	dir := x.f.bin()
	x.f.out(strings.Join(keyTypes, "\n"), x.f.tool(dir, "ssh", ""), "-Q", "key")
	x.f.out(agent, x.f.tool(dir, "ssh-add", ""), "-L")
}

func authorized(pub ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

func TestSSHKeys(t *testing.T) {
	t.Run("a GitHub key is replaced with Ed25519", func(t *testing.T) {
		x := newSSHFixture(t)
		x.gitHubAuth = []string{authorized(x.rsa)}
		x.ssh(authorized(x.rsa)+" /home/me/.ssh/id_rsa\n", "ssh-ed25519", "ssh-mldsa44-ed25519")
		r := x.f.checker.checkSSHKeys(t.Context())
		if r.Status != StatusWarn || len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "~/.ssh/id_rsa.pub: an RSA key of 2048 bits, used to sign in to GitHub") {
			t.Fatalf("got %s %q", r.Status, r.Problems)
		}
		want := "ssh-keygen -t ed25519 -f ~/.ssh/id_ed25519\ngh auth refresh -h github.com -s admin:public_key\ngh ssh-key add ~/.ssh/id_ed25519.pub\ngh ssh-key delete 100\nThe gh commands act on the GitHub account gh is signed in to, which must be me."
		if fix(r) != want {
			t.Errorf("fix %q, want %q", fix(r), want)
		}
		for _, k := range r.Keys {
			if k.GitHub != GitHubAuthentication || !k.Weak {
				t.Errorf("key %+v", k)
			}
		}
	})

	t.Run("an existing Ed25519 key registered for signing is reused", func(t *testing.T) {
		x := newSSHFixture(t)
		x.write(t, "id_ed25519.pub", authorized(x.ed))
		x.gitHubSigning = []string{authorized(x.rsa), authorized(x.ed)}
		x.ssh("")
		r := x.f.checker.checkSSHKeys(t.Context())
		want := "git config --global user.signingkey ~/.ssh/id_ed25519.pub\nThen delete the old signing key at https://github.com/settings/keys."
		if fix(r) != want || !strings.Contains(r.Problems[0], "used to sign commits") {
			t.Errorf("fix %q, problems %q", fix(r), r.Problems)
		}
	})

	t.Run("a key without its .pub is not made again", func(t *testing.T) {
		x := newSSHFixture(t)
		x.write(t, "id_ed25519", "private")
		x.gitHubAuth = []string{authorized(x.rsa)}
		x.gitHubSigning = []string{authorized(x.rsa)}
		x.ssh("")
		r := x.f.checker.checkSSHKeys(t.Context())
		want := "ssh-keygen -y -f ~/.ssh/id_ed25519 > ~/.ssh/id_ed25519.pub\ngh auth refresh -h github.com -s admin:public_key -s admin:ssh_signing_key\ngh ssh-key add ~/.ssh/id_ed25519.pub\ngh ssh-key add ~/.ssh/id_ed25519.pub --type signing\n"
		if !strings.HasPrefix(fix(r), want) || strings.Contains(fix(r), "ssh-keygen -t") {
			t.Errorf("fix %q", fix(r))
		}
	})

	t.Run("a key not on GitHub is replaced with a hybrid key", func(t *testing.T) {
		x := newSSHFixture(t)
		x.ssh("", "ssh-ed25519", "ssh-mldsa44-ed25519")
		r := x.f.checker.checkSSHKeys(t.Context())
		if !strings.Contains(r.Problems[0], "not registered on GitHub") || !strings.HasPrefix(fix(r), "ssh-keygen -t mldsa44-ed25519 -f ~/.ssh/id_mldsa44_ed25519\nAuthorize") {
			t.Errorf("problems %q, fix %q", r.Problems, fix(r))
		}
	})

	t.Run("an ssh without hybrid keys makes Ed25519", func(t *testing.T) {
		x := newSSHFixture(t)
		x.ssh("", "ssh-ed25519")
		r := x.f.checker.checkSSHKeys(t.Context())
		if !strings.HasPrefix(fix(r), "ssh-keygen -t ed25519 -f ~/.ssh/id_ed25519\nThis ssh can't make post-quantum keys") {
			t.Errorf("fix %q", fix(r))
		}
	})

	t.Run("an unreadable GitHub account names both replacements", func(t *testing.T) {
		x := newSSHFixture(t)
		x.f.checker.GitHubLogin = func(context.Context) (string, string, error) { return "", "", errors.New("no GitHub login") }
		x.ssh("", "ssh-mldsa44-ed25519")
		r := x.f.checker.checkSSHKeys(t.Context())
		if !strings.Contains(r.Problems[0], "or with an Ed25519 key if you use it for GitHub") || !strings.Contains(r.Notes[0], "no GitHub login") || !strings.Contains(fix(r), "For a key you use with GitHub") {
			t.Errorf("problems %q, notes %q, fix %q", r.Problems, r.Notes, fix(r))
		}
	})

	t.Run("a key certified in the agent is not flagged", func(t *testing.T) {
		x := newSSHFixture(t)
		if err := os.Remove(filepath.Join(x.f.checker.Home, ".ssh", "id_rsa.pub")); err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(make([]byte, 32)))
		if err != nil {
			t.Fatal(err)
		}
		cert := &ssh.Certificate{Key: x.rsa, CertType: ssh.UserCert, ValidPrincipals: []string{"me"}}
		if err := cert.SignCert(rand.Reader, signer); err != nil {
			t.Fatal(err)
		}
		comment := " teleport:teleport.example.com:me"
		x.ssh(authorized(cert)+comment+"\n"+authorized(x.rsa)+comment+"\n", "ssh-mldsa44-ed25519")
		x.f.checker.GitHubLogin = func(context.Context) (string, string, error) {
			t.Error("GitHub is read only for a weak key")
			return "", "", errors.New("unexpected")
		}
		r := x.f.checker.checkSSHKeys(t.Context())
		if r.Status != StatusOK || r.Fix != nil || len(r.Keys) != 2 {
			t.Fatalf("got %s %q %+v", r.Status, r.Problems, r.Keys)
		}
		for _, k := range r.Keys {
			if !k.Certified || k.Comment != "teleport:teleport.example.com:me" || k.Fingerprint != ssh.FingerprintSHA256(x.rsa) {
				t.Errorf("key %+v", k)
			}
		}
	})
}

func TestPlistStrings(t *testing.T) {
	got, err := plistStrings([]byte(`<?xml version="1.0"?><plist version="1.0"><dict>
<key>a-openvpnVersion</key><string>2.6.23-openssl-3.5.9</string>
<key>nested</key><dict><key>inner</key><string>no</string></dict>
<key>flag</key><true/>
<key>b</key><string>yes</string>
</dict></plist>`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["a-openvpnVersion"] != "2.6.23-openssl-3.5.9" || got["b"] != "yes" {
		t.Errorf("got %v", got)
	}
}

func TestCheckAndRender(t *testing.T) {
	f := newFakeMachine(t, "linux")
	f.goTool(f.bin(), "helm", "go1.23.0", "")
	results := f.checker.Check(t.Context())

	ids := map[string]bool{}
	for _, r := range results {
		if ids[r.ID] {
			t.Errorf("duplicate id %s", r.ID)
		}
		ids[r.ID] = true
		if (r.Status == StatusFail || r.Status == StatusWarn) && r.Fix == nil && r.Kind != KindTeleport {
			t.Errorf("%s: %s without a fix", r.ID, r.Status)
		}
		if r.Notes == nil || r.Problems == nil {
			t.Errorf("%s: notes and problems must be lists", r.ID)
		}
		if r.Title == "" {
			t.Errorf("%s: no title", r.ID)
		}
	}
	s := Summarize(results)
	if s.Fail != 1 || s.OK+s.Warn+s.Fail+s.Skipped != len(results) {
		t.Errorf("summary %+v", s)
	}

	var b bytes.Buffer
	if err := RenderTable(&b, results, false); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.HasPrefix(out, "\nFAIL  helm\n\n  Path ") || !strings.HasSuffix(out, "\n\n2 checks are OK, 29 were skipped. Use --verbose for more details.\n") {
		t.Errorf("each block starts with an empty line:\n%q", out)
	}
	for _, want := range []string{"  - Built with go1.23.0", "  Fix:\n\n    brew install helm\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("a buffer is not a terminal: no colour")
	}
	if strings.Contains(out, "openssh") || strings.Contains(out, "skipped\n") {
		t.Errorf("skipped checks are only counted:\n%s", out)
	}
}

func TestQuote(t *testing.T) {
	for _, tc := range []struct {
		quote    func(string) string
		in, want string
	}{
		{posixQuote, "/usr/local/bin/flux", "/usr/local/bin/flux"},
		{posixQuote, "/home/o'brien/bin/helm", `'/home/o'\''brien/bin/helm'`},
		{posixQuote, `/tmp/a\b`, `'/tmp/a\b'`},
		{posixQuote, "/Users/me/My Tools/helm", "'/Users/me/My Tools/helm'"},
		{powerShellQuote, `C:\Users\me\go\bin\helm.exe`, `C:\Users\me\go\bin\helm.exe`},
		{powerShellQuote, `C:\Users\O'Brien\go\bin\helm.exe`, `'C:\Users\O''Brien\go\bin\helm.exe'`},
	} {
		if got := tc.quote(tc.in); got != tc.want {
			t.Errorf("quote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHomebrewCopyIsUpdatedInPlace(t *testing.T) {
	f := newFakeMachine(t, "darwin")
	cellar := filepath.Join(t.TempDir(), "Cellar", "helm", "3.15.0", "bin")
	if err := os.MkdirAll(cellar, 0o750); err != nil {
		t.Fatal(err)
	}
	target := f.tool(cellar, "helm", "binary")
	link := filepath.Join(f.bin(), "helm")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.buildInfo[link] = &buildinfo.BuildInfo{GoVersion: "go1.22.4"}
	r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "helm"))
	if fix(r) != "brew install helm" {
		t.Errorf("fix %q", fix(r))
	}
}

func TestHomebrewShadowedCopyIsNotRemoved(t *testing.T) {
	f := newFakeMachine(t, "darwin")
	first := f.goTool(f.bin(), "kubectl", "go1.22.4", "")
	cellar := filepath.Join(t.TempDir(), "Cellar", "kubectl", "1.30.0", "bin")
	if err := os.MkdirAll(cellar, 0o750); err != nil {
		t.Fatal(err)
	}
	target := f.tool(cellar, "kubectl", "binary")
	link := filepath.Join(f.bin(), "kubectl")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.buildInfo[link] = &buildinfo.BuildInfo{GoVersion: "go1.22.4"}
	r := f.checker.checkGoBinary(t.Context(), onlyTool(f, "kubectl"))
	if want := "brew install kubectl\nrm " + first; fix(r) != want {
		t.Errorf("fix %q, want %q", fix(r), want)
	}
	if !strings.Contains(strings.Join(r.Notes, " "), "The install updates "+link) {
		t.Errorf("notes %q", r.Notes)
	}
}

func TestSummaryLine(t *testing.T) {
	for _, tc := range []struct {
		s    Summary
		want string
	}{
		{Summary{OK: 16, Warn: 2, Skipped: 3}, "16 checks are OK, 3 were skipped."},
		{Summary{OK: 22, Skipped: 1}, "All 22 checks are OK, 1 was skipped."},
		{Summary{OK: 1, Fail: 1}, "1 check is OK."},
	} {
		if got := summaryLine(tc.s); got != tc.want {
			t.Errorf("summaryLine(%+v) = %q, want %q", tc.s, got, tc.want)
		}
	}
}

func TestRenderVerbose(t *testing.T) {
	results := []Result{
		{ID: "go-binary/helm", Title: "helm", Status: StatusOK, Found: "/opt/homebrew/bin/helm: go1.27.4", Notes: []string{}},
		{ID: "openssh-kex", Title: "SSH key exchange", Status: StatusOK, Found: "offered", Notes: []string{"a note"}},
		{ID: "go-binary/mctl", Title: "mctl", Status: StatusSkipped, Found: "mctl is not on PATH", Notes: []string{}},
		{ID: "curl", Title: "curl", Status: StatusWarn, Problems: []string{"insecure"}, Notes: []string{}},
	}
	var b bytes.Buffer
	if err := RenderTable(&b, results, true); err != nil {
		t.Fatal(err)
	}
	want := "\n" +
		"OK    helm              /opt/homebrew/bin/helm: go1.27.4\n" +
		"OK    SSH key exchange  offered\n" +
		"                        a note\n" +
		"SKIP  mctl              mctl is not on PATH\n" +
		"\nWARN  curl\n\n  - insecure\n" +
		"\n2 checks are OK, 1 was skipped.\n"
	if got := b.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRedactUserinfo(t *testing.T) {
	// Fake tokens, to check that they are hidden.
	for u, want := range map[string]string{ //nolint:gosec
		"https://x-access-token:ghp_secret@github.com/example/example": "https://***@github.com/example/example",
		"https://user:p@ss@github.com/example/example":                 "https://***@github.com/example/example",
		"https://user:pa'ss word\"@github.com/example/example":         "https://***@github.com/example/example",
		"https://git:token@github.com/example/example":                 "https://***@github.com/example/example",
		"ssh://git@github.com/example/example":                         "ssh://git@github.com/example/example",
		"git@github.com:example/example":                               "git@github.com:example/example",
		"https://github.com/example/example@v1":                        "https://github.com/example/example@v1",
	} {
		if got := redactUserinfo(u); got != want {
			t.Errorf("redactUserinfo(%q) = %q, want %q", u, got, want)
		}
	}
}
