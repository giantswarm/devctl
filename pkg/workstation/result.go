package workstation

import (
	"slices"
	"strings"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// Command is the command whose document this package writes.
const Command = "workstation check"

// Status is a check's outcome.
type Status string

const (
	// StatusOK: the check passed.
	StatusOK Status = "ok"
	// StatusWarn: something to update, without failing the check: an
	// outdated version, a shadowed copy, a weak key.
	StatusWarn Status = "warn"
	// StatusFail: no hybrid key exchange, or below a required minimum.
	StatusFail Status = "fail"
	// StatusSkipped: the tool is not installed, or the check does not
	// apply on this OS.
	StatusSkipped Status = "skipped"
)

// Kinds of check: what the result is about. The skill orders findings by
// kind.
const (
	KindGoBinary = "go-binary"
	KindOpenSSH  = "openssh"
	KindSSHKex   = "openssh-kex"
	KindOpenSSL  = "openssl"
	KindCurl     = "curl"
	KindGitHTTPS = "git-https"
	KindTeleport = "teleport"
	// KindKubeconfig: the credential plugins the kubeconfig runs.
	KindKubeconfig = "kubeconfig"
	KindVPN        = "vpn"
	KindCloudCLI   = "cloud-cli"
	KindSSHKeys    = "ssh-keys"
	// KindEnvironment: credentials in the environment.
	KindEnvironment = "environment"
)

// Result is one check's outcome.
type Result struct {
	// ID is unique in the document: the kind, and /<tool> for checks of
	// one tool (go-binary/flux, cloud-cli/aws).
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Status Status `json:"status"`
	// Title names what the check is about, for a person: flux, curl, SSH
	// keys.
	Title string `json:"title"`
	// Path is the file the check is about: the copy that runs, the app;
	// empty when there is none.
	Path string `json:"path,omitempty"`
	// Found says what was found, in one line.
	Found string `json:"found"`
	// Problems say what is wrong, one sentence each; empty on ok and
	// skipped.
	Problems []string `json:"problems"`
	// Notes are further information, one sentence each.
	Notes []string `json:"notes"`
	// Fix is what to do on this OS; absent on ok and skipped.
	Fix *Fix `json:"fix,omitempty"`
	// Copies: for go-binary, every copy of the tool on PATH in PATH order.
	Copies []Copy `json:"copies,omitempty"`
	// Keys: for ssh-keys, every public key found.
	Keys []Key `json:"keys,omitempty"`
	// Plugins: for kubeconfig, every credential plugin its users run.
	Plugins []Plugin `json:"plugins,omitempty"`
	// Variables: for environment, every variable that holds a credential,
	// without its value.
	Variables []Variable `json:"variables,omitempty"`
}

// Variable is an environment variable that holds a credential. Its value
// is never in a result.
type Variable struct {
	Name string `json:"name"`
	// Format is the credential format its value has; empty when it is
	// judged by its name.
	Format string `json:"format,omitempty"`
	// SetIn are the shell startup files that set it, with the line:
	// ~/.zshrc:12.
	SetIn []string `json:"setIn"`
}

// Fix is what to do about a check that warns or fails.
type Fix struct {
	// Commands are run in order, as one block; empty when the fix is not
	// a command (a setting in an app).
	Commands []string `json:"commands"`
	// Text is an instruction when there is no command, or what to know
	// about the commands.
	Text string `json:"text,omitempty"`
}

// Copy is one copy of a tool on PATH.
type Copy struct {
	Path string `json:"path"`
	// Target is the file a symlink resolves to; empty when Path is none.
	Target string `json:"target,omitempty"`
	// GoVersion is the Go release the copy was built with, from its build
	// information; empty when it is not a Go binary.
	GoVersion string `json:"goVersion,omitempty"`
	// Version is the tool's version: its main module's version, or what
	// the tool printed.
	Version string `json:"version,omitempty"`
	// HybridKex: the copy's crypto/tls offers X25519MLKEM768 by default.
	HybridKex bool `json:"hybridKex"`
	// Shadowed: an earlier copy on PATH runs instead.
	Shadowed bool `json:"shadowed"`
	// Error is why the build information could not be read.
	Error string `json:"error,omitempty"`
	// Script: the copy is a script, such as a version manager's shim.
	Script bool `json:"script,omitempty"`
}

// Plugin is a credential plugin a kubeconfig runs: the program kubectl
// runs to sign in to a user's clusters.
type Plugin struct {
	// Kubeconfig is the file whose users run it.
	Kubeconfig string `json:"kubeconfig"`
	// Command is the plugin as the kubeconfig names it, without its
	// arguments, which can carry a secret: "kubectl oidc-login" for a
	// kubectl plugin.
	Command string `json:"command"`
	// Users are the kubeconfig's users that run it.
	Users []string `json:"users"`
	// Path is the file kubectl runs; empty when there is none.
	Path string `json:"path,omitempty"`
	// Target, GoVersion, HybridKex, Error and Script are as for a Copy.
	Target    string `json:"target,omitempty"`
	GoVersion string `json:"goVersion,omitempty"`
	HybridKex bool   `json:"hybridKex"`
	Error     string `json:"error,omitempty"`
	Script    bool   `json:"script,omitempty"`
}

// Key is one SSH public key.
type Key struct {
	// Source is the .pub file, or "agent".
	Source string `json:"source"`
	// File is the key's file: the .pub file, for a key in the agent the
	// .pub file with its fingerprint or else the path the agent names it
	// by; empty when unknown.
	File string `json:"file,omitempty"`
	Type string `json:"type"`
	Bits int    `json:"bits,omitempty"`
	// Comment is the agent's name for a key in the agent: its file, or what
	// the program that added it calls it.
	Comment     string `json:"comment,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Certificate bool   `json:"certificate"`
	// Certified: a certificate for the key is in the agent, so whoever
	// issued it (Teleport) replaces the key with it; it is not flagged.
	Certified bool `json:"certified"`
	// Weak: an RSA key under the minimum, or a DSA key.
	Weak bool `json:"weak"`
	// GitHub is how the key is registered on the user's GitHub account:
	// authentication, signing, both, or empty when it is not or the
	// account could not be read. Read only when a key is weak.
	GitHub string `json:"github,omitempty"`
}

// Summary counts the results by status.
type Summary struct {
	OK      int `json:"ok"`
	Warn    int `json:"warn"`
	Fail    int `json:"fail"`
	Skipped int `json:"skipped"`
}

// Document is the JSON document of devctl workstation check.
type Document struct {
	agentcli.Envelope
	DevctlVersion string   `json:"devctlVersion"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	Summary       Summary  `json:"summary"`
	Checks        []Result `json:"checks"`
}

// Summarize counts results by status.
func Summarize(results []Result) Summary {
	var s Summary
	for _, r := range results {
		switch r.Status {
		case StatusOK:
			s.OK++
		case StatusWarn:
			s.Warn++
		case StatusFail:
			s.Fail++
		case StatusSkipped:
			s.Skipped++
		}
	}
	return s
}

func skipped(id, kind, title, found string) Result {
	return Result{ID: id, Kind: kind, Status: StatusSkipped, Title: title, Found: found, Problems: []string{}, Notes: []string{}}
}

func newResult(id, kind, title string) Result {
	return Result{ID: id, Kind: kind, Status: StatusOK, Title: title, Problems: []string{}, Notes: []string{}}
}

// raise sets the status to s when s is worse.
func (r *Result) raise(s Status) {
	rank := map[Status]int{StatusSkipped: 0, StatusOK: 1, StatusWarn: 2, StatusFail: 3}
	if rank[s] > rank[r.Status] {
		r.Status = s
	}
}

func (r *Result) note(format string, args ...any) {
	r.Notes = append(r.Notes, sprintf(format, args...))
}

// problem records what is wrong and raises the status to s.
func (r *Result) problem(s Status, format string, args ...any) {
	r.raise(s)
	r.Problems = append(r.Problems, sprintf(format, args...))
}

// run adds commands to the fix, a manifest entry's lines each a command.
func (r *Result) run(commands ...string) {
	if r.Fix == nil {
		r.Fix = &Fix{Commands: []string{}}
	}
	for _, c := range commands {
		for _, line := range strings.Split(c, "\n") {
			if line = strings.TrimSpace(line); line != "" && !slices.Contains(r.Fix.Commands, line) {
				r.Fix.Commands = append(r.Fix.Commands, line)
			}
		}
	}
}

// instruct sets the fix's text.
func (r *Result) instruct(text string) {
	if text == "" {
		return
	}
	r.run()
	r.Fix.Text = text
}

// addText adds text to the fix's text, for a check with several things to
// do that are not commands.
func (r *Result) addText(text string) {
	r.run()
	switch {
	case text == "" || strings.Contains(r.Fix.Text, text):
	case r.Fix.Text == "":
		r.Fix.Text = text
	default:
		r.Fix.Text += " " + text
	}
}

// install adds a manifest fix: a command, or the pointer to the docs when
// there is none for this OS.
func (r *Result) install(p PerOS, goos, docs string) {
	if p[goos] != "" {
		r.run(p[goos])
		return
	}
	r.instruct(p.fix(goos, docs))
}
