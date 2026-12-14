package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// OnePassword is the Vault of the person's 1Password CLI, op, signed in:
// through the 1Password desktop app's integration or `op signin`, with
// $OP_ACCOUNT choosing among several accounts. A credential travels to op
// on its stdin, never on its command line, and back on its stdout, never
// into an error.
type OnePassword struct {
	// Vault is the vault's name or id.
	Vault string
	// Bin is the op executable; empty is op on $PATH.
	Bin string
}

var _ Vault = (*OnePassword)(nil)

// Name is the vault's name.
func (o *OnePassword) Name() string { return o.Vault }

// The parts of op's item JSON this package writes and reads.
const (
	opCategory   = "PASSWORD"
	opConcealed  = "CONCEALED"
	opString     = "STRING"
	opPassword   = "password"
	opNotes      = "notesPlain"
	opPurposePwd = "PASSWORD"
	opPurposeNte = "NOTES"
)

// opField is one field of op's item JSON.
type opField struct {
	ID      string `json:"id,omitempty"`
	Label   string `json:"label"`
	Type    string `json:"type"`
	Purpose string `json:"purpose,omitempty"`
	Value   string `json:"value"`
}

// Find lists the vault's items, metadata only, and reads the one titled
// title: nil when there is none, an error when there are several.
func (o *OnePassword) Find(ctx context.Context, title string) (*Item, error) {
	out, err := o.run(ctx, nil, nil, "item", "list", "--vault", o.Vault, "--format", "json")
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, errors.New("op item list answered no list of items")
	}
	id := ""
	for _, it := range items {
		if it.Title != title {
			continue
		}
		if id != "" {
			return nil, refusal("the vault %s holds more than one item %q: keep one", o.Vault, title)
		}
		id = it.ID
	}
	if id == "" {
		return nil, nil
	}
	out, err = o.run(ctx, nil, nil, "item", "get", id, "--vault", o.Vault, "--format", "json")
	if err != nil {
		return nil, err
	}
	var got struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Vault struct {
			ID string `json:"id"`
		} `json:"vault"`
		Fields []opField `json:"fields"`
	}
	if err := json.Unmarshal(out, &got); err != nil || got.ID == "" {
		return nil, fmt.Errorf("op item get %q answered no item", title)
	}
	item := &Item{ID: got.ID, VaultID: got.Vault.ID, Title: got.Title, Text: map[string]string{}}
	for _, f := range got.Fields {
		if f.Type == opString && f.ID != opNotes {
			item.Text[f.Label] = f.Value
		}
	}
	return item, nil
}

// Create creates the item as a Password item from JSON on op's stdin. A
// Password item's built-in password must hold a value: it holds the first
// secret field's, which is also the item's field under its own label.
func (o *OnePassword) Create(ctx context.Context, title, notes string, fields []Field) error {
	password := opField{ID: opPassword, Label: opPassword, Type: opConcealed, Purpose: opPurposePwd}
	var secrets []string
	for _, f := range fields {
		if f.Secret {
			secrets = append(secrets, f.Value)
			if password.Value == "" {
				password.Value = f.Value
			}
		}
	}
	all := []opField{password, {ID: opNotes, Label: opNotes, Type: opString, Purpose: opPurposeNte, Value: notes}}
	for _, f := range fields {
		t := opString
		if f.Secret {
			t = opConcealed
		}
		all = append(all, opField{ID: f.Label, Label: f.Label, Type: t, Value: f.Value})
	}
	item, err := json.Marshal(map[string]any{"title": title, "category": opCategory, "fields": all})
	if err != nil {
		return err
	}
	// op refuses piped input next to --template: "-" reads the item from stdin
	_, err = o.run(ctx, item, secrets, "item", "create", "-", "--vault", o.Vault, "--format", "json")
	return err
}

// SetText sets a text field with op's assignment, which carries no secret.
func (o *OnePassword) SetText(ctx context.Context, item *Item, label, value string) error {
	_, err := o.run(ctx, nil, nil, "item", "edit", item.ID, "--vault", o.Vault, "--format", "json", label+"[text]="+value)
	return err
}

// Reveal reads the field with op read, by the vault's and the item's ids.
func (o *OnePassword) Reveal(ctx context.Context, item *Item, label string) (string, error) {
	vault := item.VaultID
	if vault == "" {
		vault = o.Vault
	}
	out, err := o.run(ctx, nil, nil, "read", "op://"+vault+"/"+item.ID+"/"+label)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// run runs op with args, stdin on its stdin (none when nil), and answers its
// stdout. A failure is op's own words, every value of secrets taken out.
func (o *OnePassword) run(ctx context.Context, stdin []byte, secrets []string, args ...string) ([]byte, error) {
	bin := o.Bin
	if bin == "" {
		bin = "op"
	}
	c := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: op with this package's own arguments
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		what := "op " + strings.Join(args[:min(2, len(args))], " ")
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("%s: the 1Password CLI is not installed (https://developer.1password.com/docs/cli/get-started/)", what)
		}
		msg := strings.TrimSpace(stderr.String())
		for _, s := range secrets {
			if s != "" {
				msg = strings.ReplaceAll(msg, s, "[value]")
			}
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s: %s (is the 1Password CLI signed in? `op whoami` says)", what, msg)
	}
	return stdout.Bytes(), nil
}
