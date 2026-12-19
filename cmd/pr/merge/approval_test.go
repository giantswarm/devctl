package merge

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

func runWithFlags(t *testing.T, r *runner, args []string) error {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	r.flag.Init(cmd)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	return r.Run(cmd, []string{"o/r", "42"})
}

func TestApprovalFlags(t *testing.T) {
	head := "--expected-head=" + strings.Repeat("a", 40)
	base := "--expected-base=" + strings.Repeat("b", 40)
	for _, tc := range []struct {
		args     []string
		dispatch string
	}{
		{args: []string{"--expected-head="}},
		{args: []string{"--expected-head=abc123"}},
		{args: []string{base}},
		{args: []string{head, "--expected-base="}},
		{args: []string{head, "--expected-base=bad"}},
		{args: []string{"--before-merge=/opt/check"}},
		{args: []string{head, "--before-merge="}},
		{args: []string{head, "--before-merge=./check"}},
		{args: []string{head, "--update-branch"}},
		{args: []string{head, "--accept-red=lint"}},
		{args: []string{head, "--dispatch=o/r/test.yaml"}},
		{args: []string{head, "--detach"}, dispatch: "o/r/test.yaml"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			r, stdout, _, server := newRunner(t, nil, loggedIn, nil)
			r.gate = func(bool) error {
				t.Fatal("checked version before rejecting flags")
				return nil
			}
			r.flag.getenv = func(string) string { return tc.dispatch }
			err := runWithFlags(t, r, tc.args)
			if agentcli.Exit(err) != agentcli.ExitUsage || decode(t, stdout)["verdict"] != "usage" || len(server.Requests()) != 0 {
				t.Fatalf("want exit 7 without requests, got %v, %s", err, stdout)
			}
		})
	}
}

func TestBeforeMerge(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	path := filepath.Join(t.TempDir(), "check approval")
	script := `#!/bin/sh
echo "private check output"
test "$#" = 0 &&
test "$DEVCTL_MERGE_REPOSITORY#$DEVCTL_MERGE_NUMBER" = "o/r#42" &&
test "$DEVCTL_MERGE_HEAD_SHA" = "` + head + `" &&
test "$DEVCTL_MERGE_BASE_SHA" = "` + base + `" &&
test "$DEVCTL_MERGE_BASE_REF" = main &&
test "$DEVCTL_MERGE_AUTHOR" = someone &&
test "$DEVCTL_MERGE_CALLER" = someone &&
test "$DEVCTL_MERGE_TEAM" = "" &&
test "$ALLOW_MERGE" = yes
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { // #nosec G306 -- owner-only executable in the test's private directory
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, allow string
		exit, writes      int
	}{
		{"case 0 allowed", path, "yes", agentcli.ExitOK, 1},
		{"case 1 denied", path, "no", agentcli.ExitRefused, 0},
		{"case 2 missing", path + "-missing", "yes", agentcli.ExitRefused, 0},
		{"case 3 head only", "", "", agentcli.ExitOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALLOW_MERGE", tc.allow)
			t.Setenv("DEVCTL_MERGE_TEAM", "stale")
			t.Setenv("DEVCTL_MERGE_DISPATCH", "")
			r, stdout, stderr, server := newRunner(t, greenAt(head, base), loggedIn, nil)
			args := []string{"--expected-head", head}
			if tc.path != "" {
				args = append(args, "--expected-base", base, "--before-merge", tc.path)
			}
			err := runWithFlags(t, r, args)
			if agentcli.Exit(err) != tc.exit || decode(t, stdout)["exitCode"] != float64(tc.exit) {
				t.Fatalf("want exit %d, got %v, %s", tc.exit, err, stdout)
			}
			if strings.Contains(stdout.String()+stderr.String(), "private check output") {
				t.Fatal("leaked check output")
			}
			writes := 0
			for _, req := range server.Requests() {
				if req.Method == http.MethodPut {
					writes++
				}
			}
			if writes != tc.writes {
				t.Fatalf("want %d merge attempts, got %d", tc.writes, writes)
			}
		})
	}
}
