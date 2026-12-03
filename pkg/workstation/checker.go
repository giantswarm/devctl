// Package workstation inspects the local machine against the manifest
// released with devctl: whether the CLIs, OpenSSH, TLS libraries, the
// Teleport and VPN clients and the kubeconfig's credential plugins offer
// hybrid post-quantum key exchange, and which SSH keys are in use. It is
// read-only: it reads files, runs tools to print their versions and
// configuration, reads the Teleport cluster's public ping endpoint and, when
// a key is weak, the public SSH keys of the user's GitHub account; it never
// installs, changes or deletes anything and sends no results anywhere.
package workstation

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

var sprintf = fmt.Sprintf

// GOOS names of the OSes whose fixes differ.
const (
	// darwin is macOS.
	darwin  = "darwin"
	windows = "windows"
)

// commandTimeout bounds every tool the checks run.
const commandTimeout = 10 * time.Second

// Runner runs a tool and returns its stdout and stderr. A non-zero exit is
// an error carrying both outputs.
type Runner func(ctx context.Context, name string, args ...string) (stdout, stderr string, err error)

// Checker runs the checks. Its fields are the machine it reads; [New] fills
// them with the real one.
type Checker struct {
	Manifest Manifest
	OS       string
	Arch     string
	// Getenv reads PATH, PATHEXT and HOME-like variables.
	Getenv func(string) string
	// Home is the user's home directory, for ~/.ssh.
	Home string
	Run  Runner
	// ReadBuildInfo reads a Go binary's build information without running
	// it.
	ReadBuildInfo func(path string) (*buildinfo.BuildInfo, error)
	HTTP          *http.Client
	// ImportedLibraries lists the dynamic libraries a Mach-O binary links.
	ImportedLibraries func(path string) ([]string, error)
	// GitHubLogin is the user's GitHub login and a token to read with, or
	// none; GitHubAPIURL is where the public SSH keys of that login are
	// read.
	GitHubLogin  func(ctx context.Context) (login, token string, err error)
	GitHubAPIURL string
	// Environ is the environment devctl runs with, KEY=value each.
	Environ func() []string
	// ParentName is the name of the program that started devctl, or "".
	ParentName func(ctx context.Context) string
}

// New is a Checker of this machine.
func New(m Manifest) *Checker {
	home, _ := os.UserHomeDir()
	return &Checker{
		Manifest:          m,
		OS:                runtime.GOOS,
		Arch:              runtime.GOARCH,
		Getenv:            os.Getenv,
		Home:              home,
		Run:               run,
		ReadBuildInfo:     buildinfo.ReadFile,
		HTTP:              &http.Client{Timeout: commandTimeout},
		ImportedLibraries: machoImports,
		GitHubLogin:       gitHubLogin(run),
		GitHubAPIURL:      agentcli.EndpointsFromEnv().GitHubAPIURL,
		Environ:           os.Environ,
		ParentName:        parentName(run),
	}
}

// Check runs every check, in the order the document lists them.
func (c *Checker) Check(ctx context.Context) []Result {
	var results []Result
	for _, t := range c.Manifest.GoBinaries.Tools {
		results = append(results, c.checkGoBinary(ctx, t))
	}
	results = append(results, c.checkOpenSSH(ctx)...)
	results = append(results,
		c.checkOpenSSL(ctx),
		c.checkCurl(ctx),
		c.checkGitHTTPS(ctx),
		c.checkTeleport(ctx),
		c.checkKubeconfig(),
		c.checkVPN(ctx),
	)
	for _, t := range c.Manifest.CloudCLIs.Tools {
		results = append(results, c.checkCloudCLI(ctx, t))
	}
	results = append(results, c.checkSSHKeys(ctx), c.checkEnvironment(ctx))
	return results
}

func run(ctx context.Context, name string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- the tools of the manifest, found on PATH
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Stdin = nil
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return stdout.String(), stderr.String(), err
}

// lookPath is the first copy of name on PATH, or "".
func (c *Checker) lookPath(name string) string {
	if all := c.lookPathAll(name); len(all) > 0 {
		return all[0]
	}
	return ""
}

// lookPathAll is every executable copy of name on PATH, in PATH order. A
// directory listed twice, or two entries that resolve to the same file
// through a symlinked directory, count once.
func (c *Checker) lookPathAll(name string) []string {
	var found []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(c.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		for _, candidate := range c.executableNames(name) {
			path := filepath.Join(dir, candidate)
			info, err := os.Stat(path)
			if err != nil || info.IsDir() || !isExecutable(info) {
				continue
			}
			key := path
			if dirReal, err := filepath.EvalSymlinks(dir); err == nil {
				key = filepath.Join(dirReal, candidate)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			found = append(found, path)
		}
	}
	return found
}

// errNotFound: the tool is not on PATH.
var errNotFound = errors.New("not on PATH")

// runFirst runs the first copy of name on PATH.
func (c *Checker) runFirst(ctx context.Context, name string, args ...string) (path, stdout, stderr string, err error) {
	path = c.lookPath(name)
	if path == "" {
		return "", "", "", errNotFound
	}
	stdout, stderr, err = c.Run(ctx, path, args...)
	return path, stdout, stderr, err
}
