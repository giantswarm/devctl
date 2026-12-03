package check

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/workstation"
)

// emptyMachine has nothing on PATH: every check is skipped but the SSH key
// listing.
func emptyMachine(t *testing.T, manifest func(*workstation.Manifest)) func() (*workstation.Checker, error) {
	return func() (*workstation.Checker, error) {
		m, err := workstation.DefaultManifest()
		if err != nil {
			return nil, err
		}
		if manifest != nil {
			manifest(&m)
		}
		return &workstation.Checker{
			Manifest: m,
			OS:       "linux",
			Arch:     "amd64",
			Home:     t.TempDir(),
			Getenv:   func(string) string { return "" },
			Run: func(context.Context, string, ...string) (string, string, error) {
				return "", "", errors.New("no tools")
			},
			ReadBuildInfo:     func(string) (*buildinfo.BuildInfo, error) { return nil, errors.New("no binaries") },
			ImportedLibraries: func(string) ([]string, error) { return nil, errors.New("no binaries") },
			HTTP:              http.DefaultClient,
			Environ:           func() []string { return nil },
			ParentName:        func(context.Context) string { return "" },
		}, nil
	}
}

func TestJSONDocument(t *testing.T) {
	var stdout bytes.Buffer
	r := &runner{flag: &flag{Output: outputJSON}, stdout: &stdout, gate: noGate, newChecker: emptyMachine(t, nil)}
	if err := r.run(t.Context(), nil); err != nil {
		t.Fatalf("exit: %v", err)
	}
	var doc workstation.Document
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, stdout.String())
	}
	if doc.Command != "workstation check" || doc.SchemaVersion != agentcli.SchemaVersion || doc.Verdict != agentcli.VerdictGreen || doc.ExitCode != 0 {
		t.Errorf("envelope %+v", doc.Envelope)
	}
	// An empty machine: only the SSH keys and the environment check
	// apply, and find nothing.
	if doc.OS != "linux" || doc.Arch != "amd64" || len(doc.Checks) == 0 || doc.Summary.OK != 2 || doc.Summary.Skipped != len(doc.Checks)-2 {
		t.Errorf("document %+v", doc)
	}
	for _, field := range []string{`"checks"`, `"summary"`, `"devctlVersion"`, `"notes": []`} {
		if !strings.Contains(stdout.String(), field) {
			t.Errorf("document lacks %s", field)
		}
	}
}

func TestFailingCheckExitsOne(t *testing.T) {
	for _, output := range []string{outputTable, outputJSON} {
		t.Run(output, func(t *testing.T) {
			var stdout bytes.Buffer
			// A Go binary built before Go 1.24 fails its check.
			r := &runner{flag: &flag{Output: output}, stdout: &stdout, gate: noGate, newChecker: func() (*workstation.Checker, error) {
				c, err := emptyMachine(t, nil)()
				if err != nil {
					return nil, err
				}
				dir := t.TempDir()
				c.Getenv = func(k string) string {
					if k == "PATH" {
						return dir
					}
					return ""
				}
				c.ReadBuildInfo = func(string) (*buildinfo.BuildInfo, error) {
					return &buildinfo.BuildInfo{GoVersion: "go1.22.0"}, nil
				}
				writeExecutable(t, dir, "helm")
				return c, nil
			}}
			err := r.run(t.Context(), nil)
			var exit *agentcli.ExitError
			if !errors.As(err, &exit) || exit.Code != agentcli.ExitRed {
				t.Fatalf("want exit 1, got %v", err)
			}
			if !strings.Contains(stdout.String(), "helm") {
				t.Errorf("output lacks the failed check:\n%s", stdout.String())
			}
		})
	}
}

func TestOutputFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	r := &runner{flag: &flag{Output: "yaml"}, stdout: &stdout, stderr: &stderr, gate: noGate, newChecker: emptyMachine(t, nil)}
	err := r.run(t.Context(), nil)
	var exit *agentcli.ExitError
	if !errors.As(err, &exit) || exit.Code != agentcli.ExitUsage {
		t.Fatalf("want exit 7, got %v", err)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `--output "yaml"`) {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

func noGate(bool) error { return nil }

// An outdated devctl, a wrong argument and an unparsable flag end with exit
// 7 and, under --output json, the document naming the reason.
func TestEarlyEndsReportTheDocument(t *testing.T) {
	outdated := func(bool) error {
		return errors.New("version 9.0.0 of devctl is released; this is 8.0.0: update with `devctl version update`")
	}
	for _, tc := range []struct {
		name   string
		gate   func(bool) error
		args   []string
		flag   error
		reason string
	}{
		{"outdated devctl", outdated, nil, nil, "devctl version update"},
		{"an argument", noGate, []string{"extra"}, nil, "takes no arguments"},
		{"a bad flag", noGate, nil, errors.New("unknown flag: --bogus"), "--bogus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			r := &runner{flag: &flag{Output: outputJSON}, stdout: &stdout, stderr: &stderr, gate: tc.gate, newChecker: emptyMachine(t, nil)}
			var err error
			if tc.flag != nil {
				err = r.FlagError(nil, tc.flag)
			} else {
				err = r.run(t.Context(), tc.args)
			}
			var exit *agentcli.ExitError
			if !errors.As(err, &exit) || exit.Code != agentcli.ExitUsage {
				t.Fatalf("want exit 7, got %v", err)
			}
			var doc workstation.Document
			if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
				t.Fatalf("not one JSON document: %v\n%s", err, stdout.String())
			}
			if doc.ExitCode != agentcli.ExitUsage || doc.Verdict != agentcli.VerdictUsage || !strings.Contains(doc.Reason, tc.reason) || doc.Checks == nil || stderr.Len() != 0 {
				t.Errorf("document %+v, stderr %q", doc, stderr.String())
			}
		})
	}
}
