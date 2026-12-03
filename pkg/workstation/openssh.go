package workstation

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// checkOpenSSH checks the ssh first on PATH: its version, that it offers
// the hybrid key exchange, and that the configuration for the manifest's
// host does not drop it.
func (c *Checker) checkOpenSSH(ctx context.Context) []Result {
	m := c.Manifest.OpenSSH
	install := m.Install.fix(c.OS, "")

	path, stdout, stderr, err := c.runFirst(ctx, "ssh", "-V")
	if errors.Is(err, errNotFound) {
		return []Result{
			skipped(KindOpenSSH, KindOpenSSH, "ssh is not on PATH"),
			skipped(KindSSHKex, KindSSHKex, "ssh is not on PATH"),
		}
	}

	version := newResult(KindOpenSSH, KindOpenSSH)
	banner := strings.TrimSpace(firstLine(stderr + stdout))
	switch {
	case err != nil:
		version.raise(StatusFail)
		version.Found = sprintf("%s: ssh -V failed: %v", path, err)
		version.Fix = install
	case !atLeast(banner, m.MinVersion):
		version.raise(StatusFail)
		version.Found = sprintf("%s: %s", path, banner)
		version.note("OpenSSH %s or newer is required", m.MinVersion)
		version.Fix = install
	default:
		version.Found = sprintf("%s: %s", path, banner)
	}

	kex := newResult(KindSSHKex, KindSSHKex)
	supported, _, err := c.Run(ctx, path, "-Q", "kex")
	if err != nil {
		kex.raise(StatusFail)
		kex.Found = sprintf("ssh -Q kex failed: %v", err)
		kex.Fix = install
		return []Result{version, kex}
	}
	if !slices.Contains(strings.Fields(supported), m.Kex) {
		kex.raise(StatusFail)
		kex.Found = sprintf("%s does not support %s", path, m.Kex)
		kex.Fix = install
		return []Result{version, kex}
	}
	config, _, err := c.Run(ctx, path, "-G", m.Host)
	if err != nil {
		kex.raise(StatusWarn)
		kex.Found = sprintf("%s supports %s; ssh -G %s failed: %v", path, m.Kex, m.Host, err)
		return []Result{version, kex}
	}
	algorithms := configValue(config, "kexalgorithms")
	switch {
	case !slices.Contains(strings.Split(algorithms, ","), m.Kex):
		kex.raise(StatusFail)
		kex.Found = sprintf("the configuration for %s drops %s: KexAlgorithms %s", m.Host, m.Kex, algorithms)
		kex.Fix = m.ConfigFix.fix(c.OS, "")
	default:
		kex.Found = sprintf("%s is offered for %s", m.Kex, m.Host)
		if first, _, _ := strings.Cut(algorithms, ","); first != m.Kex {
			kex.note("%s is offered, but %s comes first, so a server supporting both may pick it", m.Kex, first)
		}
	}
	return []Result{version, kex}
}

// configValue is the value of key in ssh -G output, one "key value" per
// line.
func configValue(config, key string) string {
	for _, line := range strings.Split(config, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimLeft(s, "\r\n")
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimRight(line, "\r")
}
