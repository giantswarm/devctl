package workstation

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// checkVPN checks the VPN client: Tunnelblick and the OpenVPN builds it
// uses on macOS, openvpn's OpenSSL on Linux.
func (c *Checker) checkVPN(ctx context.Context) Result {
	switch c.OS {
	case darwin:
		return c.checkTunnelblick(ctx)
	case "linux":
		return c.checkOpenVPN(ctx)
	}
	return skipped(KindVPN, KindVPN, "VPN client", "not checked on "+c.OS)
}

var opensslBuild = regexp.MustCompile(`openssl-(\d+(?:\.\d+)+)`)

func (c *Checker) checkTunnelblick(ctx context.Context) Result {
	m := c.Manifest.VPN
	app := m.Tunnelblick.App
	plist := filepath.Join(app, "Contents", "Info.plist")
	if _, err := os.Stat(plist); err != nil {
		return skipped(KindVPN, KindVPN, "Tunnelblick", "Tunnelblick is not installed at "+app)
	}
	r := newResult(KindVPN, KindVPN, "Tunnelblick")
	r.Path = app

	stdout, _, err := c.Run(ctx, "/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", plist)
	tunnelblick := strings.TrimSpace(stdout)
	switch {
	case err != nil:
		r.Found = sprintf("Tunnelblick: cannot read its version: %v", err)
		r.problem(StatusWarn, "The version of Tunnelblick is unknown.")
		r.install(m.Tunnelblick.Install, c.OS, "")
	case !atLeast(tunnelblick, m.Tunnelblick.MinVersion):
		r.Found = "Tunnelblick " + tunnelblick
		r.problem(StatusFail, "Tunnelblick %s is older than the required %s.", tunnelblick, m.Tunnelblick.MinVersion)
		r.install(m.Tunnelblick.Install, c.OS, "")
	default:
		r.Found = "Tunnelblick " + tunnelblick
	}

	target, err := os.Readlink(filepath.Join(app, "Contents", "Resources", "openvpn", "default"))
	switch build := opensslBuild.FindStringSubmatch(target); {
	case err != nil:
		r.problem(StatusWarn, "The default OpenVPN build is unknown (%v).", err)
	case build == nil:
		r.problem(StatusWarn, "The default OpenVPN build %s names no OpenSSL version.", filepath.Dir(target))
	case !atLeast(build[1], m.MinOpenSSLVersion):
		r.problem(StatusFail, "The default OpenVPN build %s uses OpenSSL %s, which has no post-quantum key exchange. Use a build with OpenSSL %s or newer.", filepath.Dir(target), build[1], m.MinOpenSSLVersion)
		r.install(m.Tunnelblick.Install, c.OS, "")
	default:
		r.Found += sprintf(", default OpenVPN build %s", filepath.Dir(target))
	}

	// A connection's "OpenVPN version" setting overrides the default.
	prefs, _, err := c.Run(ctx, "/usr/bin/defaults", "export", "net.tunnelblick.tunnelblick", "-")
	if err != nil {
		return r
	}
	values, err := plistStrings([]byte(prefs))
	if err != nil {
		r.note("Tunnelblick's preferences could not be read: %v.", err)
		return r
	}
	var names []string
	for key := range values {
		if strings.HasSuffix(key, "-openvpnVersion") {
			names = append(names, key)
		}
	}
	sort.Strings(names)
	for _, key := range names {
		connection := strings.TrimSuffix(key, "-openvpnVersion")
		value := values[key]
		if value == "" {
			continue
		}
		build := opensslBuild.FindStringSubmatch(value)
		switch {
		case build == nil:
			r.note("Connection %q uses OpenVPN version %q; check that it is an openssl-%s build.", connection, value, m.MinOpenSSLVersion)
		case !atLeast(build[1], m.MinOpenSSLVersion):
			r.problem(StatusFail, "Connection %q uses OpenVPN %s with OpenSSL %s, which has no post-quantum key exchange.", connection, value, build[1])
			r.instruct(m.Tunnelblick.BuildFix.fix(c.OS, ""))
		}
	}
	return r
}

func (c *Checker) checkOpenVPN(ctx context.Context) Result {
	minimum := c.Manifest.VPN.MinOpenSSLVersion
	path, stdout, stderr, err := c.runFirst(ctx, "openvpn", "--version")
	if errors.Is(err, errNotFound) {
		return skipped(KindVPN, KindVPN, "OpenVPN", "openvpn is not on PATH")
	}
	r := newResult(KindVPN, KindVPN, "OpenVPN")
	r.Path = path
	instructions := c.Manifest.VPN.OpenVPN.Instructions.fix(c.OS, "")
	// openvpn 2.5 and older exit 1 after printing their version.
	output := stdout + stderr
	library := ""
	for _, line := range strings.Split(output, "\n") {
		if _, after, ok := strings.Cut(line, "library versions:"); ok {
			library, _, _ = strings.Cut(strings.TrimSpace(after), ",")
			break
		}
	}
	if library == "" {
		r.Found = path + ": cannot tell its TLS library"
		if err != nil {
			r.Found += sprintf(" (%v)", err)
		}
		r.problem(StatusWarn, "openvpn's TLS library is unknown.")
		r.instruct(instructions)
		return r
	}
	lib, ok := tlsLibraryOK(library, minimum)
	r.Found = sprintf("%s: %s, %s", path, strings.TrimSpace(firstLine(output)), lib)
	if !ok {
		r.problem(StatusFail, "openvpn uses %s, which has no post-quantum key exchange. Use openvpn with OpenSSL %s or newer.", lib, minimum)
		r.instruct(instructions)
	}
	return r
}

// plistStrings reads the string values of the top-level dictionary of an
// XML property list; values of other types are skipped.
func plistStrings(b []byte) (map[string]string, error) {
	d := xml.NewDecoder(strings.NewReader(string(b)))
	d.Strict = false
	values := map[string]string{}
	depth := 0
	key := ""
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return values, nil
			}
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			// plist > dict is depth 2; its keys and values are depth 3.
			depth++
			if depth != 3 {
				continue
			}
			var text string
			switch t.Name.Local {
			case "key":
				if err := d.DecodeElement(&text, &t); err != nil {
					return nil, err
				}
				key = text
				depth--
			case "string":
				if err := d.DecodeElement(&text, &t); err != nil {
					return nil, err
				}
				if key != "" {
					values[key] = text
				}
				key = ""
				depth--
			default:
				key = ""
			}
		case xml.EndElement:
			depth--
		}
	}
}
