package prwait

import (
	"time"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// Command is the command a wait's document names.
const Command = "pr wait"

// CommitCommand is the command a commit's wait's document names.
const CommitCommand = "commit wait"

// Document is the JSON of a wait: the envelope and the wait's result.
type Document struct {
	agentcli.Envelope
	*Result
	// Identity is who acted on GitHub: "app", a GitHub App's user token (the
	// devctl App login on a laptop, the person's token on the server), or
	// "gh", the person's own gh login for an owner the App is not installed
	// on; empty when the run ended before choosing.
	Identity string `json:"identity"`
}

// NewDocument is the document of a wait started at now.
func NewDocument(now time.Time) Document {
	return Document{
		Envelope: agentcli.NewEnvelope(Command, now),
		Result:   &Result{Checks: []Check{}, Actions: []ActionRun{}},
	}
}

// Take puts a wait's result into the document, its warnings into the
// envelope.
func (d *Document) Take(result *Result) {
	d.Result = result
	for _, w := range result.Warnings {
		d.Warn(w)
	}
}

// CommitDocument is the JSON of a commit's wait: a Document without the
// pull request's number and base, which a commit has none of.
type CommitDocument struct {
	Document
	// Number and BaseRef hide the Result's fields of the same names:
	// encoding/json takes the shallower field of a name, and leaves these
	// empty ones out.
	Number  int    `json:"number,omitempty"`
	BaseRef string `json:"baseRef,omitempty"`
}

// NewCommitDocument is the document of a commit's wait started at now.
func NewCommitDocument(now time.Time) CommitDocument {
	doc := NewDocument(now)
	doc.Command = CommitCommand
	return CommitDocument{Document: doc}
}
