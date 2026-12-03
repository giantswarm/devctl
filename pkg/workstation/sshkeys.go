package workstation

import (
	"context"
	"crypto/rsa"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"
)

// GitHub key uses, as [Key.GitHub] reports them.
const (
	GitHubAuthentication = "authentication"
	GitHubSigning        = "signing"
	GitHubBoth           = "both"
)

// checkSSHKeys lists the keys in ~/.ssh/*.pub and in the agent, and asks
// for weak ones (RSA under the minimum, DSA) to be replaced: a key
// registered on the user's GitHub account with an Ed25519 key, as GitHub
// does not accept a post-quantum key yet, any other with a hybrid
// post-quantum key. Never a failure.
func (c *Checker) checkSSHKeys(ctx context.Context) Result {
	r := newResult(KindSSHKeys, KindSSHKeys, "SSH keys")
	m := c.Manifest.SSHKeys

	files, _ := filepath.Glob(filepath.Join(c.Home, ".ssh", "*.pub"))
	sort.Strings(files)
	fileOf := map[string]string{}
	for _, file := range files {
		b, err := os.ReadFile(file) // #nosec G304 -- the user's own public keys
		if err != nil {
			continue
		}
		if k, ok := parseKey(b, file, m.MinRSABits); ok {
			k.File = file
			fileOf[k.Fingerprint] = file
			r.Keys = append(r.Keys, k)
		}
	}

	agent := "no agent"
	if sshAdd := c.lookPath("ssh-add"); sshAdd != "" {
		stdout, _, err := c.Run(ctx, sshAdd, "-L")
		// ssh-add -L exits 1 for an agent without keys, 2 without an agent.
		if err == nil {
			agent = "agent"
			for _, line := range strings.Split(stdout, "\n") {
				if k, ok := parseKey([]byte(line), "agent", m.MinRSABits); ok {
					if file := fileOf[k.Fingerprint]; file != "" {
						k.File = file
					}
					r.Keys = append(r.Keys, k)
				}
			}
		} else if strings.Contains(stdout, "no identities") {
			agent = "agent without keys"
		}
	}
	r.Found = sprintf("%s (%d files, %s)", describeKeys(r.Keys), len(files), agent)

	// A key whose certificate is in the agent (tsh login's) is issued and
	// replaced with its certificate: not the user's to replace.
	certified := map[string]bool{}
	for _, k := range r.Keys {
		if k.Certificate {
			certified[k.Fingerprint] = true
		}
	}
	for i := range r.Keys {
		if certified[r.Keys[i].Fingerprint] {
			r.Keys[i].Certified = true
			r.Keys[i].Weak = false
		}
	}

	// One finding per weak key, whether it is in a file, the agent or both.
	var weak []Key
	seen := map[string]bool{}
	for _, k := range r.Keys {
		if k.Weak && !seen[k.Fingerprint] {
			seen[k.Fingerprint] = true
			weak = append(weak, k)
		}
	}
	if len(weak) == 0 {
		return r
	}

	account, err := c.readGitHubKeys(ctx)
	known := err == nil
	if known {
		for i := range r.Keys {
			r.Keys[i].GitHub = account.use(r.Keys[i].Fingerprint)
		}
	} else {
		r.note("Your GitHub keys could not be read (%v), so whether these keys are used for GitHub is unknown.", err)
	}

	var gitHubAuth, gitHubSigning, other, unknown bool
	for _, k := range weak {
		use := account.use(k.Fingerprint)
		name := c.tilde(k.File)
		switch {
		case name != "":
		case k.Comment != "":
			name = sprintf("The key %q in the agent", k.Comment)
		default:
			name = "A key in the agent (" + k.Fingerprint + ")"
		}
		switch {
		case !known:
			unknown = true
			r.problem(StatusWarn, "%s: %s. Replace it with a hybrid post-quantum key, or with an Ed25519 key if you use it for GitHub.", name, describeWeak(k))
		case use == "":
			other = true
			r.problem(StatusWarn, "%s: %s, not registered on GitHub. Replace it with a hybrid post-quantum key.", name, describeWeak(k))
		default:
			gitHubAuth = gitHubAuth || use != GitHubSigning
			gitHubSigning = gitHubSigning || use != GitHubAuthentication
			r.problem(StatusWarn, "%s: %s, %s. Replace it with an Ed25519 key: GitHub doesn't accept post-quantum keys yet.", name, describeWeak(k), describeUse(use))
		}
	}

	var texts []string
	if gitHubAuth || gitHubSigning {
		texts = append(texts, c.replaceGitHubKeys(&r, account, weak, gitHubAuth, gitHubSigning)...)
	}
	if other || unknown {
		texts = append(texts, c.replaceOtherKeys(ctx, &r, unknown)...)
	}
	r.instruct(strings.Join(texts, " "))
	return r
}

// replaceGitHubKeys adds the commands that make an Ed25519 key, register it
// on GitHub for what the weak keys were used for, and delete the weak
// authentication keys there.
func (c *Checker) replaceGitHubKeys(r *Result, account gitHubAccount, weak []Key, auth, signing bool) []string {
	m := c.Manifest.SSHKeys
	name := "id_" + m.GitHubKeyType
	public := c.sshFile(name + ".pub")
	existing := ""
	if b, err := os.ReadFile(filepath.Join(c.Home, ".ssh", name+".pub")); err == nil { // #nosec G304 -- the user's own public key
		if k, ok := parseKey(b, "", m.MinRSABits); ok {
			existing = account.use(k.Fingerprint)
		}
	}
	c.makeKey(r, m.GitHubKeyType, name)

	// gh's default login has neither scope these commands need.
	var gh, scopes []string
	if auth && existing != GitHubAuthentication && existing != GitHubBoth {
		gh = append(gh, "gh ssh-key add "+public)
		scopes = append(scopes, "admin:public_key")
	}
	if signing && existing != GitHubSigning && existing != GitHubBoth {
		gh = append(gh, "gh ssh-key add "+public+" --type signing")
		scopes = append(scopes, "admin:ssh_signing_key")
	}
	var deletes, texts []string
	for _, k := range weak {
		if id, ok := account.authentication[k.Fingerprint]; ok {
			deletes = append(deletes, sprintf("gh ssh-key delete %d", id))
			scopes = append(scopes, "admin:public_key")
		}
		if _, ok := account.signing[k.Fingerprint]; ok && len(texts) == 0 {
			texts = append(texts, "Then delete the old signing key at https://github.com/settings/keys.")
		}
	}
	if len(scopes) > 0 {
		slices.Sort(scopes)
		refresh := "gh auth refresh -h github.com"
		for _, s := range slices.Compact(scopes) {
			refresh += " -s " + s
		}
		r.run(refresh)
		texts = append([]string{sprintf("The gh commands act on the GitHub account gh is signed in to, which must be %s.", account.login)}, texts...)
	}
	r.run(gh...)
	if signing {
		r.run("git config --global user.signingkey " + public)
	}
	r.run(deletes...)
	return texts
}

// replaceOtherKeys adds the command that makes a hybrid key, or an Ed25519
// key when this ssh cannot make one.
func (c *Checker) replaceOtherKeys(ctx context.Context, r *Result, unknown bool) []string {
	m := c.Manifest.SSHKeys
	keyType := m.HybridKeyType
	var texts []string
	if !c.sshSupportsKey(ctx, "ssh-"+keyType) {
		keyType = m.GitHubKeyType
		texts = append(texts, sprintf("This ssh can't make post-quantum keys: update OpenSSH (see the OpenSSH check) for %s keys.", m.HybridKeyType))
	}
	name := "id_" + strings.ReplaceAll(keyType, "-", "_")
	c.makeKey(r, keyType, name)
	texts = append(texts, sprintf("Authorize %s where the old key is authorized, then remove the old key.", c.sshFile(name+".pub")))
	if keyType == m.HybridKeyType {
		texts = append(texts, sprintf("The servers must run an OpenSSH that accepts ssh-%s.", keyType))
	}
	if unknown {
		texts = append(texts, sprintf("For a key you use with GitHub, make an %s key instead: GitHub doesn't accept post-quantum keys yet.", m.GitHubKeyType))
	}
	return texts
}

// makeKey adds what puts ~/.ssh/<name>.pub in place: ssh-keygen when there
// is neither the key nor its .pub, the .pub from the key when only that is
// missing. A .pub without its key may be one an agent holds: it is used.
func (c *Checker) makeKey(r *Result, keyType, name string) {
	dir := filepath.Join(c.Home, ".ssh")
	if _, err := os.Stat(filepath.Join(dir, name+".pub")); err == nil {
		return
	}
	private, public := c.sshFile(name), c.sshFile(name+".pub")
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		r.run("ssh-keygen -t " + keyType + " -f " + private)
		return
	}
	if c.OS == "windows" {
		r.run("ssh-keygen -y -f " + private + " | Set-Content -Encoding ascii " + public)
		return
	}
	r.run("ssh-keygen -y -f " + private + " > " + public)
}

// sshSupportsKey reports whether the ssh first on PATH knows keyType.
func (c *Checker) sshSupportsKey(ctx context.Context, keyType string) bool {
	_, stdout, _, err := c.runFirst(ctx, "ssh", "-Q", "key")
	return err == nil && slices.Contains(strings.Fields(stdout), keyType)
}

// sshFile is a file in the user's .ssh directory as a command on this OS
// writes it.
func (c *Checker) sshFile(name string) string {
	if c.OS == "windows" {
		return `$env:USERPROFILE\.ssh\` + name
	}
	return "~/.ssh/" + name
}

// tilde writes a path under the home directory with ~.
func (c *Checker) tilde(path string) string {
	if c.Home != "" && strings.HasPrefix(path, c.Home+string(filepath.Separator)) {
		return "~" + strings.TrimPrefix(path, c.Home)
	}
	return path
}

func describeKeys(keys []Key) string {
	count := map[string]int{}
	var order []string
	for _, k := range keys {
		label := k.Type
		if k.Bits > 0 && strings.Contains(k.Type, "rsa") {
			label = sprintf("%s %d", k.Type, k.Bits)
		}
		if count[label] == 0 {
			order = append(order, label)
		}
		count[label]++
	}
	parts := []string{}
	for _, label := range order {
		parts = append(parts, sprintf("%d× %s", count[label], label))
	}
	if len(parts) == 0 {
		return "no keys"
	}
	return strings.Join(parts, ", ")
}

func describeWeak(k Key) string {
	if k.Bits > 0 {
		return sprintf("an RSA key of %d bits", k.Bits)
	}
	return "a DSA key"
}

func describeUse(use string) string {
	switch use {
	case GitHubAuthentication:
		return "used to sign in to GitHub"
	case GitHubSigning:
		return "used to sign commits on GitHub"
	}
	return "used to sign in to GitHub and to sign commits"
}

func parseKey(line []byte, source string, minRSABits int) (Key, bool) {
	pub, comment, _, _, err := ssh.ParseAuthorizedKey(line)
	if err != nil {
		return Key{}, false
	}
	key := pub
	k := Key{Source: source, Type: pub.Type()}
	if cert, ok := pub.(*ssh.Certificate); ok {
		k.Certificate = true
		key = cert.Key
	}
	// The key's fingerprint, a certificate's that of its key, as ssh-add -l
	// shows them.
	k.Fingerprint = ssh.FingerprintSHA256(key)
	// ssh-add names a key in the agent by its file; tsh by its cluster.
	if source == "agent" {
		k.Comment = comment
		if strings.Contains(comment, "/") || strings.Contains(comment, `\`) {
			k.File = comment
		}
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
