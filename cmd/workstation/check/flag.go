package check

import (
	"github.com/giantswarm/microerror"
	"github.com/spf13/cobra"
)

const (
	outputTable = "table"
	outputJSON  = "json"
)

type flag struct {
	Output string
}

func (f *flag) Init(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.Output, "output", "o", outputTable, "Output format: table, or json for the document described in docs/workstation.md.")
}

func (f *flag) Validate() error {
	switch f.Output {
	case outputTable, outputJSON:
		return nil
	}
	return microerror.Maskf(invalidFlagError, "--output %q: want %s or %s", f.Output, outputTable, outputJSON)
}
