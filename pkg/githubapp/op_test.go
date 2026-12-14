package githubapp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeOpEnv makes the test binary op: the directory it records its calls
// in and answers from. No test runs the real op.
const fakeOpEnv = "DEVCTL_TEST_FAKE_OP"

func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeOpEnv); dir != "" {
		os.Exit(fakeOp(dir))
	}
	os.Exit(m.Run())
}

type opCall struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
}

// fakeOp records its arguments and stdin in dir/calls.jsonl and answers
// dir/<verb>.out on stdout, or dir/<verb>.err on stderr with exit 1; the
// verb is "item-list", "item-get", "item-create", "item-edit" or "read".
func fakeOp(dir string) int {
	args := os.Args[1:]
	stdin, _ := io.ReadAll(os.Stdin)
	raw, _ := json.Marshal(opCall{Args: args, Stdin: string(stdin)})
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 2
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile("calls.jsonl", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 2
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
	verb := args[0]
	if verb == "item" && len(args) > 1 {
		verb += "-" + args[1]
	}
	if msg, err := root.ReadFile(verb + ".err"); err == nil {
		_, _ = os.Stderr.Write(msg)
		return 1
	}
	out, _ := root.ReadFile(verb + ".out")
	_, _ = os.Stdout.Write(out)
	return 0
}

// fakeOpDir is the fake op's directory with its answers.
func fakeOpDir(t *testing.T, answers map[string]string) *OnePassword {
	t.Helper()
	dir := t.TempDir()
	for name, content := range answers {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(fakeOpEnv, dir)
	return &OnePassword{Vault: "Engineering", Bin: os.Args[0]}
}

func opCalls(t *testing.T) []opCall {
	t.Helper()
	root, err := os.OpenRoot(os.Getenv(fakeOpEnv))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open("calls.jsonl")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var calls []opCall
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		var c opCall
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, c)
	}
	return calls
}

const opItem = `{"id": "abc", "title": "giantswarm-example", "vault": {"id": "v1", "name": "Engineering"}, "fields": [
  {"id": "password", "label": "password", "type": "CONCEALED", "purpose": "PASSWORD", "value": "s"},
  {"id": "notesPlain", "label": "notesPlain", "type": "STRING", "purpose": "NOTES", "value": "a note"},
  {"id": "app-id", "label": "app-id", "type": "STRING", "value": "123"},
  {"id": "private-key", "label": "private-key", "type": "CONCEALED", "value": "s"}
]}`

func TestOnePasswordReads(t *testing.T) {
	op := fakeOpDir(t, map[string]string{
		"item-list.out": `[{"id": "zzz", "title": "other"}, {"id": "abc", "title": "giantswarm-example"}]`,
		"item-get.out":  opItem,
		"read.out":      "pem line one\npem line two\n",
	})
	ctx := context.Background()

	item, err := op.Find(ctx, "giantswarm-example")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "abc" || item.VaultID != "v1" || len(item.Text) != 1 || item.Text[FieldAppID] != "123" {
		t.Errorf("Find = %+v, want item abc of vault v1 with app-id 123 alone", item)
	}
	key, err := op.Reveal(ctx, item, FieldPrivateKey)
	if err != nil || key != "pem line one\npem line two" {
		t.Errorf("Reveal = %q, %v", key, err)
	}
	if err := op.SetText(ctx, item, FieldInstallationID, "77"); err != nil {
		t.Fatal(err)
	}

	want := [][]string{
		{"item", "list", "--vault", "Engineering", "--format", "json"},
		{"item", "get", "abc", "--vault", "Engineering", "--format", "json"},
		{"read", "op://v1/abc/private-key"},
		{"item", "edit", "abc", "--vault", "Engineering", "--format", "json", "installation-id[text]=77"},
	}
	calls := opCalls(t)
	if len(calls) != len(want) {
		t.Fatalf("op ran %d times, want %d: %+v", len(calls), len(want), calls)
	}
	for i, c := range calls {
		if !slices.Equal(c.Args, want[i]) || c.Stdin != "" {
			t.Errorf("op call %d = %q with stdin %q, want %q and no stdin", i, c.Args, c.Stdin, want[i])
		}
	}
}

func TestOnePasswordFindsNone(t *testing.T) {
	op := fakeOpDir(t, map[string]string{"item-list.out": `[{"id": "zzz", "title": "other"}]`})
	item, err := op.Find(context.Background(), "giantswarm-example")
	if item != nil || err != nil {
		t.Errorf("Find = %v, %v; want none", item, err)
	}
	if n := len(opCalls(t)); n != 1 {
		t.Errorf("op ran %d times for an item the list lacks, want once", n)
	}
}

func TestOnePasswordRefusesTwoItems(t *testing.T) {
	op := fakeOpDir(t, map[string]string{"item-list.out": `[{"id": "a", "title": "giantswarm-example"}, {"id": "b", "title": "giantswarm-example"}]`})
	if _, err := op.Find(context.Background(), "giantswarm-example"); !IsRefused(err) {
		t.Errorf("Find = %v, want two items of one title refused", err)
	}
}

// TestOnePasswordCreate checks the one write: the item on stdin, no value
// on the command line.
func TestOnePasswordCreate(t *testing.T) {
	op := fakeOpDir(t, map[string]string{"item-create.out": `{"id": "new"}`})
	fields := []Field{
		{Label: FieldAppID, Value: "901"},
		{Label: FieldClientSecret, Value: clientSecret, Secret: true},
		{Label: FieldPrivateKey, Value: "PEM-VALUE", Secret: true},
	}
	if err := op.Create(context.Background(), "giantswarm-example", "a note", fields); err != nil {
		t.Fatal(err)
	}
	calls := opCalls(t)
	if len(calls) != 1 {
		t.Fatalf("op ran %d times, want one write", len(calls))
	}
	if want := []string{"item", "create", "-", "--vault", "Engineering", "--format", "json"}; !slices.Equal(calls[0].Args, want) {
		t.Errorf("op %q, want %q", calls[0].Args, want)
	}
	var item struct {
		Title    string    `json:"title"`
		Category string    `json:"category"`
		Fields   []opField `json:"fields"`
	}
	if err := json.Unmarshal([]byte(calls[0].Stdin), &item); err != nil {
		t.Fatalf("op's stdin is no item: %v", err)
	}
	got := map[string]opField{}
	for _, f := range item.Fields {
		got[f.Label] = f
	}
	if item.Title != "giantswarm-example" || item.Category != "PASSWORD" {
		t.Errorf("item %q of category %q", item.Title, item.Category)
	}
	for label, want := range map[string]opField{
		opPassword:        {ID: opPassword, Label: opPassword, Type: opConcealed, Purpose: opPurposePwd, Value: clientSecret},
		opNotes:           {ID: opNotes, Label: opNotes, Type: opString, Purpose: opPurposeNte, Value: "a note"},
		FieldAppID:        {ID: FieldAppID, Label: FieldAppID, Type: opString, Value: "901"},
		FieldClientSecret: {ID: FieldClientSecret, Label: FieldClientSecret, Type: opConcealed, Value: clientSecret},
		FieldPrivateKey:   {ID: FieldPrivateKey, Label: FieldPrivateKey, Type: opConcealed, Value: "PEM-VALUE"},
	} {
		if got[label] != want {
			t.Errorf("field %s = %+v, want %+v", label, got[label], want)
		}
	}
	for _, a := range calls[0].Args {
		if strings.Contains(a, clientSecret) || strings.Contains(a, "PEM-VALUE") {
			t.Errorf("a secret is on op's command line: %q", calls[0].Args)
		}
	}
}

func TestOnePasswordKeepsValuesOutOfErrors(t *testing.T) {
	op := fakeOpDir(t, map[string]string{"item-create.err": "[ERROR] invalid item: field value " + clientSecret + " too long\n"})
	err := op.Create(context.Background(), "giantswarm-example", "", []Field{{Label: FieldClientSecret, Value: clientSecret, Secret: true}})
	if err == nil || strings.Contains(err.Error(), clientSecret) || !strings.Contains(err.Error(), "field value [value] too long") {
		t.Errorf("Create = %v, want op's words without the value", err)
	}
}

func TestOnePasswordNotInstalled(t *testing.T) {
	op := &OnePassword{Vault: "Engineering", Bin: "devctl-test-no-such-op"}
	_, err := op.Find(context.Background(), "giantswarm-example")
	if err == nil || !strings.Contains(err.Error(), "the 1Password CLI is not installed") {
		t.Errorf("Find = %v, want op not installed", err)
	}
}
