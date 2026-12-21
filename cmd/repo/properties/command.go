package properties

import (
	"fmt"
	"io"
	"os"

	"github.com/giantswarm/microerror"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

const (
	name            = "properties"
	shortDesc       = "Manage a repository's custom property values"
	longDescription = `Manage the values of organization custom properties on a repository.

Each --set names a property and the value the repository should have. The
property must already be defined on the organization. Without --update the
drift is printed and nothing changes; with --update the values that differ
are written in one request. Properties --set does not name are left as they
are. An empty VALUE removes the property's value.

The token needs the repository permission "Custom properties: write".

Examples:
  devctl repo properties --set Owner=honeybadger giantswarm/my-repo
  devctl repo properties --update --set Owner=honeybadger giantswarm/my-repo`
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

	f := &flag{}

	r := &runner{
		flag:   f,
		logger: config.Logger,
		stderr: config.Stderr,
		stdout: config.Stdout,
	}

	c := &cobra.Command{
		Use:   fmt.Sprintf("%s [flags] REPOSITORY", name),
		Short: shortDesc,
		Long:  longDescription,
		RunE:  r.Run,
		Args:  cobra.ExactArgs(1),
	}

	f.Init(c)

	return c, nil
}
