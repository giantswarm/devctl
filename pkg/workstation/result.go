package workstation

import (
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
	KindVPN      = "vpn"
	KindCloudCLI = "cloud-cli"
	KindSSHKeys  = "ssh-keys"
)

// Result is one check's outcome.
type Result struct {
	// ID is unique in the document: the kind, and /<tool> for checks of
	// one tool (go-binary/flux, cloud-cli/aws).
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Status Status `json:"status"`
	// Found says what was found, in one line.
	Found string `json:"found"`
	// Notes are further findings, one sentence each.
	Notes []string `json:"notes"`
	// Fix is the command, or the instruction, for this OS; empty on ok and
	// skipped.
	Fix string `json:"fix"`
	// Copies: for go-binary, every copy of the tool on PATH in PATH order.
	Copies []Copy `json:"copies,omitempty"`
	// Keys: for ssh-keys, every public key found.
	Keys []Key `json:"keys,omitempty"`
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
}

// Key is one SSH public key.
type Key struct {
	// Source is the .pub file, or "agent".
	Source      string `json:"source"`
	Type        string `json:"type"`
	Bits        int    `json:"bits,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Certificate bool   `json:"certificate"`
	// Weak: an RSA key under the minimum, or a DSA key.
	Weak bool `json:"weak"`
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

func skipped(id, kind, found string) Result {
	return Result{ID: id, Kind: kind, Status: StatusSkipped, Found: found, Notes: []string{}}
}

func newResult(id, kind string) Result {
	return Result{ID: id, Kind: kind, Status: StatusOK, Notes: []string{}}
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
