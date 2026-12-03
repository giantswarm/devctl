package workstation

import (
	"fmt"
	"io"
	"strings"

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
	// The status is padded before it is coloured: escape codes have no width
	// on a terminal, so the columns are laid out here, not by tabwriter.
	idWidth, statusWidth := len("CHECK"), len("STATUS")
	for _, r := range results {
		idWidth = max(idWidth, len(r.ID))
		statusWidth = max(statusWidth, len(r.Status))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-*s  %-*s  %s\n", idWidth, "CHECK", statusWidth, "STATUS", "FOUND")
	for _, r := range results {
		status := termout.Paint(w, fmt.Sprintf("%-*s", statusWidth, r.Status), statusColor[r.Status])
		fmt.Fprintf(&b, "%-*s  %s  %s\n", idWidth, r.ID, status, r.Found)
	}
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
