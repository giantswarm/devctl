package workstation

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

// kubeconfigFile is the part of a kubeconfig the check reads: each user's
// credential plugin. Its args are read only to find a kubectl plugin's
// name, and never put into a result: they can carry a client secret.
type kubeconfigFile struct {
	Users []struct {
		Name string `json:"name"`
		User struct {
			Exec *struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"exec"`
		} `json:"user"`
	} `json:"users"`
}

// credentialPlugin is one plugin a kubeconfig file runs, and the users
// that run it.
type credentialPlugin struct {
	file string
	// command is the plugin as the kubeconfig names it, without its
	// arguments: "kubectl oidc-login" for a kubectl plugin.
	command string
	// name is the tool: the command's base name, kubectl-<plugin> for a
	// kubectl plugin.
	name string
	// byPath: the kubeconfig names a file, not a name looked up on PATH.
	byPath bool
	// path is the file kubectl runs; empty when there is none.
	path  string
	users []string
}

// checkKubeconfig checks the credential plugins the kubeconfig runs, the
// programs that sign in to the clusters for kubectl. tsh kube login, which
// devctl also runs for Teleport's contexts, writes the absolute path of the
// tsh that ran it: kubectl keeps running that copy after a newer tsh
// comes first on PATH. A plugin that is the copy of a manifest tool first
// on PATH is that tool's check's.
func (c *Checker) checkKubeconfig() Result {
	const title = "kubeconfig credential plugins"
	files, plugins, readErrs := c.credentialPlugins()
	if len(plugins) == 0 {
		found := "no kubeconfig user runs a credential plugin"
		if len(files) == 0 {
			found = "no kubeconfig"
		}
		r := skipped(KindKubeconfig, KindKubeconfig, title, found)
		for _, err := range readErrs {
			r.note("%v.", err)
		}
		return r
	}

	r := newResult(KindKubeconfig, KindKubeconfig, title)
	if len(files) == 1 {
		r.Path = files[0]
	}
	for _, err := range readErrs {
		r.note("%v, so the credential plugins it runs are unknown.", err)
	}
	// The replacements of a plugin's path, per kubeconfig file: one sed per
	// file, so each file is edited once.
	repoint := map[string][][2]string{}
	var found []string
	for _, p := range plugins {
		e, to := c.judgePlugin(&r, p)
		r.Plugins = append(r.Plugins, e)
		if to != "" {
			// Only a plugin named by its path is pointed elsewhere, and its
			// command is that path as the file has it.
			repoint[p.file] = append(repoint[p.file], [2]string{p.command, to})
		}
		where := p.path
		if where == "" {
			where = p.command + ", not found"
		}
		found = append(found, sprintf("%s (%s)", where, plural(len(p.users), "user", "users")))
	}
	for _, file := range files {
		if pairs := repoint[file]; len(pairs) > 0 {
			c.pointKubeconfig(&r, file, pairs)
		}
	}
	r.Found = strings.Join(found, ", ")
	return r
}

// judgePlugin inspects a plugin and records what is wrong with it. to is
// the copy on PATH to point the kubeconfig at instead, or "".
func (c *Checker) judgePlugin(r *Result, p credentialPlugin) (e Plugin, to string) {
	minGo := c.Manifest.GoBinaries.MinGoVersion
	e = Plugin{Kubeconfig: p.file, Command: p.command, Users: p.users, Path: p.path}
	who := sprintf("kubectl runs %s for %s", p.command, userList(p.users))
	onPath := c.lookPath(p.name)

	if p.path == "" {
		where := "not on PATH"
		if p.byPath {
			where = "not there"
		}
		r.problem(StatusWarn, "%s, which is %s.", who, where)
		return e, c.fixPlugin(r, p, onPath)
	}

	cp := c.inspectCopy(p.path, minGo)
	e.Target, e.GoVersion, e.HybridKex, e.Error, e.Script = cp.Target, cp.GoVersion, cp.HybridKex, cp.Error, cp.Script
	if _, ok := c.goTool(p.name); ok && sameFile(onPath, p.path) {
		return e, "" // the go-binary check's
	}
	switch {
	case cp.Error != "" && c.isCloudCLI(p.name):
		r.note("%s is not a Go binary: the %s check reads the OpenSSL of its Python.", p.path, p.name)
	case cp.Script:
		r.note("%s is a script, so whether the %s it runs offers hybrid key exchange is unknown.", p.path, p.name)
	case cp.Error != "":
		r.note("%s is not a Go binary, so whether it offers hybrid key exchange is unknown.", p.path)
	case !cp.HybridKex:
		r.problem(StatusFail, "%s. %s", who, kexProblem(cp, minGo))
		return e, c.fixPlugin(r, p, onPath)
	case p.byPath && onPath != "" && !sameFile(onPath, p.path):
		r.note("%s, not the %s first on PATH (%s).", who, p.name, onPath)
	}
	return e, ""
}

// fixPlugin is the fix for a plugin that is missing or offers no hybrid
// key exchange. A kubeconfig that names it by its path is pointed at the
// copy first on PATH when that one offers it, to; otherwise the tool is
// updated.
func (c *Checker) fixPlugin(r *Result, p credentialPlugin, onPath string) (to string) {
	minGo := c.Manifest.GoBinaries.MinGoVersion
	if p.byPath && onPath != "" && !sameFile(onPath, p.path) {
		if cp := c.inspectCopy(onPath, minGo); cp.HybridKex {
			return onPath
		}
	}
	// Text is added, not set: the fix can hold several plugins'.
	switch t, ok := c.goTool(p.name); {
	case ok && t.Install[c.OS] != "":
		r.run(t.Install[c.OS])
	case ok:
		r.addText(t.Install.fix(c.OS, t.Docs))
	default:
		r.addText(sprintf("Install a release of %s built with Go %s or newer.", p.name, minGo))
	}
	if p.byPath {
		r.note("The kubeconfig names %s by its path: once a new %s is installed elsewhere, run this check again to point the kubeconfig at it.", p.command, p.name)
	}
	return ""
}

// pointKubeconfig points the kubeconfig file's plugins at other copies,
// each pair the path it names and the copy to name instead. sed -i is the
// in-place edit GNU and BSD sed both take; it replaces a symlink with a
// file, so the edit is of the file the link names. Only a command: line
// changes, its path quoted or not, in YAML or JSON. kubectl config
// set-credentials would drop the plugin's arguments.
func (c *Checker) pointKubeconfig(r *Result, file string, pairs [][2]string) {
	if c.OS == windows {
		var changes []string
		for _, p := range pairs {
			changes = append(changes, sprintf("%s to %s", p[0], p[1]))
		}
		r.addText(sprintf("In %s, change the command %s.", file, strings.Join(changes, ", and ")))
		return
	}
	target := file
	if info, err := os.Lstat(file); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if target, err = filepath.EvalSymlinks(file); err != nil {
			target = file
		}
	}
	if target != file {
		r.note("%s is a link to %s, so the fix edits %s.", file, target, target)
	}
	suffix := backupSuffix(target)
	cmd := "sed -i" + suffix
	for _, p := range pairs {
		expr := `s|^\([[:space:]]*["']\{0,1\}command["']\{0,1\}[[:space:]]*:[[:space:]]*\)\(["']\{0,1\}\)` +
			sedPattern(p[0]) + `\2\(,\{0,1\}[[:space:]]*\(#.*\)\{0,1\}\)$|\1\2` + sedReplacement(p[1]) + `\2\3|`
		cmd += " -e " + posixQuote(expr)
	}
	// The test refuses a second run, which would replace the backup with
	// the edited file.
	r.run("test ! -e " + posixQuote(target+suffix) + " && " + cmd + " " + posixQuote(target))
	r.note("The fix keeps the kubeconfig as it was in %s. Run this check again to confirm the change.", target+suffix)
}

// backupSuffix is a suffix for sed -i that names no file next to file yet,
// so the backup sed writes replaces none of the user's. Only a name that
// exists is taken; the fix's own test refuses one that turns out to be.
func backupSuffix(file string) string {
	suffix := ".devctl-backup"
	for i := 2; i <= 100; i++ {
		if _, err := os.Lstat(file + suffix); err != nil {
			return suffix
		}
		suffix = sprintf(".devctl-backup-%d", i)
	}
	return suffix
}

// credentialPlugins reads the kubeconfig files, in KUBECONFIG order, and
// returns the files read and the credential plugins of their users, a user
// counted in the first file that names it, as kubectl does. A file that
// does not exist is left out, as kubectl leaves it out.
func (c *Checker) credentialPlugins() (files []string, plugins []credentialPlugin, errs []error) {
	seen := map[string]bool{}
	index := map[string]int{}
	for _, file := range c.kubeconfigPaths() {
		b, err := os.ReadFile(file) // #nosec G304 -- the user's kubeconfig
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		files = append(files, file)
		var kc kubeconfigFile
		if err == nil {
			err = yaml.Unmarshal(b, &kc)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s cannot be read: %w", file, err))
			continue
		}
		for _, u := range kc.Users {
			if seen[u.Name] {
				continue
			}
			seen[u.Name] = true
			if u.User.Exec == nil || u.User.Exec.Command == "" {
				continue
			}
			p := c.resolvePlugin(file, u.User.Exec.Command, u.User.Exec.Args)
			key := p.file + "\x00" + p.command + "\x00" + p.path
			if i, ok := index[key]; ok {
				plugins[i].users = append(plugins[i].users, u.Name)
				continue
			}
			index[key] = len(plugins)
			p.users = []string{u.Name}
			plugins = append(plugins, p)
		}
	}
	return files, plugins, errs
}

// kubeconfigPaths are the files of KUBECONFIG, or ~/.kube/config.
func (c *Checker) kubeconfigPaths() []string {
	var paths []string
	for _, p := range filepath.SplitList(c.Getenv("KUBECONFIG")) {
		if p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		paths = []string{filepath.Join(c.Home, ".kube", "config")}
	}
	return paths
}

// resolvePlugin finds the file kubectl runs for a user's exec command, as
// client-go does: a command with a path separator is a file, relative to
// the kubeconfig's directory; any other is looked up on PATH. kubectl with
// a plugin's name runs that plugin: kubectl-<words>, the longest match of
// the words before the first flag, dashes as underscores.
func (c *Checker) resolvePlugin(file, command string, args []string) credentialPlugin {
	p := credentialPlugin{file: file, command: command, name: c.toolName(command)}
	if strings.ContainsAny(command, `/\`) {
		p.byPath = true
		p.path = command
		if !filepath.IsAbs(command) {
			p.path = filepath.Join(filepath.Dir(file), command)
		}
		if info, err := os.Stat(p.path); err != nil || info.IsDir() {
			p.path = ""
		}
	} else {
		p.path = c.lookPath(command)
	}
	if p.name != "kubectl" {
		return p
	}
	var words []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}
		words = append(words, a)
	}
	if len(words) == 0 {
		return p
	}
	p.command += " " + words[0]
	p.byPath, p.name, p.path = false, "kubectl-"+strings.ReplaceAll(words[0], "-", "_"), ""
	for n := len(words); n > 0; n-- {
		parts := make([]string, n)
		for i, w := range words[:n] {
			parts[i] = strings.ReplaceAll(w, "-", "_")
		}
		if path := c.lookPath("kubectl-" + strings.Join(parts, "-")); path != "" {
			p.command = strings.Join(append([]string{command}, words[:n]...), " ")
			p.name, p.path = "kubectl-"+strings.Join(parts, "-"), path
			break
		}
	}
	return p
}

// toolName is a command's base name, without .exe on Windows.
func (c *Checker) toolName(command string) string {
	name := command
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if c.OS == windows && strings.HasSuffix(strings.ToLower(name), ".exe") {
		name = name[:len(name)-len(".exe")]
	}
	return name
}

// goTool is the manifest's Go CLI called name.
func (c *Checker) goTool(name string) (Tool, bool) {
	for _, t := range c.Manifest.GoBinaries.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

func (c *Checker) isCloudCLI(name string) bool {
	return slices.ContainsFunc(c.Manifest.CloudCLIs.Tools, func(t Tool) bool { return t.Name == name })
}

// sameFile reports whether a and b are the same file, symlinks resolved.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// wordList joins words for a sentence: "a", "a and b", "a, b and c".
func wordList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// userList names up to three users, and counts the rest.
func userList(users []string) string {
	if len(users) > 3 {
		return sprintf("%s and %d more", strings.Join(users[:3], ", "), len(users)-3)
	}
	return wordList(users)
}

// sedPattern escapes s for a basic regular expression between | delimiters.
func sedPattern(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.*[]^$|`, r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sedReplacement escapes s for the replacement of an s|||.
func sedReplacement(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\&|`, r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
