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
		return skipped(id, KindGoBinary, t.Name+" is not on PATH")
	}
	minGo := t.MinGoVersion
	if minGo == "" {
		minGo = c.Manifest.GoBinaries.MinGoVersion
	}

	r := newResult(id, KindGoBinary)
	for i, p := range paths {
		cp := c.inspectCopy(p, minGo)
		cp.Shadowed = i > 0
		r.Copies = append(r.Copies, cp)
	}
	first := &r.Copies[0]
	install := t.Install.fix(c.OS, t.Docs)

	switch {
	case first.Error != "":
		r.raise(StatusWarn)
		r.note("%s: cannot read the Go build information (%s), so whether it offers hybrid key exchange is unknown", first.Path, first.Error)
	case !first.HybridKex:
		r.raise(StatusFail)
		r.note("%s: %s", first.Path, kexProblem(*first, minGo))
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
			r.note("%s: cannot tell its version; %s or newer is required", first.Path, t.MinVersion)
		case !atLeast(first.Version, t.MinVersion):
			outdated = true
			r.raise(StatusWarn)
			r.note("%s: version %s is older than the required %s", first.Path, first.Version, t.MinVersion)
		}
	}

	for _, cp := range r.Copies[1:] {
		if cp.Error == "" && !cp.HybridKex {
			r.raise(StatusWarn)
			r.note("%s: shadowed copy built with %s, without hybrid key exchange; remove it: %s", cp.Path, displayGo(cp.GoVersion), removeCommand(cp.Path))
		}
	}

	r.Found = describeCopy(*first)
	if r.Status != StatusOK {
		r.Fix = install
		// A stale Go binary first on PATH shadows a newer copy, an existing
		// one or the one the install puts elsewhere on PATH.
		if first.Error == "" && (!first.HybridKex || outdated) {
			newer := ""
			for _, cp := range r.Copies[1:] {
				if cp.HybridKex && (t.MinVersion == "" || cp.Version == "" || atLeast(cp.Version, t.MinVersion)) {
					newer = cp.Path
					break
				}
			}
			if newer != "" {
				r.Fix = removeCommand(first.Path)
				r.note("%s is newer and runs once %s is removed", newer, first.Path)
			} else {
				r.note("if the update installs %s elsewhere on PATH, remove this copy so it does not shadow it: %s", t.Name, removeCommand(first.Path))
			}
		}
	}
	if n := len(r.Copies) - 1; n > 0 {
		r.Found += sprintf(" (%d more on PATH)", n)
	}
	return r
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
		return sprintf("built with %s, but its default GODEBUG sets tlsmlkem=0, so it offers no hybrid key exchange", displayGo(cp.GoVersion))
	}
	return sprintf("built with %s, older than Go %s, so it offers no hybrid key exchange", displayGo(cp.GoVersion), minGo)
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
