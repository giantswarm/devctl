package workstation

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// checkOpenSSL checks that the openssl first on PATH is OpenSSL at the
// minimum: the first release with ML-KEM.
func (c *Checker) checkOpenSSL(ctx context.Context) Result {
	minimum := c.Manifest.TLS.MinOpenSSLVersion
	path, stdout, _, err := c.runFirst(ctx, "openssl", "version")
	if errors.Is(err, errNotFound) {
		return skipped(KindOpenSSL, KindOpenSSL, "openssl", "openssl is not on PATH")
	}
	r := newResult(KindOpenSSL, KindOpenSSL, "openssl")
	r.Path = path
	line := strings.TrimSpace(firstLine(stdout))
	if err != nil {
		r.Found = sprintf("%s: openssl version failed: %v", path, err)
		r.problem(StatusFail, "openssl version failed, so its TLS library is unknown.")
		c.installOnPath(&r, c.Manifest.TLS.OpenSSL)
		return r
	}
	// OpenSSL 3 prints the library it runs with in parentheses, the same as
	// the program's unless they were built apart: that one does the TLS.
	program, library, _ := strings.Cut(line, "(Library:")
	programLib, _ := tlsLibraryOK(program, minimum)
	r.Found = path + ": " + programLib
	banner := program
	if library = strings.TrimSuffix(strings.TrimSpace(library), ")"); library != "" {
		banner = library
		if libraryLib, _ := tlsLibraryOK(library, minimum); libraryLib != programLib {
			r.Found += ", library " + libraryLib
		}
	}
	if lib, ok := tlsLibraryOK(banner, minimum); !ok {
		r.problem(StatusFail, "This openssl is %s, which has no post-quantum key exchange. Use OpenSSL %s or newer.", c.describeLibrary(path, lib), minimum)
		c.installOnPath(&r, c.Manifest.TLS.OpenSSL)
	}
	return r
}

// checkCurl reports the TLS library behind the curl first on PATH.
func (c *Checker) checkCurl(ctx context.Context) Result {
	minimum := c.Manifest.TLS.MinOpenSSLVersion
	path, stdout, _, err := c.runFirst(ctx, "curl", "-V")
	if errors.Is(err, errNotFound) {
		return skipped(KindCurl, KindCurl, "curl", "curl is not on PATH")
	}
	r := newResult(KindCurl, KindCurl, "curl")
	r.Path = path
	if err != nil {
		r.Found = sprintf("%s: curl -V failed: %v", path, err)
		r.problem(StatusWarn, "curl -V failed, so its TLS library is unknown.")
		return r
	}
	lib := curlTLSLibrary(firstLine(stdout))
	if lib == "" {
		r.Found = path + ": cannot tell its TLS library"
		r.problem(StatusWarn, "curl's TLS library is unknown. Use curl with OpenSSL %s or newer.", minimum)
		c.installOnPath(&r, c.Manifest.TLS.Curl)
		return r
	}
	r.Found = path + ": " + lib
	if name, ok := tlsLibraryOK(lib, minimum); !ok {
		r.problem(StatusWarn, "This version of curl is insecure, as it uses %s. Use curl with OpenSSL %s or newer.", c.describeLibrary(path, name), minimum)
		c.installOnPath(&r, c.Manifest.TLS.Curl)
	}
	return r
}

// describeLibrary names a TLS library for a person: the one macOS ships
// as "the macOS LibreSSL".
func (c *Checker) describeLibrary(path, lib string) string {
	if c.OS == darwin && strings.HasPrefix(lib, "LibreSSL") && strings.HasPrefix(path, "/usr/bin/") {
		return "the macOS LibreSSL"
	}
	return lib
}

// tlsLibraryOK reports whether a library banner ("OpenSSL 3.5.1",
// "OpenSSL/3.5.1", "LibreSSL/3.3.6") is OpenSSL at minimum or newer, or
// BoringSSL or AWS-LC, which offer X25519MLKEM768. The name returned is the
// library as found.
func tlsLibraryOK(banner, minimum string) (string, bool) {
	name, rest, _ := strings.Cut(strings.TrimSpace(banner), " ")
	if n, v, ok := strings.Cut(name, "/"); ok {
		name, rest = n, v
	}
	v, _ := parseVersion(rest)
	lib := strings.TrimSpace(name + " " + v.String())
	switch strings.ToLower(name) {
	case "openssl", "quictls":
		return lib, atLeast(v.String(), minimum)
	case "boringssl", "aws-lc":
		return lib, true
	}
	return lib, false
}

// curlTLSLibrary is the default TLS backend in curl -V's first line, the
// one not in parentheses: "curl 8.7.1 (x86_64-apple-darwin26.0)
// libcurl/8.7.1 (SecureTransport) LibreSSL/3.3.6 zlib/1.2.12" has LibreSSL.
func curlTLSLibrary(line string) string {
	backends := []string{"openssl", "libressl", "boringssl", "aws-lc", "quictls", "gnutls", "wolfssl", "mbedtls", "rustls", "schannel", "securetransport", "bearssl"}
	for _, field := range strings.Fields(line) {
		if strings.HasPrefix(field, "(") {
			continue
		}
		name, _, _ := strings.Cut(field, "/")
		for _, b := range backends {
			if strings.HasPrefix(strings.ToLower(name), b) {
				return field
			}
		}
	}
	return ""
}

// systemLibcurl is macOS's libcurl, built with LibreSSL.
const systemLibcurl = "/usr/lib/libcurl"

// checkGitHTTPS checks, on macOS, whether git's HTTPS helper links the
// system libcurl and so speaks TLS through LibreSSL. It's ok when git
// rewrites all of GitHub's HTTPS URLs to SSH.
func (c *Checker) checkGitHTTPS(ctx context.Context) Result {
	const title = "git over HTTPS"
	if c.OS != darwin {
		return skipped(KindGitHTTPS, KindGitHTTPS, title, "only checked on macOS")
	}
	git := c.lookPath("git")
	if git == "" {
		return skipped(KindGitHTTPS, KindGitHTTPS, title, "git is not on PATH")
	}
	// Apple's /usr/bin/git is a shim: without the Command Line Tools,
	// running it opens their installer.
	if git == "/usr/bin/git" {
		if _, _, err := c.Run(ctx, "/usr/bin/xcode-select", "-p"); err != nil {
			return skipped(KindGitHTTPS, KindGitHTTPS, title, "/usr/bin/git: the Command Line Tools are not installed")
		}
	}
	r := newResult(KindGitHTTPS, KindGitHTTPS, title)
	r.Path = git
	execPath, _, err := c.Run(ctx, git, "--exec-path")
	if err != nil {
		r.Found = sprintf("%s: git --exec-path failed: %v", git, err)
		r.problem(StatusWarn, "git --exec-path failed, so the TLS library git uses for HTTPS is unknown.")
		return r
	}
	helper := filepath.Join(strings.TrimSpace(execPath), "git-remote-https")
	libs, err := c.ImportedLibraries(helper)
	if err != nil {
		r.Found = sprintf("%s: cannot read the libraries it links: %v", helper, err)
		r.problem(StatusWarn, "The TLS library git uses for HTTPS is unknown.")
		return r
	}
	for _, lib := range libs {
		if !strings.Contains(lib, "libcurl") {
			continue
		}
		r.Found = sprintf("%s links %s", helper, lib)
		if !strings.HasPrefix(lib, systemLibcurl) {
			return r
		}
		rewritten, err := c.gitHubRewrite(ctx, git)
		if err == nil && isSSHURL(rewritten) {
			r.note("git rewrites GitHub's HTTPS URLs to SSH (url.<base>.insteadOf): %s becomes %s.", gitHubProbeURL, redactUserinfo(rewritten))
			r.note("HTTPS remotes on other hosts still use the macOS LibreSSL.")
			return r
		}
		r.problem(StatusWarn, "git uses the macOS LibreSSL for HTTPS, which is insecure. Use SSH remotes for GitHub.")
		r.install(c.Manifest.TLS.GitHTTPS, c.OS, "")
		switch {
		case err != nil:
			r.note("Whether git rewrites GitHub's HTTPS URLs is unknown: %v.", err)
		case rewritten == gitHubProbeURL:
			r.note("No url.<base>.insteadOf rule for all of https://github.com/ applies outside a repository; a rule for one organisation, in a repository or in an includeIf doesn't count.")
		default:
			r.note("git rewrites GitHub's HTTPS URLs, but not to SSH: %s becomes %s.", gitHubProbeURL, redactUserinfo(rewritten))
			r.instruct(`Before you run the command: if a url.<base>.insteadOf rule for exactly https://github.com/ is set, remove it first, because git keeps the first of two rules for the same URL. A rule for a shorter prefix, such as https://, can stay; git prefers the longest match. git config --show-origin --get-regexp '^url\..*\.insteadof$' shows the rules and where they are.`)
		}
		return r
	}
	r.Found = helper + " links no libcurl"
	return r
}

// gitHubProbeURL is the GitHub HTTPS URL git's url.<base>.insteadOf rules
// are applied to. It's in no organisation anyone has a rule for, so only a
// rule for all of GitHub, the fix this check suggests, rewrites it.
const gitHubProbeURL = "https://github.com/example/example"

// gitHubRewrite is the URL git turns gitHubProbeURL into. git ls-remote
// --get-url only prints it and connects to nothing. It runs in /, outside
// any repository, so the user's and the system's configuration count, and
// any the environment sets (GIT_CONFIG_*), but not a repository's own or an
// includeIf for the current directory, unless GIT_DIR names a repository.
func (c *Checker) gitHubRewrite(ctx context.Context, git string) (string, error) {
	out, stderr, err := c.Run(ctx, git, "-C", "/", "ls-remote", "--get-url", gitHubProbeURL)
	if err != nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr), "\n"); line != "" {
			// git's config errors quote keys and values, and an insteadOf
			// rule's key can hold a token as user:token@, in a form no
			// redaction can be sure to find; such a line is left out.
			if !strings.Contains(line, "@") {
				return "", fmt.Errorf("%w: %s", err, line)
			}
		}
		return "", err
	}
	rewritten := strings.TrimSpace(out)
	if rewritten == "" {
		return "", errors.New("git ls-remote --get-url printed no URL")
	}
	return rewritten, nil
}

// isSSHURL reports whether git reaches u over SSH: ssh://, git+ssh:// and
// ssh+git:// URLs, and the scp-like [user@]host:path, which has no :// and
// a colon before the first slash. git matches schemes case-sensitively, and
// sends <transport>::<address> to a remote helper, not to SSH.
func isSSHURL(u string) bool {
	for _, scheme := range []string{"ssh://", "git+ssh://", "ssh+git://"} {
		if strings.HasPrefix(u, scheme) {
			return true
		}
	}
	if strings.Contains(u, "://") {
		return false
	}
	colon := strings.Index(u, ":")
	slash := strings.Index(u, "/")
	if colon <= 0 || (slash >= 0 && slash < colon) {
		return false
	}
	return !strings.HasPrefix(u[colon:], "::")
}

// redactUserinfo hides the user and password of a scheme://user:pass@host
// URL, where an insteadOf rule may keep a token; git@ stays. A password with
// a raw / in it isn't found, as git would read the URL's host from it too.
func redactUserinfo(u string) string {
	i := strings.Index(u, "://")
	if i < 0 {
		return u
	}
	rest := u[i+3:]
	host := rest
	if slash := strings.Index(rest, "/"); slash >= 0 {
		host = rest[:slash]
	}
	at := strings.LastIndex(host, "@")
	if at < 0 || host[:at] == "git" {
		return u
	}
	return u[:i+3] + "***" + rest[at:]
}

// installOnPath adds t's install and the command that puts its directory
// first on PATH, once, in the profile of the user's shell; for a shell it
// does not know, the text that asks for it.
func (c *Checker) installOnPath(r *Result, t PathTool) {
	r.install(t.Install, c.OS, "")
	dir := t.BinDir[c.OS]
	if dir == "" {
		return
	}
	var profile string
	switch filepath.Base(c.Getenv("SHELL")) {
	case "zsh":
		profile = "~/.zshrc"
	case "bash":
		profile = "~/.bashrc"
		if c.OS == darwin {
			profile = "~/.bash_profile"
		}
	case "fish":
		r.run("fish_add_path " + dir)
		return
	default:
		r.instruct(sprintf("Then put %s first on PATH in your shell's profile, and open a new shell.", dir))
		return
	}
	line := `export PATH="` + dir + `:$PATH"`
	r.run(sprintf("grep -qsF %s %s || echo %s >> %s", posixQuote(dir), profile, posixQuote(line), profile))
	r.instruct("Then open a new shell.")
}
