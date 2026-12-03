package workstation

import (
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/workstation/check"
)

const (
	name        = "workstation"
	description = "Commands for this machine: check that its tools are ready for post-quantum key exchange."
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

	checkCmd, err := check.New(check.Config{Stderr: config.Stderr, Stdout: config.Stdout})
	if err != nil {
		return nil, err
	}

	c := &cobra.Command{
		Use:   name,
		Short: description,
		Long:  description,
	}
	c.AddCommand(checkCmd)

	return c, nil
}
