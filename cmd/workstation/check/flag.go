package check

import (
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

const (
	outputTable = "table"
	outputJSON  = "json"
)

type flag struct {
	Output  string
	Verbose bool
}

func (f *flag) Init(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.Output, "output", "o", outputTable, "Output format: table, or json for the document described in docs/workstation.md.")
	cmd.Flags().BoolVarP(&f.Verbose, "verbose", "v", false, "Also list the checks that are OK or skipped, with what each found, above the findings. JSON output always has every check.")
}

// Validate refuses an unknown --output with exit 7; the report is a table.
func (f *flag) Validate() error {
	switch f.Output {
	case outputTable, outputJSON:
		return nil
	}
	err := agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, "--output %q: want %s or %s", f.Output, outputTable, outputJSON)
	f.Output = outputTable
	return err
}
