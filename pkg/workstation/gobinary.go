package workstation

import (
	"context"
	"debug/buildinfo"
	"path/filepath"
	"strings"
)

// checkGoBinary reads the Go version of every copy of t on PATH from its
// build information, without running it. The first copy, the one that runs,
// must offer hybrid key exchange; a shadowed copy that does not is a
// warning.
func (c *Checker) checkGoBinary(ctx context.Context, t Tool) Result {
	id := KindGoBinary + "/" + t.Name
	paths := c.lookPathAll(t.Name)
	if len(paths) == 0 {
		return skipped(id, KindGoBinary, t.Name, t.Name+" is not on PATH")
	}
	minGo := t.MinGoVersion
	if minGo == "" {
		minGo = c.Manifest.GoBinaries.MinGoVersion
	}

	r := newResult(id, KindGoBinary, t.Name)
	for i, p := range paths {
		cp := c.inspectCopy(p, minGo)
		cp.Shadowed = i > 0
		r.Copies = append(r.Copies, cp)
	}
	first := &r.Copies[0]
	r.Path = first.Path

	switch {
	case first.Error != "":
		r.problem(StatusWarn, "This is not a Go binary, so whether it offers hybrid key exchange is unknown.")
	case !first.HybridKex:
		r.problem(StatusFail, "%s", kexProblem(*first, minGo))
	}

	outdated := false
	if t.MinVersion != "" {
		if first.Version == "" && len(t.VersionArgs) > 0 {
			stdout, stderr, err := c.Run(ctx, first.Path, t.VersionArgs...)
			if err == nil {
				if v, ok := parseVersion(stdout + "\n" + stderr); ok {
					first.Version = v.String()
				}
			}
		}
		switch {
		case first.Version == "":
			r.note("Its version is unknown; %s or newer is required.", t.MinVersion)
		case !atLeast(first.Version, t.MinVersion):
			outdated = true
			r.problem(StatusWarn, "Version %s is older than the required %s.", first.Version, t.MinVersion)
		}
	}
	r.Found = describeCopy(*first)
	if n := len(r.Copies) - 1; n > 0 {
		r.Found += sprintf(" (%d more on PATH)", n)
	}

	stale := first.Error == "" && (!first.HybridKex || outdated)
	if stale {
		// A newer copy later on PATH runs once the stale first one is
		// gone; otherwise update, and remove the stale copy when the update
		// installs elsewhere.
		newer := ""
		for _, cp := range r.Copies[1:] {
			if cp.HybridKex && (t.MinVersion == "" || cp.Version == "" || atLeast(cp.Version, t.MinVersion)) {
				newer = cp.Path
				break
			}
		}
		switch {
		case newer != "":
			r.note("%s is up to date and runs once this copy is removed.", newer)
			r.run(removeCommand(first.Path))
		default:
			r.install(t.Install, c.OS, t.Docs)
			if installsElsewhere(t.Install[c.OS], *first) {
				r.run(removeCommand(first.Path))
			}
		}
	} else if first.Error != "" {
		r.install(t.Install, c.OS, t.Docs)
	}

	for _, cp := range r.Copies[1:] {
		if cp.Error == "" && !cp.HybridKex {
			r.problem(StatusWarn, "A shadowed copy at %s is built with %s, without hybrid key exchange.", cp.Path, displayGo(cp.GoVersion))
			r.run(removeCommand(cp.Path))
		}
	}
	return r
}

// installsElsewhere reports whether install puts the tool somewhere other
// than cp: a package manager's install, when cp is not that package
// manager's. A self-update, `tsh update` or `go install` replaces or
// installs where it decides, so it is not judged.
func installsElsewhere(install string, cp Copy) bool {
	where := strings.ToLower(cp.Path + " " + cp.Target)
	switch {
	case strings.HasPrefix(install, "brew "):
		return !strings.Contains(where, "/cellar/") && !strings.Contains(where, "/caskroom/")
	case strings.HasPrefix(install, "winget "):
		return !strings.Contains(where, `\winget\`)
	case strings.HasPrefix(install, "kubectl krew "):
		return !strings.Contains(where, "/.krew/") && !strings.Contains(where, `\.krew\`)
	}
	return false
}

func (c *Checker) inspectCopy(path, minGo string) Copy {
	cp := Copy{Path: path}
	if target, err := filepath.EvalSymlinks(path); err == nil && target != path {
		cp.Target = target
	}
	bi, err := c.ReadBuildInfo(path)
	if err != nil {
		cp.Error = err.Error()
		return cp
	}
	cp.GoVersion = bi.GoVersion
	if v := bi.Main.Version; v != "" && v != "(devel)" && !strings.HasPrefix(v, "v0.0.0-") {
		if pv, ok := parseVersion(v); ok {
			cp.Version = pv.String()
		}
	}
	cp.HybridKex = atLeast(bi.GoVersion, minGo) && !mlkemDisabled(bi)
	return cp
}

// mlkemDisabled reports whether the binary turns X25519MLKEM768 off by
// default: a main module whose go line predates 1.24, or a //go:debug
// directive, puts tlsmlkem=0 into its default GODEBUG.
func mlkemDisabled(bi *buildinfo.BuildInfo) bool {
	for _, s := range bi.Settings {
		if s.Key != "DefaultGODEBUG" {
			continue
		}
		for _, kv := range strings.Split(s.Value, ",") {
			if strings.TrimSpace(kv) == "tlsmlkem=0" {
				return true
			}
		}
	}
	return false
}

func kexProblem(cp Copy, minGo string) string {
	if atLeast(cp.GoVersion, minGo) {
		return sprintf("Built with %s, but its default GODEBUG sets tlsmlkem=0, so it offers no hybrid key exchange.", displayGo(cp.GoVersion))
	}
	return sprintf("Built with %s, older than Go %s, so it offers no hybrid key exchange.", displayGo(cp.GoVersion), minGo)
}

func describeCopy(cp Copy) string {
	if cp.Error != "" {
		return cp.Path + ": not a Go binary"
	}
	s := cp.Path + ": " + displayGo(cp.GoVersion)
	if cp.Version != "" {
		s += ", version " + cp.Version
	}
	return s
}

func displayGo(v string) string {
	if v == "" {
		return "an unknown Go version"
	}
	return v
}
