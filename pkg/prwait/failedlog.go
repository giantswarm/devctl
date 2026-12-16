package prwait

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

// DefaultFailedLogLines is how much of a failed job's log --failed-log keeps.
const DefaultFailedLogLines = 50

// FullFailedLogLines keeps the full log, including Actions post-job cleanup.
// Zero remains the disabled value in wait configurations.
const FullFailedLogLines = -1

// The sources of a failed job.
const (
	SourceActions  = "actions"
	SourceCircleCI = "circleci"
)

// actionsApp is the app slug of the check runs GitHub Actions jobs report
// under; such a check run's id is the job's id.
const actionsApp = "github-actions"

// FailedJob is one failed job of a red head and the end of its log.
type FailedJob struct {
	Name string `json:"name"`
	// Source is actions or circleci.
	Source string `json:"source"`
	URL    string `json:"url"`
	// LogTail is the requested tail or full log; on CircleCI, the output of
	// failed steps only. A tail starts with the lines from the log's first
	// failure when that failure lies before it.
	LogTail string `json:"logTail,omitempty"`
	// LogError says why the log could not be read; the verdict stands.
	LogError string `json:"logError,omitempty"`
}

// MarshalJSON writes the job with its name, URL and log error without
// control sequences, as its log tail already is: CI sets them.
func (j FailedJob) MarshalJSON() ([]byte, error) {
	type plain FailedJob
	return json.Marshal(plain(j.clean()))
}

// clean is the job with its name, URL and log error passed through
// stripControls; its log tail is clean from tailLines.
func (j FailedJob) clean() FailedJob {
	j.Name = stripControls(j.Name)
	j.URL = stripControls(j.URL)
	j.LogError = stripControls(j.LogError)
	return j
}

// actionsJob is a red check run of GitHub Actions.
type actionsJob struct {
	id        int64
	name, url string
}

// failedWorkflow is a red CircleCI workflow.
type failedWorkflow struct {
	id, name, url string
}

// FailedLog is the --failed-log flag pair of the commands that wait.
type FailedLog struct {
	Enabled bool
	Lines   int
}

// Init registers --failed-log and --failed-log-lines on cmd.
func (f *FailedLog) Init(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.Enabled, "failed-log", false, "On a red verdict, read the log of each failed GitHub Actions and CircleCI job once: the requested lines go to stderr and into failedJobs[].logTail")
	cmd.Flags().IntVar(&f.Lines, "failed-log-lines", DefaultFailedLogLines, "How many lines of each failed job's log --failed-log keeps; 0 keeps the full Actions log or all failed-step output on CircleCI")
}

// TailLines is the Config.FailedLogLines the flags ask for: 0 without
// --failed-log, FullFailedLogLines for --failed-log-lines 0.
func (f FailedLog) TailLines() (int, error) {
	if !f.Enabled {
		return 0, nil
	}
	if f.Lines < 0 {
		return 0, fmt.Errorf("--failed-log-lines must be non-negative, got %d", f.Lines)
	}
	if f.Lines == 0 {
		return FullFailedLogLines, nil
	}
	return f.Lines, nil
}

// PrintFailedJobs writes the requested log of each failed job to w.
func PrintFailedJobs(w io.Writer, jobs []FailedJob) {
	for _, job := range jobs {
		job = job.clean()
		if job.LogError != "" {
			_, _ = fmt.Fprintf(w, "failed job %s (%s): log unreadable: %s\n", job.Name, job.URL, job.LogError)
			continue
		}
		_, _ = fmt.Fprintf(w, "failed job %s (%s):\n%s\n", job.Name, job.URL, job.LogTail)
	}
}

// failedJobs reads the log of every failed job of a red evaluation. A log
// that cannot be read is named in its job; the verdict is red either way.
func (w *Waiter) failedJobs(ctx context.Context, owner, repo string, h *head, e *evaluation) []FailedJob {
	logs := LogReader{GitHub: w.github, Lines: w.failedLogLines}
	jobs := []FailedJob{}
	for _, job := range e.failedActionsJobs {
		jobs = append(jobs, logs.ActionsJob(ctx, owner, repo, job.id, job.name, job.url))
	}
	for _, workflow := range e.failedWorkflows {
		jobs = append(jobs, logs.CircleCIWorkflow(ctx, owner, repo, h.circleci, workflow.id, workflow.name, workflow.url)...)
	}
	if w.circleciLogs != nil {
		for _, status := range e.failedCircleStatuses {
			jobs = append(jobs, logs.CircleCIStatus(ctx, owner, repo, w.circleciLogs, status.GetContext(), status.GetTargetURL()))
		}
	}
	return jobs
}

// JobLogs reads the log of a GitHub Actions job.
type JobLogs interface {
	JobLog(ctx context.Context, owner, repo string, jobID int64) (io.ReadCloser, error)
}

// CircleCIStepOutputs reads the output of a CircleCI job's failed steps.
type CircleCIStepOutputs interface {
	FailedStepsOutput(ctx context.Context, org, repo string, number int64) (string, error)
}

// CircleCIJobs lists the jobs of a CircleCI workflow and reads the output of
// a job's failed steps.
type CircleCIJobs interface {
	ListWorkflowJobs(ctx context.Context, workflowID string) ([]circleciclient.Job, error)
	CircleCIStepOutputs
}

// LogReader reads the requested lines of failed jobs' logs for the commands that wait
// with --failed-log: GitHub Actions job logs and the output of CircleCI's
// failed steps, without terminal control sequences or control characters but tab. A log that cannot be read is named
// in the job's LogError.
type LogReader struct {
	GitHub JobLogs
	// Lines is how many of a log's last lines a job keeps, or
	// FullFailedLogLines to keep the full log.
	Lines int
}

// ActionsJob is the failed GitHub Actions job id with the requested log; a
// tail ends at the last failed step's error; a full log includes cleanup.
func (r LogReader) ActionsJob(ctx context.Context, owner, repo string, id int64, name, url string) FailedJob {
	job := FailedJob{Name: name, Source: SourceActions, URL: url}
	log, err := r.GitHub.JobLog(ctx, owner, repo, id)
	if err != nil {
		job.LogError = err.Error()
		return job
	}
	defer func() { _ = log.Close() }()
	if job.LogTail, err = tailLines(log, r.Lines, actionsError); err != nil {
		job.LogError = err.Error()
	}
	return job
}

// CircleCIWorkflow is every failed job of the failed CircleCI workflow id,
// named workflow/job, with the tail of its failed steps' output; the
// workflow itself when its jobs cannot be listed.
func (r LogReader) CircleCIWorkflow(ctx context.Context, owner, repo string, client CircleCIJobs, id, name, url string) []FailedJob {
	jobs, err := client.ListWorkflowJobs(ctx, id)
	if err != nil {
		return []FailedJob{{Name: name, Source: SourceCircleCI, URL: url, LogError: err.Error()}}
	}
	var failed []FailedJob
	for _, job := range jobs {
		if !circleciclient.JobFailed(job.Status) {
			continue
		}
		failed = append(failed, r.CircleCIJob(ctx, owner, repo, client, job.JobNumber, name+"/"+job.Name, fmt.Sprintf("%s/jobs/%d", url, job.JobNumber)))
	}
	return failed
}

// CircleCIJob is the failed CircleCI job number with the tail of its failed
// steps' output.
func (r LogReader) CircleCIJob(ctx context.Context, owner, repo string, client CircleCIStepOutputs, number int64, name, url string) FailedJob {
	job := FailedJob{Name: name, Source: SourceCircleCI, URL: url}
	output, err := client.FailedStepsOutput(ctx, owner, repo, number)
	if err == nil {
		job.LogTail, err = tailLines(strings.NewReader(output), r.Lines, "")
	}
	if err != nil {
		job.LogError = err.Error()
	}
	return job
}

// CircleCIStatus is the CircleCI job a failed commit status of owner/repo
// links, named by the status's context (name), with the tail of its failed
// steps' output.
func (r LogReader) CircleCIStatus(ctx context.Context, owner, repo string, client CircleCIJobs, name, target string) FailedJob {
	number, err := statusJobNumber(ctx, owner, repo, client, target)
	if err != nil {
		return FailedJob{Name: name, Source: SourceCircleCI, URL: target, LogError: err.Error()}
	}
	return r.CircleCIJob(ctx, owner, repo, client, number, name, target)
}

// statusJobNumber is the number of the job of owner/repo a CircleCI status's
// target URL links: read off the job page an OAuth status links
// (https://circleci.com/gh/<owner>/<repo>/<number>), looked up among the
// workflow's jobs for the one a GitHub App status links
// (https://app.circleci.com/workflow/<workflow id>/job/<job id>).
func statusJobNumber(ctx context.Context, owner, repo string, client CircleCIJobs, target string) (int64, error) {
	if t, ok := circleciclient.ParseStatusTarget(target); ok && t.Job > 0 {
		if !strings.EqualFold(t.Org, owner) || !strings.EqualFold(t.Repo, repo) {
			return 0, fmt.Errorf("the status links job %d of %s/%s, not of %s/%s", t.Job, t.Org, t.Repo, owner, repo)
		}
		return t.Job, nil
	}
	u, err := url.Parse(target)
	if err != nil {
		return 0, fmt.Errorf("the status links no CircleCI job")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if u.Host != "app.circleci.com" || len(parts) != 4 || parts[0] != "workflow" || parts[2] != "job" {
		return 0, fmt.Errorf("the status links no CircleCI job")
	}
	workflowID, jobID := parts[1], parts[3]
	jobs, err := client.ListWorkflowJobs(ctx, workflowID)
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		if job.ID != jobID {
			continue
		}
		slug := strings.Split(job.ProjectSlug, "/")
		if len(slug) != 3 || slug[0] != "gh" && slug[0] != "github" || !strings.EqualFold(slug[1], owner) || !strings.EqualFold(slug[2], repo) {
			return 0, fmt.Errorf("the status links a job of the project %q, not of %s/%s", job.ProjectSlug, owner, repo)
		}
		if job.JobNumber == 0 {
			return 0, fmt.Errorf("job %s of workflow %s has not started: it has no number yet", jobID, workflowID)
		}
		return job.JobNumber, nil
	}
	return 0, fmt.Errorf("workflow %s has no job %s", workflowID, jobID)
}

// actionsError marks the line GitHub Actions logs a failed step's end with
// ("##[error]Process completed with exit code 1."); after the last one come
// the post-job steps, which do not say why the job failed.
const actionsError = "##[error]"

// failureMarker matches a line that says why a job failed: a failed Actions
// step's error, a Go test's `--- FAIL` and a package's or a Jest file's
// `FAIL`, a panic, Prettier's `[error]` and its `Code style issues` verdict,
// and a non-zero exit code. A line may lead with an Actions timestamp and a
// `[name] ` prefix of concurrently.
var failureMarker = regexp.MustCompile(`##\[error\]` +
	`|^(?:\d{4}-\d\d-\d\dT\S+Z )?(?:\[[^\]\s]+\] )?(?:--- FAIL|FAIL|panic: |\[error\]|\[warn\] Code style issues)` +
	`|(?i:\bexit(?:ed)? (?:with )?(?:code |status |exit )*[1-9])`)

// tailLines returns the last n lines of r, without terminal control
// sequences and control characters (stripControls). With a non-empty until, a log that carries it ends at
// its last line containing until. When the log's first failure marker lies
// before those lines, up to n lines from just before it lead the tail: the
// first failing step's output, which green steps after it would otherwise
// push out.
// FullFailedLogLines keeps every line, including those after until.
func tailLines(r io.Reader, n int, until string) (string, error) {
	var tail, untilTail, lead, first []string
	count, untilEnd, firstStart := 0, 0, -1
	reader := bufio.NewReader(r)
	limit := maxLineBytes
	if n == FullFailedLogLines {
		limit = 0
	}
	for {
		line, err := readLine(reader, limit)
		if line != "" {
			line = stripControls(line)
			count++
			if n == FullFailedLogLines {
				tail = append(tail, line)
			} else {
				switch {
				case firstStart < 0 && failureMarker.MatchString(line):
					first = append(lead, line)
					firstStart = count - len(first)
				case firstStart < 0:
					lead = append(lead, line)
					if len(lead) > n/5 {
						lead = lead[1:]
					}
				case len(first) < n:
					first = append(first, line)
				}
				tail = append(tail, line)
				if len(tail) > n {
					tail = tail[1:]
				}
				if until != "" && strings.Contains(line, until) {
					untilTail = slices.Clone(tail)
					untilEnd = count
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	end := count
	if untilTail != nil {
		tail, end = untilTail, untilEnd
	}
	return joinFirstFailure(first, firstStart, tail, end-len(tail)), nil
}

// maxLineBytes is how much of one line a tail keeps: a tail of n lines
// stays small whatever a job printed.
const maxLineBytes = 4096

// readLine reads the next line of r as ReadString('\n') does, keeping at
// most limit bytes of it (0 keeps all) and naming how many it cut.
func readLine(r *bufio.Reader, limit int) (string, error) {
	if limit <= 0 {
		return r.ReadString('\n')
	}
	var line []byte
	total := 0
	for {
		chunk, err := r.ReadSlice('\n')
		total += len(chunk)
		if keep := limit - len(line); keep > 0 {
			line = append(line, chunk[:min(keep, len(chunk))]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if cut := total - len(line); cut > 0 {
			return fmt.Sprintf("%s [... %d bytes cut]", strings.ToValidUTF8(string(line), ""), cut), err
		}
		return string(line), err
	}
}

// joinFirstFailure joins the tail of a log, whose first line is line
// tailStart (0-based), with first, the excerpt around the log's first failure
// starting at line firstStart (-1 for none): the excerpt leads when it starts
// before the tail, the lines skipped between them counted.
func joinFirstFailure(first []string, firstStart int, tail []string, tailStart int) string {
	if firstStart < 0 || firstStart >= tailStart {
		return strings.Join(tail, "\n")
	}
	gap := tailStart - firstStart - len(first)
	if gap <= 0 {
		return strings.Join(slices.Concat(first[:tailStart-firstStart], tail), "\n")
	}
	return fmt.Sprintf("%s\n[... %d lines ...]\n%s", strings.Join(first, "\n"), gap, strings.Join(tail, "\n"))
}

// stripControls returns line without its terminal control sequences and
// control characters: a CI log is written by the code under test, and its
// tail reaches a terminal and a reader that trusts it. Every escape sequence
// goes whole, its payload included: CSI, OSC up to BEL or ST, DCS, SOS, PM
// and APC strings up to ST, and the other ESC sequences, in their 7-bit and
// 8-bit (C1) forms. Every other C0 and C1 control goes too, except tab,
// and the bidirectional controls, which reorder what a reader sees.
func stripControls(line string) string {
	runes := []rune(line)
	var b strings.Builder
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\x1b' && i+1 < len(runes) {
			switch next := runes[i+1]; {
			case next == '[':
				i = skipCSI(runes, i+2)
				continue
			case next == ']':
				i = skipString(runes, i+2, true)
				continue
			case next == 'P' || next == 'X' || next == '^' || next == '_':
				i = skipString(runes, i+2, false)
				continue
			case next >= 0x20 && next <= 0x7e:
				i = skipEscape(runes, i+1)
				continue
			}
		}
		switch r {
		case 0x9b:
			i = skipCSI(runes, i+1)
			continue
		case 0x9d:
			i = skipString(runes, i+1, true)
			continue
		case 0x90, 0x98, 0x9e, 0x9f:
			i = skipString(runes, i+1, false)
			continue
		}
		if r != '\t' && unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// skipCSI returns the index of the final byte of the control sequence whose
// parameters start at i, or the last index when it has none.
func skipCSI(runes []rune, i int) int {
	for ; i < len(runes); i++ {
		if runes[i] >= 0x40 && runes[i] <= 0x7e {
			return i
		}
	}
	return len(runes) - 1
}

// skipString returns the index of the string terminator (ST, as ESC \ or
// 0x9c; BEL too for an OSC) of the control string whose payload starts at i,
// or the last index when it is not terminated.
func skipString(runes []rune, i int, bel bool) int {
	for ; i < len(runes); i++ {
		switch {
		case runes[i] == 0x9c, bel && runes[i] == '\a':
			return i
		case runes[i] == '\x1b' && i+1 < len(runes) && runes[i+1] == '\\':
			return i + 1
		}
	}
	return len(runes) - 1
}

// skipEscape returns the index of the final byte of the ESC sequence whose
// intermediates (0x20-0x2f) or final byte start at i.
func skipEscape(runes []rune, i int) int {
	for ; i < len(runes); i++ {
		if runes[i] >= 0x30 && runes[i] <= 0x7e {
			return i
		}
	}
	return len(runes) - 1
}
