package repo

import (
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/repo/adopt"
	"github.com/giantswarm/devctl/v8/cmd/repo/align"
	"github.com/giantswarm/devctl/v8/cmd/repo/approve"
	"github.com/giantswarm/devctl/v8/cmd/repo/checks"
	"github.com/giantswarm/devctl/v8/cmd/repo/create"
	"github.com/giantswarm/devctl/v8/cmd/repo/followcircleci"
	"github.com/giantswarm/devctl/v8/cmd/repo/get"
	"github.com/giantswarm/devctl/v8/cmd/repo/info"
	"github.com/giantswarm/devctl/v8/cmd/repo/list"
	"github.com/giantswarm/devctl/v8/cmd/repo/owner"
	"github.com/giantswarm/devctl/v8/cmd/repo/properties"
	"github.com/giantswarm/devctl/v8/cmd/repo/reconcile"
	"github.com/giantswarm/devctl/v8/cmd/repo/renovateplan"
	"github.com/giantswarm/devctl/v8/cmd/repo/setlifecycle"
	"github.com/giantswarm/devctl/v8/cmd/repo/setup"
	"github.com/giantswarm/devctl/v8/cmd/repo/status"
	"github.com/giantswarm/devctl/v8/cmd/repo/sweep"
	"github.com/giantswarm/devctl/v8/cmd/repo/transfer"
	"github.com/giantswarm/devctl/v8/cmd/repo/update"
	"github.com/giantswarm/devctl/v8/cmd/repo/validate"
	"github.com/giantswarm/devctl/v8/cmd/repo/watch"
)

const (
	name        = "repo"
	description = "Work with Github repositories."
)

type Config struct {
	Logger *logrus.Logger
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

	ownerCmd, err := owner.New(owner.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	followCircleCICmd, err := followcircleci.New(followcircleci.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	propertiesCmd, err := properties.New(properties.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	renovatePlanCmd, err := renovateplan.New(renovateplan.Config{Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	var checksCmd *cobra.Command
	{
		c := checks.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		checksCmd, err = checks.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var createCmd *cobra.Command
	{
		c := create.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		createCmd, err = create.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var reconcileCmd *cobra.Command
	{
		c := reconcile.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		reconcileCmd, err = reconcile.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var setupCmd *cobra.Command
	{
		c := setup.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		setupCmd, err = setup.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var statusCmd *cobra.Command
	{
		c := status.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		statusCmd, err = status.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	var validateCmd *cobra.Command
	{
		c := validate.Config{
			Logger: config.Logger,
			Stderr: config.Stderr,
			Stdout: config.Stdout,
		}

		validateCmd, err = validate.New(c)
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	// The verbs that call giantswarm-repo-manager through muster as the
	// person: one subcommand per tool of the manager.
	var managed []*cobra.Command
	for _, build := range []func() (*cobra.Command, error){
		func() (*cobra.Command, error) {
			return info.New(info.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return list.New(list.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return get.New(get.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return get.NewRefresh(get.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return sweep.New(sweep.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return watch.New(watch.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return adopt.New(adopt.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return update.New(update.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return transfer.New(transfer.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return setlifecycle.New(setlifecycle.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return approve.New(approve.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
		func() (*cobra.Command, error) {
			return align.New(align.Config{Logger: config.Logger, Stderr: config.Stderr, Stdout: config.Stdout})
		},
	} {
		c, err := build()
		if err != nil {
			return nil, microerror.Mask(err)
		}
		managed = append(managed, c)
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

	c.AddCommand(checksCmd)
	c.AddCommand(managed...)
	c.AddCommand(ownerCmd)
	c.AddCommand(propertiesCmd)
	c.AddCommand(createCmd)
	c.AddCommand(followCircleCICmd)
	c.AddCommand(reconcileCmd)
	c.AddCommand(renovatePlanCmd)
	c.AddCommand(setupCmd)
	c.AddCommand(statusCmd)
	c.AddCommand(validateCmd)

	return c, nil
}
