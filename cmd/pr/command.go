package pr

import (
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/pr/approvealign"
	"github.com/giantswarm/devctl/v8/cmd/pr/approvemergerenovate"
	"github.com/giantswarm/devctl/v8/cmd/pr/lifecycle"
	"github.com/giantswarm/devctl/v8/cmd/pr/merge"
	"github.com/giantswarm/devctl/v8/cmd/pr/rerun"
	"github.com/giantswarm/devctl/v8/cmd/pr/wait"
)

const (
	name        = "pr"
	description = "Work with GitHub pull requests."
)

type Config struct {
	Logger *logrus.Logger // Keeping consistent with 'repo' command, though micrologger is used elsewhere
	Stderr io.Writer
	Stdout io.Writer
}

func New(config Config) (*cobra.Command, error) {
	if config.Logger == nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.Logger must not be empty", config)
	}
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	if config.Stdout == nil {
		config.Stdout = os.Stdout
	}

	var err error

	var approveAlignCmd *cobra.Command
	{
		c := approvealign.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		approveAlignCmd, err = approvealign.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var approveMergeRenovateCmd *cobra.Command
	{
		c := approvemergerenovate.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		approveMergeRenovateCmd, err = approvemergerenovate.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var rerunCmd *cobra.Command
	{
		c := rerun.Config{
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		rerunCmd, err = rerun.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var waitCmd *cobra.Command
	{
		c := wait.Config{
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		waitCmd, err = wait.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var mergeCmd *cobra.Command
	{
		c := merge.Config{
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		mergeCmd, err = merge.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	f := &flag{}

	r := &runner{
		flag:   f,
		logger: config.Logger,
		stderr: config.Stderr,
		stdout: config.Stdout,
	}

	c := &cobra.Command{
		Use:   name,
		Short: description,
		Long:  description,
		RunE:  r.Run,
	}

	f.Init(c)

	c.AddCommand(approveAlignCmd)
	c.AddCommand(approveMergeRenovateCmd)
	c.AddCommand(waitCmd)
	c.AddCommand(rerunCmd)
	c.AddCommand(lifecycle.Commands(config.Stdout)...)
	c.AddCommand(mergeCmd)

	return c, nil
}
