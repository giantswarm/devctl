package workstation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// kubeconfig writes a kubeconfig at path whose users each run the command
// with the args.
func kubeconfig(t *testing.T, path string, users ...[]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("apiVersion: v1\nkind: Config\nusers:\n")
	for _, u := range users {
		if len(u) == 0 {
			b.WriteString("- name: token-user\n  user:\n    token: abc\n")
			continue
		}
		args, _ := json.Marshal(u[2:])
		b.WriteString("- name: " + u[0] + "\n  user:\n    exec:\n      apiVersion: client.authentication.k8s.io/v1\n")
		b.WriteString("      command: " + u[1] + "\n      args: " + string(args) + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func defaultKubeconfig(f *fakeMachine) string {
	return filepath.Join(f.checker.Home, ".kube", "config")
}

func TestKubeconfigSkipped(t *testing.T) {
	t.Run("no kubeconfig", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		r := f.checker.checkKubeconfig()
		if r.Status != StatusSkipped || r.Found != "no kubeconfig" {
			t.Errorf("%s: %s", r.Status, r.Found)
		}
	})
	t.Run("no credential plugin", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		kubeconfig(t, defaultKubeconfig(f), nil)
		r := f.checker.checkKubeconfig()
		if r.Status != StatusSkipped || !strings.Contains(r.Found, "no kubeconfig user runs a credential plugin") {
			t.Errorf("%s: %s", r.Status, r.Found)
		}
	})
	t.Run("a kubeconfig that is not YAML", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		path := defaultKubeconfig(f)
		kubeconfig(t, path)
		if err := os.WriteFile(path, []byte("users: [\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := f.checker.checkKubeconfig()
		if r.Status != StatusSkipped || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "cannot be read") {
			t.Errorf("%s: %s %q", r.Status, r.Found, r.Notes)
		}
	})
}

// A stale tsh that tsh kube login wrote by its path, and a newer one first
// on PATH: the kubeconfig is pointed at the newer one, and a plugin's
// arguments never reach the result.
func TestKubeconfigStalePinnedTsh(t *testing.T) {
	f := newFakeMachine(t, "darwin")
	current := f.goTool(f.bin(), "tsh", "go1.26.10", "")
	stale := f.goTool(t.TempDir(), "tsh", "go1.23.6", "")
	path := kubeconfig(t, defaultKubeconfig(f),
		[]string{"teleport.example.io-alpha", stale, "kube", "credentials", "--kube-cluster=alpha"},
		[]string{"teleport.example.io-beta", stale, "kube", "credentials", "--kube-cluster=beta"},
		[]string{"teleport.example.io-gamma", "/opt/gone/tsh", "kube", "credentials", "--kube-cluster=gamma"},
		[]string{"oidc", "kubectl", "oidc-login", "get-token", "--oidc-client-secret=hunter2"},
	)

	r := f.checker.checkKubeconfig()
	if r.Status != StatusFail || r.Path != path {
		t.Fatalf("%s %s: %s %q", r.Status, r.Path, r.Found, r.Problems)
	}
	want := "test ! -e " + path + ".devctl-backup && sed -i.devctl-backup -e " + posixQuote(commandSed(stale, current)) + " -e " + posixQuote(commandSed("/opt/gone/tsh", current)) + " " + path
	if r.Fix == nil || len(r.Fix.Commands) == 0 || r.Fix.Commands[0] != want {
		t.Errorf("fix:\n%s\nwant:\n%s", fix(r), want)
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "as it was in "+path+".devctl-backup.") {
		t.Errorf("notes %q lack the backup", r.Notes)
	}
	for _, p := range []string{"for teleport.example.io-alpha and teleport.example.io-beta. Built with go1.23.6", "/opt/gone/tsh for teleport.example.io-gamma, which is not there."} {
		if !strings.Contains(strings.Join(r.Problems, "\n"), p) {
			t.Errorf("problems %q lack %q", r.Problems, p)
		}
	}
	if len(r.Plugins) != 3 || len(r.Plugins[0].Users) != 2 || r.Plugins[0].HybridKex || r.Plugins[1].Path != "" {
		t.Errorf("plugins %+v", r.Plugins)
	}
	if r.Plugins[2].Command != "kubectl oidc-login" || r.Plugins[2].Path != "" {
		t.Errorf("a kubectl plugin not on PATH: %+v", r.Plugins[2])
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "kube-cluster") {
		t.Errorf("a plugin's arguments are in the result: %s", b)
	}
}

func TestKubeconfigPlugins(t *testing.T) {
	t.Run("the copy first on PATH of a manifest tool is its own check's", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		f.goTool(f.bin(), "tsh", "go1.23.6", "")
		kubeconfig(t, defaultKubeconfig(f), []string{"alpha", "tsh", "kube", "credentials"})
		r := f.checker.checkKubeconfig()
		if r.Status != StatusOK || len(r.Problems) != 0 || r.Fix != nil {
			t.Errorf("%s: %q %s", r.Status, r.Problems, fix(r))
		}
	})
	t.Run("a kubectl plugin, the longest match", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		bin := f.bin()
		f.goTool(bin, "kubectl-oidc_login", "go1.26.0", "")
		long := f.goTool(bin, "kubectl-oidc_login-get_token", "go1.23.0", "")
		kubeconfig(t, defaultKubeconfig(f), []string{"oidc", "kubectl", "oidc-login", "get-token", "--oidc-issuer-url=https://dex.example.io"})
		r := f.checker.checkKubeconfig()
		if r.Status != StatusFail || r.Plugins[0].Path != long || r.Plugins[0].Command != "kubectl oidc-login get-token" {
			t.Fatalf("%s: %+v", r.Status, r.Plugins)
		}
		if got := fix(r); got != "Install a release of kubectl-oidc_login-get_token built with Go 1.24 or newer." {
			t.Errorf("fix %q", got)
		}
	})
	t.Run("a relative path is the kubeconfig's directory's", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		path := kubeconfig(t, defaultKubeconfig(f), []string{"alpha", "bin/plugin"})
		bin := filepath.Join(filepath.Dir(path), "bin")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		plugin := f.goTool(bin, "plugin", "go1.25.0", "")
		r := f.checker.checkKubeconfig()
		if r.Status != StatusOK || r.Plugins[0].Path != plugin || r.Plugins[0].Command != "bin/plugin" {
			t.Errorf("%s: %+v", r.Status, r.Plugins)
		}
	})
	t.Run("KUBECONFIG: a user counts in the first file that names it", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		good := f.goTool(t.TempDir(), "plugin", "go1.25.0", "")
		old := f.goTool(t.TempDir(), "plugin", "go1.22.0", "")
		dir := t.TempDir()
		first := kubeconfig(t, filepath.Join(dir, "first"), []string{"alpha", good})
		second := kubeconfig(t, filepath.Join(dir, "second"), []string{"alpha", old}, []string{"beta", good})
		f.env["KUBECONFIG"] = first + string(os.PathListSeparator) + filepath.Join(dir, "missing") + string(os.PathListSeparator) + second
		r := f.checker.checkKubeconfig()
		if r.Status != StatusOK || r.Path != "" || len(r.Plugins) != 2 || r.Plugins[1].Kubeconfig != second {
			t.Errorf("%s %q: %+v", r.Status, r.Path, r.Plugins)
		}
	})
	t.Run("a cloud CLI is its own check's", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		f.tool(f.bin(), "aws", "#!/usr/bin/python3\n")
		kubeconfig(t, defaultKubeconfig(f), []string{"eks", "aws", "eks", "get-token"})
		r := f.checker.checkKubeconfig()
		if r.Status != StatusOK || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "the aws check") {
			t.Errorf("%s: %q", r.Status, r.Notes)
		}
	})
	t.Run("a pinned copy that offers hybrid key exchange is a note", func(t *testing.T) {
		f := newFakeMachine(t, "darwin")
		onPath := f.goTool(f.bin(), "tsh", "go1.26.10", "")
		pinned := f.goTool(t.TempDir(), "tsh", "go1.25.0", "")
		kubeconfig(t, defaultKubeconfig(f), []string{"alpha", pinned})
		r := f.checker.checkKubeconfig()
		if r.Status != StatusOK || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "not the tsh first on PATH ("+onPath+")") {
			t.Errorf("%s: %q", r.Status, r.Notes)
		}
	})
	t.Run("an outdated tool without a newer copy is updated", func(t *testing.T) {
		f := newFakeMachine(t, "linux")
		f.goTool(f.bin(), "kubectl-gs", "go1.23.0", "")
		pinned := f.goTool(t.TempDir(), "kubectl-gs", "go1.23.0", "")
		kubeconfig(t, defaultKubeconfig(f), []string{"alpha", pinned})
		r := f.checker.checkKubeconfig()
		if r.Status != StatusFail || fix(r) != "kubectl krew upgrade gs" || len(r.Notes) != 1 {
			t.Errorf("%s: %q %q", r.Status, fix(r), r.Notes)
		}
	})
	t.Run("Windows: the change is an instruction", func(t *testing.T) {
		f := newFakeMachine(t, "windows")
		current := f.goTool(f.bin(), "tsh", "go1.26.10", "")
		stale := f.goTool(t.TempDir(), "tsh", "go1.23.6", "")
		path := kubeconfig(t, defaultKubeconfig(f), []string{"alpha", stale})
		r := f.checker.checkKubeconfig()
		if want := "In " + path + ", change the command " + stale + " to " + current + "."; r.Status != StatusFail || fix(r) != want {
			t.Errorf("%s: %q, want %q", r.Status, fix(r), want)
		}
	})
}

// Two plugins whose fixes are instructions keep both.
func TestKubeconfigFixTexts(t *testing.T) {
	f := newFakeMachine(t, "linux")
	kubeconfig(t, defaultKubeconfig(f),
		[]string{"oidc", "kubectl", "oidc-login"},
		[]string{"alpha", "/opt/gone/tsh"},
	)
	r := f.checker.checkKubeconfig()
	for _, want := range []string{"Install a release of kubectl-oidc_login built with Go 1.24 or newer.", "see the fix of the Teleport (tsh) check"} {
		if !strings.Contains(fix(r), want) {
			t.Errorf("fix %q lacks %q", fix(r), want)
		}
	}
}

func TestSedEscapes(t *testing.T) {
	if got := sedPattern(`/a.b/[c]*^$|\d`); got != `/a\.b/\[c\]\*\^\$\|\\d` {
		t.Errorf("sedPattern: %s", got)
	}
	if got := sedReplacement(`/a&b|c\d.e`); got != `/a\&b\|c\\d.e` {
		t.Errorf("sedReplacement: %s", got)
	}
}

// commandSed is the sed expression that points a command: line at to.
func commandSed(from, to string) string {
	return `s|^\([[:space:]]*["']\{0,1\}command["']\{0,1\}[[:space:]]*:[[:space:]]*\)\(["']\{0,1\}\)` +
		sedPattern(from) + `\2\(,\{0,1\}[[:space:]]*\(#.*\)\{0,1\}\)$|\1\2` + sedReplacement(to) + `\2\3|`
}

// The fix's backup replaces no file of the user's, and a kubeconfig that is
// a link is edited where it points.
func TestKubeconfigPointBackupAndLink(t *testing.T) {
	f := newFakeMachine(t, "linux")
	current := f.goTool(f.bin(), "tsh", "go1.26.10", "")
	stale := f.goTool(t.TempDir(), "tsh", "go1.23.6", "")
	real := kubeconfig(t, filepath.Join(t.TempDir(), "dotfiles", "config"), []string{"alpha", stale, "kube", "credentials"})
	for _, suffix := range []string{".devctl-backup", ".devctl-backup-2"} {
		if err := os.WriteFile(real+suffix, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := defaultKubeconfig(f)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}

	r := f.checker.checkKubeconfig()
	want := "test ! -e " + resolved + ".devctl-backup-3 && sed -i.devctl-backup-3 -e " + posixQuote(commandSed(stale, current)) + " " + resolved
	if r.Fix == nil || len(r.Fix.Commands) != 1 || r.Fix.Commands[0] != want {
		t.Errorf("fix:\n%s\nwant:\n%s", fix(r), want)
	}
	if notes := strings.Join(r.Notes, "\n"); !strings.Contains(notes, link+" is a link to "+resolved) {
		t.Errorf("notes %q lack the link", r.Notes)
	}
}

// A name that cannot be looked at ends the search for a free backup name.
func TestBackupSuffixStops(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("k", 300))
	if got := backupSuffix(long); got != ".devctl-backup" {
		t.Errorf("backupSuffix: %s", got)
	}
}
