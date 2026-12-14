// Package lifecycle provides the pr open, ready, close and revert commands.
package lifecycle

import (
	"context"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/internal/versiongate"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/authexec"
	"github.com/giantswarm/devctl/v8/pkg/authstore"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prlifecycle"
	"github.com/giantswarm/devctl/v8/pkg/rerun"
)

// Commands builds each command with its own flags.
func Commands(stdout io.Writer) []*cobra.Command {
	var commands []*cobra.Command
	for _, spec := range []struct{ command, args, short string }{
		{prlifecycle.Open, "<owner/repo> <branch>", "Open a pull request onto the default branch."},
		{prlifecycle.Ready, "<owner/repo> <number>", "Mark a draft pull request ready for review."},
		{prlifecycle.Close, "<owner/repo> <number>", "Close a pull request and optionally delete its head branch."},
		{prlifecycle.Revert, "<owner/repo> <commit> --branch <branch>", "Open a ready pull request reverting a default-branch commit."},
	} {
		options := prlifecycle.Request{Command: spec.command}
		cmd := &cobra.Command{
			Use:   strings.TrimPrefix(spec.command, "pr ") + " " + spec.args,
			Short: spec.short, Args: cobra.ArbitraryArgs, Annotations: agentcli.AgentFacing(),
			RunE: func(cmd *cobra.Command, args []string) error {
				q := options
				if len(args) > 0 {
					q.Repository = args[0]
				}
				doc := q.Document()
				var err error
				switch q.Command {
				case prlifecycle.Ready, prlifecycle.Close:
					_, _, q.Number, err = agentcli.ParsePullRequest(q.Command, args)
				case prlifecycle.Open:
					_, _, q.Branch, err = agentcli.ParseRepositoryArgument(q.Command, "branch", args)
				case prlifecycle.Revert:
					_, _, q.Commit, err = agentcli.ParseRepositoryArgument(q.Command, "commit", args)
				}
				if err == nil {
					err = q.Run(cmd.Context(), &doc, cliClient)
				}
				return agentcli.Report(stdout, &doc, doc.Verdict, err)
			},
		}
		switch options.Command {
		case prlifecycle.Open:
			cmd.Flags().BoolVar(&options.Draft, "draft", true, "Open a draft pull request.")
			cmd.Flags().StringVar(&options.Issue, "issue", "", "GitHub issue URL to reference and take the title from.")
			cmd.Flags().StringVar(&options.Assignee, "assignee", "", "GitHub login to assign to the new pull request.")
		case prlifecycle.Close:
			cmd.Flags().BoolVar(&options.KeepBranch, "keep-branch", true, "Keep the pull request's head branch.")
			cmd.Flags().StringVar(&options.Comment, "comment", "", "Reason to post before closing.")
		case prlifecycle.Revert:
			cmd.Flags().StringVar(&options.Branch, "branch", "", "New branch for the revert pull request (required).")
		}
		cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
			doc := options.Document()
			return agentcli.Report(stdout, &doc, "", agentcli.FlagError(options.Command, err))
		})
		commands = append(commands, cmd)
	}
	return commands
}

func cliClient(ctx context.Context, owner string, warn func(string)) (*githubclient.Client, string, error) {
	if err := versiongate.Check(false); err != nil {
		return nil, "", err
	}
	clock, err := agentcli.SystemClock()
	if err != nil {
		return nil, "", err
	}
	gh, token, err := rerun.NewGitHub(ctx, owner, authstore.RequireGitHub, authexec.PersonGitHub, agentcli.EndpointsFromEnv(), &agentcli.Retrying{Clock: clock, Warn: warn})
	return gh, authexec.Identity(token), err
}
