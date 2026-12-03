package cmd

import (
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/giantswarm/micrologger"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/app"
	"github.com/giantswarm/devctl/v8/cmd/auth"
	"github.com/giantswarm/devctl/v8/cmd/ci"
	"github.com/giantswarm/devctl/v8/cmd/completion"
	"github.com/giantswarm/devctl/v8/cmd/deploy"
	"github.com/giantswarm/devctl/v8/cmd/gen"
	"github.com/giantswarm/devctl/v8/cmd/nancy"
	"github.com/giantswarm/devctl/v8/cmd/pr"
	"github.com/giantswarm/devctl/v8/cmd/release"
	"github.com/giantswarm/devctl/v8/cmd/replace"
	"github.com/giantswarm/devctl/v8/cmd/repo"
	"github.com/giantswarm/devctl/v8/cmd/reservation"
	"github.com/giantswarm/devctl/v8/cmd/rollout"
	"github.com/giantswarm/devctl/v8/cmd/serve"
	"github.com/giantswarm/devctl/v8/cmd/version"
	"github.com/giantswarm/devctl/v8/cmd/workstation"
	"github.com/giantswarm/devctl/v8/pkg/project"
)

type Config struct {
	Logger micrologger.Logger
	Stderr io.Writer
	Stdout io.Writer

	BinaryName string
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

	appCmd, err := app.New(app.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	var authCmd *cobra.Command
	{
		c := auth.Config{
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		authCmd, err = auth.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var ciCmd *cobra.Command
	{
		c := ci.Config{
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		ciCmd, err = ci.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var completionCmd *cobra.Command
	{
		c := completion.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		completionCmd, err = completion.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var genCmd *cobra.Command
	{
		c := gen.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		genCmd, err = gen.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	nancyCmd, err := nancy.New(nancy.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	var prCmd *cobra.Command
	{
		c := pr.Config{
			Logger: logrus.StandardLogger(),
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		prCmd, err = pr.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var releaseCmd *cobra.Command
	{
		c := release.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		releaseCmd, err = release.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var rolloutCmd *cobra.Command
	{
		c := rollout.Config{
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		rolloutCmd, err = rollout.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var serveCmd *cobra.Command
	{
		serveCmd, err = serve.New(serve.Config{Stderr: config.Stderr})
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var replaceCmd *cobra.Command
	{
		c := replace.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		replaceCmd, err = replace.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var repoCmd *cobra.Command
	{
		c := repo.Config{
			Logger: logrus.StandardLogger(),
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		repoCmd, err = repo.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var reservationCmd *cobra.Command
	{
		c := reservation.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		reservationCmd, err = reservation.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var versionCmd *cobra.Command
	{
		c := version.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		versionCmd, err = version.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	workstationCmd, err := workstation.New(workstation.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	var deployCmd *cobra.Command
	{
		c := deploy.Config{
			Logger: logrus.StandardLogger(),
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		deployCmd, err = deploy.New(c)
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
		Use:               project.Name(),
		Short:             project.Description(),
		Long:              project.Description(),
		RunE:              r.Run,
		PersistentPreRunE: r.PersistentPreRun,
		SilenceErrors:     true,
		SilenceUsage:      true,
	}

	f.Init(c)

	c.AddCommand(appCmd)
	c.AddCommand(authCmd)
	c.AddCommand(ciCmd)
	c.AddCommand(completionCmd)
	c.AddCommand(deployCmd)
	c.AddCommand(genCmd)
	c.AddCommand(nancyCmd)
	c.AddCommand(prCmd)
	c.AddCommand(releaseCmd)
	c.AddCommand(replaceCmd)
	c.AddCommand(rolloutCmd)
	c.AddCommand(serveCmd)
	c.AddCommand(repoCmd)
	c.AddCommand(reservationCmd)
	c.AddCommand(versionCmd)
	c.AddCommand(workstationCmd)

	guardUsage(c)

	return c, nil
}
