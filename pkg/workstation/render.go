package workstation

import (
	"fmt"
	"io"
	"strings"

	"github.com/fatih/color"

	"github.com/giantswarm/devctl/v8/internal/termout"
)

var statusColor = map[Status]color.Attribute{
	StatusWarn: color.FgYellow,
	StatusFail: color.FgRed,
}

// badge is a finding's status in words, so the headline does not depend on
// its colour.
var badge = map[Status]string{
	StatusWarn: "WARN",
	StatusFail: "FAIL",
}

// RenderTable writes the results for a person: each check that fails, then
// each that warns, with its problems and the fix to copy, and one line for
// the checks that are ok or skipped. --output json has the details of every
// check. Every block starts with an empty line, so none sits against what
// was printed before it.
func RenderTable(w io.Writer, results []Result) error {
	var b strings.Builder
	for _, status := range []Status{StatusFail, StatusWarn} {
		for _, r := range results {
			if r.Status == status {
				renderFinding(&b, w, r)
			}
		}
	}
	b.WriteString("\n" + summaryLine(Summarize(results)) + "\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func renderFinding(b *strings.Builder, w io.Writer, r Result) {
	fmt.Fprintf(b, "\n%s\n", termout.Paint(w, badge[r.Status]+"  "+r.Title, statusColor[r.Status]))
	if r.Path != "" {
		fmt.Fprintf(b, "\n  Path %s\n", r.Path)
	}
	if len(r.Problems) > 0 {
		b.WriteString("\n")
	}
	for _, p := range r.Problems {
		fmt.Fprintf(b, "  - %s\n", p)
	}
	for _, n := range r.Notes {
		fmt.Fprintf(b, "\n  %s\n", n)
	}
	if r.Fix == nil {
		return
	}
	b.WriteString("\n  Fix:\n")
	if len(r.Fix.Commands) > 0 {
		b.WriteString("\n")
	}
	for _, c := range r.Fix.Commands {
		fmt.Fprintf(b, "    %s\n", c)
	}
	if r.Fix.Text != "" {
		fmt.Fprintf(b, "\n  %s\n", r.Fix.Text)
	}
}

// summaryLine counts the checks that need nothing: "16 checks are OK, 3
// were skipped."
func summaryLine(s Summary) string {
	ok := plural(s.OK, "check is", "checks are") + " OK"
	if s.Warn == 0 && s.Fail == 0 && s.OK > 1 {
		ok = "All " + ok
	}
	if s.Skipped == 0 {
		return ok + "."
	}
	return sprintf("%s, %d %s skipped.", ok, s.Skipped, map[bool]string{true: "was", false: "were"}[s.Skipped == 1])
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return sprintf("%d %s", n, many)
}
