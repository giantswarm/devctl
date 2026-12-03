package workstation

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// checkOpenSSL checks that the openssl first on PATH is OpenSSL at the
// minimum: the first release with ML-KEM.
func (c *Checker) checkOpenSSL(ctx context.Context) Result {
	minimum := c.Manifest.TLS.MinOpenSSLVersion
	path, stdout, _, err := c.runFirst(ctx, "openssl", "version")
	if errors.Is(err, errNotFound) {
		return skipped(KindOpenSSL, KindOpenSSL, "openssl is not on PATH")
	}
	r := newResult(KindOpenSSL, KindOpenSSL)
	line := strings.TrimSpace(firstLine(stdout))
	if err != nil {
		r.raise(StatusFail)
		r.Found = sprintf("%s: openssl version failed: %v", path, err)
		r.Fix = c.Manifest.TLS.OpenSSL.fix(c.OS, "")
		return r
	}
	r.Found = path + ": " + line
	if lib, ok := tlsLibraryOK(line, minimum); !ok {
		r.raise(StatusFail)
		r.note("%s is not OpenSSL %s or newer, so it has no ML-KEM", lib, minimum)
		r.Fix = c.Manifest.TLS.OpenSSL.fix(c.OS, "")
	}
	return r
}

// checkCurl reports the TLS library behind the curl first on PATH.
func (c *Checker) checkCurl(ctx context.Context) Result {
	minimum := c.Manifest.TLS.MinOpenSSLVersion
	path, stdout, _, err := c.runFirst(ctx, "curl", "-V")
	if errors.Is(err, errNotFound) {
		return skipped(KindCurl, KindCurl, "curl is not on PATH")
	}
	r := newResult(KindCurl, KindCurl)
	if err != nil {
		r.raise(StatusWarn)
		r.Found = sprintf("%s: curl -V failed: %v", path, err)
		return r
	}
	lib := curlTLSLibrary(firstLine(stdout))
	if lib == "" {
		r.raise(StatusWarn)
		r.Found = path + ": cannot tell its TLS library"
		r.Fix = c.Manifest.TLS.Curl.fix(c.OS, "")
		return r
	}
	r.Found = path + ": " + lib
	if _, ok := tlsLibraryOK(lib, minimum); !ok {
		r.raise(StatusWarn)
		r.note("%s is not OpenSSL %s or newer; curl may offer no hybrid key exchange", lib, minimum)
		r.Fix = c.Manifest.TLS.Curl.fix(c.OS, "")
	}
	return r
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
// system libcurl and so speaks TLS through LibreSSL.
func (c *Checker) checkGitHTTPS(ctx context.Context) Result {
	if c.OS != "darwin" {
		return skipped(KindGitHTTPS, KindGitHTTPS, "only checked on macOS")
	}
	git := c.lookPath("git")
	if git == "" {
		return skipped(KindGitHTTPS, KindGitHTTPS, "git is not on PATH")
	}
	// Apple's /usr/bin/git is a shim: without the Command Line Tools,
	// running it opens their installer.
	if git == "/usr/bin/git" {
		if _, _, err := c.Run(ctx, "/usr/bin/xcode-select", "-p"); err != nil {
			return skipped(KindGitHTTPS, KindGitHTTPS, "/usr/bin/git: the Command Line Tools are not installed")
		}
	}
	r := newResult(KindGitHTTPS, KindGitHTTPS)
	execPath, _, err := c.Run(ctx, git, "--exec-path")
	if err != nil {
		r.raise(StatusWarn)
		r.Found = sprintf("%s: git --exec-path failed: %v", git, err)
		return r
	}
	helper := filepath.Join(strings.TrimSpace(execPath), "git-remote-https")
	libs, err := c.ImportedLibraries(helper)
	if err != nil {
		r.raise(StatusWarn)
		r.Found = sprintf("%s: cannot read the libraries it links: %v", helper, err)
		return r
	}
	for _, lib := range libs {
		if !strings.Contains(lib, "libcurl") {
			continue
		}
		r.Found = sprintf("%s links %s", helper, lib)
		if strings.HasPrefix(lib, systemLibcurl) {
			r.raise(StatusWarn)
			r.note("the system libcurl uses LibreSSL, so git over HTTPS offers no hybrid key exchange")
			r.Fix = c.Manifest.TLS.GitHTTPS.fix(c.OS, "")
		}
		return r
	}
	r.Found = helper + " links no libcurl"
	return r
}
