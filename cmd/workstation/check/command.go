package check

import (
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/internal/versiongate"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/workstation"
)

const (
	name        = "check"
	description = "Check this machine's tools for post-quantum key exchange and print what to update, and how."
	long        = `Check this machine against the manifest released with devctl: whether the
tools that connect to Giant Swarm infrastructure offer hybrid post-quantum
key exchange (X25519MLKEM768 for TLS, mlkem768x25519-sha256 for SSH), and
which ones to update and how, on this OS.

Checks:

  go-binary/<tool>  every copy of each CLI on PATH, its Go version read from
                    its build information without running it; the first
                    copy must be built with Go 1.24 or newer, and shadowed
                    older copies are flagged
  openssh           ssh -V is OpenSSH 10.4 or newer
  openssh-kex       ssh offers mlkem768x25519-sha256 and the configuration
                    for github.com does not drop it
  openssl           the openssl first on PATH is OpenSSL 3.5 or newer
  curl              the TLS library behind curl
  git-https         macOS: whether git's HTTPS helper links the system
                    libcurl (LibreSSL)
  teleport          tsh's major and minor version match the cluster's
  vpn               Tunnelblick and its OpenVPN builds (macOS), openvpn's
                    OpenSSL (Linux)
  cloud-cli/<tool>  best effort: the OpenSSL of the Python behind aws and az
  ssh-keys          information: the key types in ~/.ssh/*.pub and the
                    agent, RSA under 3072 bits flagged

Each check is ok, warn, fail or skipped (not installed, or not applicable on
this OS). Every warn and fail names the command, or the steps, that fix it.

The command is read-only: it never installs, changes or deletes anything. It
runs the tools it checks only to print their versions. No results leave the
machine; the only request it makes, besides devctl's own version check, is to
the Teleport cluster's public ping endpoint for its version.

Output: a table, or with --output json one JSON document (see
docs/workstation.md for its schema).

Exit codes:
  0  no check failed (warnings allowed)
  1  at least one check failed
  7  a wrong call (an unknown --output, an argument), or devctl is
     outdated: the reason says which; run devctl version update for the
     latter

Examples:
  devctl workstation check
  devctl workstation check --output json`
)

type Config struct {
	Stderr io.Writer
	Stdout io.Writer
}

func New(config Config) (*cobra.Command, error) {
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	if config.Stdout == nil {
		config.Stdout = os.Stdout
	}

	f := &flag{}
	r := &runner{
		flag:   f,
		stdout: config.Stdout,
		stderr: config.Stderr,
		gate:   versiongate.Check,
		newChecker: func() (*workstation.Checker, error) {
			m, err := workstation.DefaultManifest()
			if err != nil {
				return nil, err
			}
			return workstation.New(m), nil
		},
	}

	c := &cobra.Command{
		Use:   name,
		Short: description,
		Long:  long,
		// Arguments, flags and the version check are judged by the runner:
		// exit 7, with the document under --output json.
		Args:        cobra.ArbitraryArgs,
		RunE:        r.Run,
		Annotations: agentcli.AgentFacing(),
	}
	c.SetFlagErrorFunc(r.FlagError)
	f.Init(c)

	return c, nil
}
