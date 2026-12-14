package app

import (
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/app/create"
	"github.com/giantswarm/devctl/v8/cmd/app/installation"
)

const (
	name        = "app"
	description = "Create the GitHub Apps giantswarm/github declares and keep their installations as declared."
)

type Config struct {
	Stderr io.Writer
	Stdout io.Writer
}

func New(config Config) (*cobra.Command, error) {
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	if config.Stdout == nil {
		config.Stdout = os.Stdout
	}

	createCmd, err := create.New(create.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}
	installationCmd, err := installation.New(installation.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	c := &cobra.Command{
		Use:   name,
		Short: description,
		Long:  description,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(createCmd)
	c.AddCommand(installationCmd)
	return c, nil
}
