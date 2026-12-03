package workstation

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

//go:embed manifest.yaml
var embeddedManifest []byte

// PerOS is a command or instruction keyed by GOOS.
type PerOS map[string]string

// Manifest is what a workstation must meet: the minimums and the fix for
// each check, per OS.
type Manifest struct {
	GoBinaries GoBinaries `json:"goBinaries"`
	OpenSSH    OpenSSH    `json:"openssh"`
	TLS        TLS        `json:"tls"`
	Teleport   Teleport   `json:"teleport"`
	VPN        VPN        `json:"vpn"`
	CloudCLIs  CloudCLIs  `json:"cloudCLIs"`
	SSHKeys    SSHKeys    `json:"sshKeys"`
	// Environment is the check for credentials in the environment.
	Environment Environment `json:"environment"`
}

type GoBinaries struct {
	MinGoVersion string `json:"minGoVersion"`
	Tools        []Tool `json:"tools"`
}

// Tool is a CLI looked up on PATH.
type Tool struct {
	Name string `json:"name"`
	// MinGoVersion overrides [GoBinaries.MinGoVersion].
	MinGoVersion string `json:"minGoVersion,omitempty"`
	// MinVersion is the tool's own version the first copy on PATH must meet:
	// read from its build information or, when that has none, from the
	// output of the tool run with VersionArgs.
	MinVersion  string   `json:"minVersion,omitempty"`
	VersionArgs []string `json:"versionArgs,omitempty"`
	Install     PerOS    `json:"install,omitempty"`
	Docs        string   `json:"docs,omitempty"`
}

type OpenSSH struct {
	MinVersion string `json:"minVersion"`
	Kex        string `json:"kex"`
	Host       string `json:"host"`
	Install    PerOS  `json:"install"`
	ConfigFix  PerOS  `json:"configFix"`
}

type TLS struct {
	MinOpenSSLVersion string   `json:"minOpenSSLVersion"`
	OpenSSL           PathTool `json:"openssl"`
	Curl              PathTool `json:"curl"`
	GitHTTPS          PerOS    `json:"gitHTTPS"`
}

// PathTool is installed with Install and then put first on PATH: BinDir, a
// shell expression, in the profile of the user's shell.
type PathTool struct {
	Install PerOS `json:"install"`
	BinDir  PerOS `json:"binDir,omitempty"`
}

type Teleport struct {
	PingURL string `json:"pingURL"`
	// Update is the fix when the cluster updates client tools.
	Update PerOS `json:"update"`
	// Install and Instructions put the cluster's client version in place
	// when it does not; {version} is that version.
	Install      PerOS `json:"install"`
	Instructions PerOS `json:"instructions"`
}

type VPN struct {
	MinOpenSSLVersion string      `json:"minOpenSSLVersion"`
	Tunnelblick       Tunnelblick `json:"tunnelblick"`
	OpenVPN           OpenVPN     `json:"openvpn"`
}

type Tunnelblick struct {
	App        string `json:"app"`
	MinVersion string `json:"minVersion"`
	Install    PerOS  `json:"install"`
	BuildFix   PerOS  `json:"buildFix"`
}

type OpenVPN struct {
	Instructions PerOS `json:"instructions"`
}

type CloudCLIs struct {
	MinOpenSSLVersion string `json:"minOpenSSLVersion"`
	Tools             []Tool `json:"tools"`
}

type SSHKeys struct {
	MinRSABits    int        `json:"minRSABits"`
	GitHubKeyType string     `json:"gitHubKeyType"`
	HybridKeyType string     `json:"hybridKeyType"`
	GitHubKeys    GitHubKeys `json:"gitHubKeys"`
}

// Environment says which environment variables hold credentials.
type Environment struct {
	// Formats are credential formats, matched against every value.
	Formats []CredentialFormat `json:"formats"`
	// Names is a regular expression of names a credential goes by, for a
	// value in no known format.
	Names string `json:"names"`
	// IgnoreNames are variables that hold no credential of the person's.
	IgnoreNames []string `json:"ignoreNames"`
	// MinLength is the shortest value judged by its name.
	MinLength int `json:"minLength"`
	// References are prefixes of values that point at a secret instead of
	// holding it (op://).
	References []string `json:"references"`
	// Wrappers are programs that run a command with the secrets they
	// resolve in its environment: under one, the check is skipped.
	Wrappers []string `json:"wrappers"`
	// Fix is what to do, per OS; Instead what a variable is replaced
	// with, by its name.
	Fix     PerOS             `json:"fix"`
	Instead map[string]string `json:"instead"`
}

// CredentialFormat is a credential's format: a regular expression of its
// value.
type CredentialFormat struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// GitHubKeys are the API paths of a user's public SSH keys.
type GitHubKeys struct {
	Authentication string `json:"authentication"`
	Signing        string `json:"signing"`
}

// DefaultManifest is the manifest released with this devctl.
func DefaultManifest() (Manifest, error) {
	return ParseManifest(embeddedManifest)
}

// ParseManifest reads a manifest, refusing unknown fields and versions that
// do not parse.
func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	if err := yaml.UnmarshalStrict(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("parsing the workstation manifest: %w", err)
	}
	return m, m.validate()
}

func (m Manifest) validate() error {
	var errs []error
	version := func(field, v string) {
		if _, ok := parseVersion(v); !ok {
			errs = append(errs, fmt.Errorf("%s: %q is not a version", field, v))
		}
	}
	version("goBinaries.minGoVersion", m.GoBinaries.MinGoVersion)
	for _, t := range m.GoBinaries.Tools {
		if t.Name == "" {
			errs = append(errs, errors.New("goBinaries.tools: a tool without a name"))
		}
		if t.MinGoVersion != "" {
			version("goBinaries.tools["+t.Name+"].minGoVersion", t.MinGoVersion)
		}
		if t.MinVersion != "" {
			version("goBinaries.tools["+t.Name+"].minVersion", t.MinVersion)
		}
		if len(t.Install) == 0 && t.Docs == "" {
			errs = append(errs, fmt.Errorf("goBinaries.tools[%s]: neither install nor docs", t.Name))
		}
	}
	version("openssh.minVersion", m.OpenSSH.MinVersion)
	version("tls.minOpenSSLVersion", m.TLS.MinOpenSSLVersion)
	version("vpn.minOpenSSLVersion", m.VPN.MinOpenSSLVersion)
	version("vpn.tunnelblick.minVersion", m.VPN.Tunnelblick.MinVersion)
	version("cloudCLIs.minOpenSSLVersion", m.CloudCLIs.MinOpenSSLVersion)
	if m.OpenSSH.Kex == "" || m.OpenSSH.Host == "" {
		errs = append(errs, errors.New("openssh: kex and host are required"))
	}
	if m.Teleport.PingURL == "" {
		errs = append(errs, errors.New("teleport.pingURL is required"))
	}
	for goos, cmd := range m.Teleport.Install {
		if !strings.Contains(cmd, "{version}") {
			errs = append(errs, fmt.Errorf("teleport.install.%s has no {version}", goos))
		}
	}
	if m.SSHKeys.MinRSABits <= 0 {
		errs = append(errs, errors.New("sshKeys.minRSABits must be positive"))
	}
	if m.SSHKeys.GitHubKeyType == "" || m.SSHKeys.HybridKeyType == "" {
		errs = append(errs, errors.New("sshKeys: gitHubKeyType and hybridKeyType are required"))
	}
	for _, p := range []string{m.SSHKeys.GitHubKeys.Authentication, m.SSHKeys.GitHubKeys.Signing} {
		if !strings.Contains(p, "{login}") {
			errs = append(errs, fmt.Errorf("sshKeys.gitHubKeys: %q has no {login}", p))
		}
	}
	for _, f := range m.Environment.Formats {
		if _, err := regexp.Compile(f.Pattern); err != nil || f.Name == "" || f.Pattern == "" {
			errs = append(errs, fmt.Errorf("environment.formats[%s]: a name and a pattern that compiles are required", f.Name))
		}
	}
	if _, err := regexp.Compile(m.Environment.Names); err != nil || m.Environment.Names == "" {
		errs = append(errs, errors.New("environment.names: a pattern that compiles is required"))
	}
	if m.Environment.MinLength <= 0 {
		errs = append(errs, errors.New("environment.minLength must be positive"))
	}
	return errors.Join(errs...)
}

// fix is the command or instruction for goos, or a pointer to docs when
// there is none for it.
func (p PerOS) fix(goos, docs string) string {
	if s := p[goos]; s != "" {
		return s
	}
	if docs != "" {
		return "see " + docs
	}
	return ""
}
