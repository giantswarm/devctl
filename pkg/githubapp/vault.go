package githubapp

import (
	"context"
	"errors"
	"fmt"
)

// The fields of an App's 1Password item: the configuration as text, the
// credentials concealed.
const (
	FieldAppID          = "app-id"
	FieldClientID       = "client-id"
	FieldSlug           = "slug"
	FieldClientSecret   = "client-secret"
	FieldPrivateKey     = "private-key"
	FieldWebhookSecret  = "webhook-secret"
	FieldInstallationID = "installation-id"
)

// Field is one field of a vault item.
type Field struct {
	Label string
	Value string
	// Secret makes the field concealed; any other is a text field.
	Secret bool
}

// Item is a vault item as Find reads it: its id and its text fields.
type Item struct {
	ID string
	// VaultID is the id of the vault that holds the item.
	VaultID string
	Title   string
	// Text are the item's text fields by label. A concealed field is not
	// among them: Reveal reads one.
	Text map[string]string
}

// Vault is the 1Password vault an App's item lives in, acting through the
// person's own signed-in session.
type Vault interface {
	// Name is the vault's name, for the person's words.
	Name() string
	// Find reads the item titled title; nil when the vault holds none.
	Find(ctx context.Context, title string) (*Item, error)
	// Create creates the item titled title with fields, in one write.
	// notes is the item's note, which says where it came from.
	Create(ctx context.Context, title, notes string, fields []Field) error
	// SetText sets the text field label of item to value, adding it when
	// the item lacks it.
	SetText(ctx context.Context, item *Item, label, value string) error
	// Reveal reads the concealed field label of item.
	Reveal(ctx context.Context, item *Item, label string) (string, error)
}

// RefusedError is a refusal: the command did not act on what it names, and
// the message says why and what to do instead.
type RefusedError struct{ msg string }

func (e *RefusedError) Error() string { return e.msg }

// IsRefused reports whether err is a refusal.
func IsRefused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}

func refusal(format string, a ...any) error {
	return &RefusedError{msg: fmt.Sprintf(format, a...)}
}
