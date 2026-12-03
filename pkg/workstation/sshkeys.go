package workstation

import (
	"context"
	"crypto/rsa"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"
)

// checkSSHKeys lists the types of the keys in ~/.ssh/*.pub and in the agent,
// for information: RSA under the minimum and DSA are a warning, never a
// failure, since GitHub does not accept a post-quantum key yet.
func (c *Checker) checkSSHKeys(ctx context.Context) Result {
	r := newResult(KindSSHKeys, KindSSHKeys)
	minBits := c.Manifest.SSHKeys.MinRSABits

	files, _ := filepath.Glob(filepath.Join(c.Home, ".ssh", "*.pub"))
	sort.Strings(files)
	for _, file := range files {
		b, err := os.ReadFile(file) // #nosec G304 -- the user's own public keys
		if err != nil {
			continue
		}
		if k, ok := parseKey(b, file, minBits); ok {
			r.Keys = append(r.Keys, k)
		}
	}

	agent := "no agent"
	if ssh := c.lookPath("ssh-add"); ssh != "" {
		stdout, _, err := c.Run(ctx, ssh, "-L")
		// ssh-add -L exits 1 for an agent without keys, 2 without an agent.
		if err == nil {
			agent = "agent"
			for _, line := range strings.Split(stdout, "\n") {
				if k, ok := parseKey([]byte(line), "agent", minBits); ok {
					r.Keys = append(r.Keys, k)
				}
			}
		} else if strings.Contains(stdout, "no identities") {
			agent = "agent without keys"
		}
	}

	count := map[string]int{}
	var order []string
	weak := 0
	for _, k := range r.Keys {
		label := k.Type
		if k.Bits > 0 && strings.Contains(k.Type, "rsa") {
			label = sprintf("%s %d", k.Type, k.Bits)
		}
		if count[label] == 0 {
			order = append(order, label)
		}
		count[label]++
		if k.Weak {
			weak++
			r.note("%s: %s key %s is weak: replace it", k.Source, label, k.Fingerprint)
		}
	}
	parts := []string{}
	for _, label := range order {
		parts = append(parts, sprintf("%d× %s", count[label], label))
	}
	if len(parts) == 0 {
		parts = append(parts, "no keys")
	}
	r.Found = sprintf("%s (%d files, %s)", strings.Join(parts, ", "), len(files), agent)
	if weak > 0 {
		r.raise(StatusWarn)
		r.Fix = c.Manifest.SSHKeys.Fix.fix(c.OS, "")
	}
	return r
}

func parseKey(line []byte, source string, minRSABits int) (Key, bool) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey(line)
	if err != nil {
		return Key{}, false
	}
	k := Key{Source: source, Type: pub.Type(), Fingerprint: ssh.FingerprintSHA256(pub)}
	key := pub
	if cert, ok := pub.(*ssh.Certificate); ok {
		k.Certificate = true
		key = cert.Key
	}
	if ck, ok := key.(ssh.CryptoPublicKey); ok {
		if rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok {
			k.Bits = rk.N.BitLen()
		}
	}
	// A certificate's key is issued by its CA, and replaced with it.
	if !k.Certificate {
		k.Weak = (k.Bits > 0 && k.Bits < minRSABits) || key.Type() == ssh.KeyAlgoDSA //nolint:staticcheck // DSA is what we flag
	}
	return k, true
}
