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

	path, stdout, stderr, err := c.runFirst(ctx, "ssh", "-V")
	if errors.Is(err, errNotFound) {
		return []Result{
			skipped(KindOpenSSH, KindOpenSSH, "OpenSSH", "ssh is not on PATH"),
			skipped(KindSSHKex, KindSSHKex, "SSH key exchange", "ssh is not on PATH"),
		}
	}

	version := newResult(KindOpenSSH, KindOpenSSH, "OpenSSH")
	version.Path = path
	banner := strings.TrimSpace(firstLine(stderr + stdout))
	switch v, ok := parseVersion(banner); {
	case err != nil:
		version.Found = sprintf("%s: ssh -V failed: %v", path, err)
		version.problem(StatusFail, "ssh -V failed, so its version is unknown.")
		version.install(m.Install, c.OS, "")
	case !ok:
		version.Found = sprintf("%s: %s", path, banner)
		version.problem(StatusFail, "ssh -V printed no OpenSSH version (%q), so whether it is %s or newer is unknown.", banner, m.MinVersion)
		version.install(m.Install, c.OS, "")
	case !atLeast(banner, m.MinVersion):
		version.Found = sprintf("%s: %s", path, banner)
		version.problem(StatusFail, "OpenSSH %s is older than the required %s.", v, m.MinVersion)
		version.install(m.Install, c.OS, "")
	default:
		version.Found = sprintf("%s: %s", path, banner)
	}

	kex := newResult(KindSSHKex, KindSSHKex, "SSH key exchange")
	kex.Path = path
	supported, _, err := c.Run(ctx, path, "-Q", "kex")
	if err != nil {
		kex.Found = sprintf("ssh -Q kex failed: %v", err)
		kex.problem(StatusFail, "ssh -Q kex failed, so whether it supports %s is unknown.", m.Kex)
		kex.install(m.Install, c.OS, "")
		return []Result{version, kex}
	}
	if !slices.Contains(strings.Fields(supported), m.Kex) {
		kex.Found = sprintf("%s does not support %s", path, m.Kex)
		kex.problem(StatusFail, "This ssh has no hybrid post-quantum key exchange (%s).", m.Kex)
		kex.install(m.Install, c.OS, "")
		return []Result{version, kex}
	}
	config, _, err := c.Run(ctx, path, "-G", m.Host)
	if err != nil {
		kex.Found = sprintf("%s supports %s; ssh -G %s failed: %v", path, m.Kex, m.Host, err)
		kex.problem(StatusWarn, "ssh -G %s failed, so whether your configuration keeps %s is unknown.", m.Host, m.Kex)
		return []Result{version, kex}
	}
	algorithms := configValue(config, "kexalgorithms")
	switch {
	case !slices.Contains(strings.Split(algorithms, ","), m.Kex):
		kex.Found = sprintf("KexAlgorithms for %s: %s", m.Host, algorithms)
		kex.problem(StatusFail, "Your SSH configuration for %s leaves out the hybrid post-quantum key exchange %s.", m.Host, m.Kex)
		kex.instruct(m.ConfigFix.fix(c.OS, ""))
	default:
		kex.Found = sprintf("%s is offered for %s", m.Kex, m.Host)
		if first, _, _ := strings.Cut(algorithms, ","); first != m.Kex {
			kex.note("%s is offered, but %s comes first, so a server supporting both may pick it.", m.Kex, first)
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
