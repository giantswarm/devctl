package check

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/internal/termout"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/project"
	"github.com/giantswarm/devctl/v8/pkg/workstation"
)

type runner struct {
	flag   *flag
	stdout io.Writer
	stderr io.Writer
	// gate is versiongate.Check: an outdated devctl ends the run with exit
	// 7, in the document with --output json.
	gate       func(noCache bool) error
	newChecker func() (*workstation.Checker, error)
}

func (r *runner) Run(cmd *cobra.Command, args []string) error {
	return r.run(cmd.Context(), args)
}

// FlagError reports a flag cobra could not parse like any other wrong call:
// exit 7, with the document when --output json was parsed.
func (r *runner) FlagError(_ *cobra.Command, err error) error {
	return r.report(r.newDocument("", ""), agentcli.FlagError(workstation.Command, err), nil)
}

func (r *runner) run(ctx context.Context, args []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	doc := r.newDocument("", "")
	if len(args) > 0 {
		return r.report(doc, fmt.Errorf("usage: devctl %s [flags]: it takes no arguments, got %d", workstation.Command, len(args)), nil)
	}
	if err := r.flag.Validate(); err != nil {
		return r.report(doc, err, nil)
	}
	if err := r.gate(false); err != nil {
		return r.report(doc, err, nil)
	}
	checker, err := r.newChecker()
	if err != nil {
		return r.report(doc, err, nil)
	}
	doc = r.newDocument(checker.OS, checker.Arch)
	doc.Checks = checker.Check(ctx)
	doc.Summary = workstation.Summarize(doc.Checks)

	var outcome error
	if doc.Summary.Fail > 0 {
		outcome = agentcli.NewExitError(agentcli.ExitRed, agentcli.VerdictRed, "%d of %d checks failed", doc.Summary.Fail, len(doc.Checks))
	}
	return r.report(doc, outcome, doc.Checks)
}

func (r *runner) newDocument(goos, arch string) workstation.Document {
	return workstation.Document{
		Envelope:      agentcli.NewEnvelope(workstation.Command, time.Now()),
		DevctlVersion: project.Version(),
		OS:            goos,
		Arch:          arch,
		Checks:        []workstation.Result{},
	}
}

// report ends the run: the document on stdout with --output json; the
// table, or the error on stderr when there are no results, otherwise. The
// exit code is the document's either way.
func (r *runner) report(doc workstation.Document, outcome error, results []workstation.Result) error {
	if r.flag.Output == outputJSON {
		return agentcli.Report(r.stdout, &doc, agentcli.VerdictGreen, outcome)
	}
	doc.Finish(time.Now(), agentcli.VerdictGreen, outcome)
	if results != nil {
		if err := workstation.RenderTable(r.stdout, results, r.flag.Verbose); err != nil {
			return err
		}
	} else if doc.Reason != "" {
		_, _ = fmt.Fprintf(r.stderr, "%s: %s\n", termout.Error(r.stderr), doc.Reason)
	}
	return doc.Err()
}
