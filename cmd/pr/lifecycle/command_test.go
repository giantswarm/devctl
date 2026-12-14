package lifecycle

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

func TestLifecycleCLIUsage(t *testing.T) {
	for _, tt := range []struct {
		command string
		args    []string
	}{
		{"open", []string{"org-a/repo-a", "change", "--draft=false", "--assignee", "user-a", "--issue", "invalid"}},
		{"ready", []string{"org-a/repo-a", "0"}},
		{"close", []string{"org-a/repo-a", "invalid", "--keep-branch=false", "--comment", "reason"}},
		{"revert", []string{"org-a/repo-a", "abc1234"}},
		{"open", []string{"--unknown"}},
	} {
		t.Run(tt.command, func(t *testing.T) {
			var out bytes.Buffer
			root := &cobra.Command{Use: "pr", SilenceErrors: true, SilenceUsage: true}
			root.AddCommand(Commands(&out)...)
			root.SetArgs(append([]string{tt.command}, tt.args...))
			err := root.ExecuteContext(t.Context())
			var doc agentcli.Envelope
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if agentcli.Exit(err) != agentcli.ExitUsage || doc.ExitCode != agentcli.ExitUsage || doc.Command != "pr "+tt.command || doc.Verdict != agentcli.VerdictUsage {
				t.Errorf("err %v, document %s", err, out.Bytes())
			}
		})
	}
}
