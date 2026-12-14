package prlifecycle

import (
	"context"
	"testing"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
)

func TestInvalidLifecycleArguments(t *testing.T) {
	for _, tt := range []struct {
		name    string
		request Request
	}{
		{"repository", Request{Command: Ready, Repository: "org-a/..", Number: 1}},
		{"missing number", Request{Command: Close, Repository: "org-a/repo-a"}},
		{"missing branch", Request{Command: Open, Repository: "org-a/repo-a"}},
		{"ref traversal", Request{Command: Revert, Repository: "org-a/repo-a", Branch: "change/../other", Commit: "abc2345"}},
		{"commit is a ref", Request{Command: Revert, Repository: "org-a/repo-a", Branch: "change", Commit: "trunk"}},
		{"invalid issue", Request{Command: Open, Repository: "org-a/repo-a", Branch: "change", Issue: "https://example.org/org-a/repo-a/issues/7"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := tt.request.Document()
			err := tt.request.Run(t.Context(), &doc, func(context.Context, string, func(string)) (*githubclient.Client, string, error) {
				t.Fatal("invalid arguments reached client construction")
				return nil, "", nil
			})
			if agentcli.Exit(err) != agentcli.ExitUsage {
				t.Errorf("want usage, got %v", err)
			}
		})
	}
}
