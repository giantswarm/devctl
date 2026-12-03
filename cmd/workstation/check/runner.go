package check

import (
	"context"
	"io"
	"time"

	"github.com/giantswarm/microerror"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/project"
	"github.com/giantswarm/devctl/v8/pkg/workstation"
)

type runner struct {
	flag       *flag
	stdout     io.Writer
	newChecker func() (*workstation.Checker, error)
}

func (r *runner) Run(cmd *cobra.Command, _ []string) error {
	if err := r.flag.Validate(); err != nil {
		return microerror.Mask(err)
	}
	return r.run(cmd.Context())
}

func (r *runner) run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	checker, err := r.newChecker()
	if err != nil {
		return microerror.Mask(err)
	}
	doc := workstation.Document{
		Envelope:      agentcli.NewEnvelope(workstation.Command, time.Now()),
		DevctlVersion: project.Version(),
		OS:            checker.OS,
		Arch:          checker.Arch,
	}
	doc.Checks = checker.Check(ctx)
	doc.Summary = workstation.Summarize(doc.Checks)

	var outcome error
	if doc.Summary.Fail > 0 {
		outcome = agentcli.NewExitError(agentcli.ExitRed, agentcli.VerdictRed, "%d of %d checks failed", doc.Summary.Fail, len(doc.Checks))
	}
	if r.flag.Output == outputJSON {
		return agentcli.Report(r.stdout, &doc, agentcli.VerdictGreen, outcome)
	}
	if err := workstation.RenderTable(r.stdout, doc.Checks); err != nil {
		return microerror.Mask(err)
	}
	doc.Finish(time.Now(), agentcli.VerdictGreen, outcome)
	return doc.Err()
}
