package workstation

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"io"
	"os"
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
	case first.Script:
		r.problem(StatusWarn, "This is a script, such as a version manager's shim, so whether the %s it runs offers hybrid key exchange is unknown.", t.Name)
		r.instruct(sprintf("If a version manager runs %s, install a release of it built with Go %s or newer with that version manager.", t.Name, minGo))
	case first.Error != "":
		r.problem(StatusWarn, "This is not a Go binary, so whether it offers hybrid key exchange is unknown.")
	case !first.HybridKex:
		r.problem(StatusFail, "%s", kexProblem(*first, minGo))
	}

	outdated := false
	if t.MinVersion != "" {
		c.readVersion(ctx, t, first)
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

	// The install the fix runs, if any.
	install := ""
	stale := first.Error == "" && (!first.HybridKex || outdated)
	if stale {
		// A newer copy later on PATH runs once the stale first one is
		// gone; otherwise update, and remove the stale copy when the update
		// installs elsewhere.
		newer := ""
		for i := range r.Copies[1:] {
			cp := &r.Copies[i+1]
			if !cp.HybridKex {
				continue
			}
			if t.MinVersion != "" {
				// An unknown version is not taken for a new enough one.
				if c.readVersion(ctx, t, cp); cp.Version == "" || !atLeast(cp.Version, t.MinVersion) {
					continue
				}
			}
			newer = cp.Path
			break
		}
		switch {
		case newer != "":
			r.note("%s is up to date and runs once this copy is removed.", newer)
			r.run(removeCommand(first.Path))
		default:
			install = t.Install[c.OS]
			r.install(t.Install, c.OS, t.Docs)
			if manager, owned := packageManaged(install, *first); manager && !owned {
				r.run(removeCommand(first.Path))
			}
		}
	} else if first.Error != "" && !first.Script {
		r.install(t.Install, c.OS, t.Docs)
	}

	for _, cp := range r.Copies[1:] {
		if cp.Error == "" && !cp.HybridKex {
			r.problem(StatusWarn, "A shadowed copy at %s is built with %s, without hybrid key exchange.", cp.Path, displayGo(cp.GoVersion))
			if _, owned := packageManaged(install, cp); owned {
				r.note("The install updates %s.", cp.Path)
				continue
			}
			r.run(removeCommand(cp.Path))
		}
	}
	return r
}

// readVersion fills in cp's version from the output of the tool run with
// its VersionArgs, when its build information has none.
func (c *Checker) readVersion(ctx context.Context, t Tool, cp *Copy) {
	if cp.Version != "" || len(t.VersionArgs) == 0 {
		return
	}
	stdout, stderr, err := c.Run(ctx, cp.Path, t.VersionArgs...)
	if err != nil {
		return
	}
	if v, ok := parseVersion(stdout + "\n" + stderr); ok {
		cp.Version = v.String()
	}
}

// packageManaged reports whether install is a package manager's, and
// whether cp is one that package manager installed, so that install
// updates it in place. A self-update, `tsh update` or `go install` replaces
// or installs where it decides, so it is not judged.
func packageManaged(install string, cp Copy) (manager, owned bool) {
	where := strings.ToLower(cp.Path + " " + cp.Target)
	switch {
	case strings.HasPrefix(install, "brew "):
		return true, strings.Contains(where, "/cellar/") || strings.Contains(where, "/caskroom/")
	case strings.HasPrefix(install, "winget "):
		return true, strings.Contains(where, `\winget\`)
	case strings.HasPrefix(install, "kubectl krew "):
		return true, strings.Contains(where, "/.krew/") || strings.Contains(where, `\.krew\`)
	}
	return false, false
}

func (c *Checker) inspectCopy(path, minGo string) Copy {
	cp := Copy{Path: path}
	if target, err := filepath.EvalSymlinks(path); err == nil && target != path {
		cp.Target = target
	}
	bi, err := c.ReadBuildInfo(path)
	if err != nil {
		cp.Error = err.Error()
		cp.Script = isScript(path)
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

// isScript reports whether the file at path starts with #!.
func isScript(path string) bool {
	f, err := os.Open(path) // #nosec G304 -- a tool on PATH
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 2)
	_, err = io.ReadFull(f, head)
	return err == nil && bytes.Equal(head, []byte("#!"))
}

func kexProblem(cp Copy, minGo string) string {
	if atLeast(cp.GoVersion, minGo) {
		return sprintf("Built with %s, but its default GODEBUG sets tlsmlkem=0, so it offers no hybrid key exchange.", displayGo(cp.GoVersion))
	}
	return sprintf("Built with %s, older than Go %s, so it offers no hybrid key exchange.", displayGo(cp.GoVersion), minGo)
}

func describeCopy(cp Copy) string {
	if cp.Script {
		return cp.Path + ": a script"
	}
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
