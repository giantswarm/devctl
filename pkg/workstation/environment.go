package workstation

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// checkEnvironment looks for credentials in the environment devctl runs
// with, the one every program started from the same shell inherits, AI
// agents and the tools they run included: a value in a known credential
// format, or a variable named like a credential whose value is neither a
// reference to a secret nor a file's path. Values are never put into a
// result. Never a failure.
func (c *Checker) checkEnvironment(ctx context.Context) Result {
	const title = "Credentials in the environment"
	m := c.Manifest.Environment
	if parent := c.ParentName(ctx); slices.Contains(m.Wrappers, parent) {
		r := skipped(KindEnvironment, KindEnvironment, title, sprintf("devctl runs under %s, which puts the secrets it resolves into the environment of what it runs", parent))
		r.note("Run command devctl workstation check, past an alias that wraps devctl, to check your shell's environment.")
		return r
	}

	r := newResult(KindEnvironment, KindEnvironment, title)
	formats := make([]*regexp.Regexp, len(m.Formats))
	for i, f := range m.Formats {
		formats[i] = regexp.MustCompile(f.Pattern) // validated with the manifest
	}
	names := regexp.MustCompile(m.Names)

	environ := c.Environ()
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" || value == "" || slices.Contains(m.IgnoreNames, name) {
			continue
		}
		v := Variable{Name: name}
		if i := slices.IndexFunc(formats, func(re *regexp.Regexp) bool { return re.MatchString(value) }); i >= 0 {
			v.Format = m.Formats[i].Name
		} else if !names.MatchString(name) || strings.Contains(strings.ToUpper(name), "PUBLIC") || !c.secretValue(value) {
			continue
		}
		v.SetIn = c.setIn(name)
		r.Variables = append(r.Variables, v)
	}
	slices.SortFunc(r.Variables, func(a, b Variable) int { return strings.Compare(a.Name, b.Name) })

	if len(r.Variables) == 0 {
		r.Found = sprintf("none of %d variables holds a credential", len(environ))
		return r
	}
	var found, hints []string
	for _, v := range r.Variables {
		found = append(found, v.Name)
		what := "is named like a credential"
		if v.Format != "" {
			what = "holds a credential (" + v.Format + ")"
		}
		where := "and no startup file of your shell sets it"
		if c.OS == windows {
			where = "set in your environment variables"
		} else if len(v.SetIn) > 0 {
			where = "set in " + wordList(v.SetIn)
		}
		r.problem(StatusWarn, "%s %s, %s.", v.Name, what, where)
		if hint := m.Instead[v.Name]; hint != "" {
			hints = append(hints, hint)
		}
	}
	r.Found = strings.Join(found, ", ")
	r.note("Every program started from this shell can read these variables, AI agents and every tool they run included.")
	if slices.ContainsFunc(r.Variables, func(v Variable) bool { return c.OS != windows && len(v.SetIn) == 0 }) {
		r.note("A variable no startup file sets comes from a file one of them sources, from direnv, or from your desktop session.")
	}
	r.addText(m.Fix.fix(c.OS, ""))
	for _, hint := range hints {
		r.addText(hint)
	}
	return r
}

// secretValue reports whether a value of a variable named like a
// credential can be one: long enough, and neither a reference to a secret
// (op://) nor the path of a file, which points at a credential rather than
// holding it.
func (c *Checker) secretValue(value string) bool {
	m := c.Manifest.Environment
	if len(value) < m.MinLength {
		return false
	}
	if slices.ContainsFunc(m.References, func(ref string) bool { return strings.HasPrefix(value, ref) }) {
		return false
	}
	if filepath.IsAbs(value) {
		if _, err := os.Stat(value); err == nil {
			return false
		}
	}
	return true
}

// parentName is the name of the program that started devctl, read on Linux
// from /proc and on macOS with ps; empty where neither tells.
func parentName(run Runner) func(context.Context) string {
	return func(ctx context.Context) string {
		ppid := os.Getppid()
		switch runtime.GOOS {
		case "linux":
			b, err := os.ReadFile(sprintf("/proc/%d/comm", ppid)) // #nosec G304 -- the parent process's name
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		case darwin:
			stdout, _, err := run(ctx, "ps", "-o", "comm=", "-p", strconv.Itoa(ppid))
			if err != nil {
				return ""
			}
			return filepath.Base(strings.TrimSpace(stdout))
		}
		return ""
	}
}

// setIn names the shell startup files that set the variable, with the
// line: ~/.zshrc:12. Every shell's files are read, whichever one runs.
// Always a list, empty when none does.
func (c *Checker) setIn(name string) []string {
	where := []string{}
	if c.OS == windows || c.Home == "" {
		return where
	}
	q := regexp.QuoteMeta(name)
	assign := regexp.MustCompile(`^\s*(?:export\s+|typeset\s+-\w+\s+|declare\s+-\w+\s+|local\s+)?` + q + `=`)
	fishSet := regexp.MustCompile(`^\s*set\s+(?:--?[\w-]+\s+)*` + q + `(?:\s|$)`)
	// set --erase, --query, --show and --names only read or remove it.
	fishNoSet := regexp.MustCompile(`^\s*set\s+(?:--?[\w-]+\s+)*(?:-[A-Za-z]*[eqSn][A-Za-z]*|--(?:erase|query|show|names))\s`)
	cshSet := regexp.MustCompile(`^\s*setenv\s+` + q + `(?:\s|$)`)

	for _, file := range c.startupFiles() {
		b, err := os.ReadFile(file) // #nosec G304 -- the user's shell startup files
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			if assign.MatchString(line) || (fishSet.MatchString(line) && !fishNoSet.MatchString(line)) || cshSet.MatchString(line) {
				where = append(where, c.tilde(file)+":"+strconv.Itoa(i+1))
			}
		}
	}
	return where
}

// startupFiles are the files zsh, bash, fish and the login shell read at
// startup. zsh reads ~/.zshenv before ZDOTDIR, which it often sets, takes
// effect.
func (c *Checker) startupFiles() []string {
	files := []string{filepath.Join(c.Home, ".zshenv")}
	zdot := c.Getenv("ZDOTDIR")
	if zdot == "" {
		zdot = c.Home
	}
	if filepath.Clean(zdot) != filepath.Clean(c.Home) {
		files = append(files, filepath.Join(zdot, ".zshenv"))
	}
	files = append(files,
		filepath.Join(zdot, ".zprofile"), filepath.Join(zdot, ".zshrc"), filepath.Join(zdot, ".zlogin"),
		filepath.Join(c.Home, ".bashrc"), filepath.Join(c.Home, ".bash_profile"), filepath.Join(c.Home, ".bash_login"), filepath.Join(c.Home, ".profile"),
		filepath.Join(c.Home, ".config", "fish", "config.fish"),
	)
	conf, _ := filepath.Glob(filepath.Join(c.Home, ".config", "fish", "conf.d", "*.fish"))
	slices.Sort(conf)
	return append(files, conf...)
}
