package workstation

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/fatih/color"

	"github.com/giantswarm/devctl/v8/internal/termout"
)

var statusColor = map[Status]color.Attribute{
	StatusOK:      color.FgGreen,
	StatusWarn:    color.FgYellow,
	StatusFail:    color.FgRed,
	StatusSkipped: color.Faint,
}

// RenderTable writes the results for a person: one row per check, then
// what was found and the fix for every check that warns or fails, then the
// counts.
func RenderTable(w io.Writer, results []Result) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CHECK\tSTATUS\tFOUND")
	for _, r := range results {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", r.ID, termout.Paint(w, string(r.Status), statusColor[r.Status]), r.Found)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	var b strings.Builder
	for _, r := range results {
		if r.Status != StatusWarn && r.Status != StatusFail {
			continue
		}
		fmt.Fprintf(&b, "\n%s (%s)\n", r.ID, termout.Paint(w, string(r.Status), statusColor[r.Status]))
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "  %s\n", n)
		}
		if r.Fix != "" {
			fmt.Fprintf(&b, "  fix: %s\n", r.Fix)
		}
	}
	s := Summarize(results)
	fmt.Fprintf(&b, "\n%d ok, %d warn, %d fail, %d skipped\n", s.OK, s.Warn, s.Fail, s.Skipped)
	_, err := io.WriteString(w, b.String())
	return err
}
