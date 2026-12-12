package reposetup

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// update regenerates the golden scaffolds in testdata/golden instead of
// asserting against them: `go test ./pkg/reposetup/ -update` after a
// template or generator change.
var update = flag.Bool("update", false, "update golden files")

// renderCases are the kinds of the derivation (D2), one golden each, and
// the Go service with the app flavour, whose scaffold carries the chart
// template's chart beside the Go template. The Node kind is deferred with
// its template.
var renderCases = []struct {
	name     string
	team     string
	template Template
	chart    Template
	options  map[string]string
	// library adds a dependency on a library chart that ships the chart's values
	// schema, served by libraryRenderer.
	library bool
}{
	{name: "go-service", team: "team-bumblebee", template: TemplateGo},
	// go-service-no-ci declares gen.ci.generate: false: the Go template's
	// .circleci/ stays out of the scaffold.
	{name: "go-service-no-ci", team: "team-bumblebee", template: TemplateGo},
	{name: "go-app", team: "team-bumblebee", template: TemplateGo, chart: TemplateChart},
	// chart-app declares no visibility, so it is created private and its
	// README drops the CircleCI and Scorecard badges; chart-app-public keeps
	// them.
	{name: "chart-app", team: "team-shield", template: TemplateChart},
	{name: "chart-app-public", team: "team-shield", template: TemplateChart},
	{name: "chart-app-vendir", team: "team-shield", template: TemplateChart, options: map[string]string{
		OptionSync:          SyncVendir,
		OptionPatch:         PatchScript,
		OptionUpstreamRepo:  "https://github.com/example-org/example-chart",
		OptionUpstreamChart: "charts/example",
	}},
	{name: "chart-app-library", team: "team-shield", template: TemplateChart, library: true},
	{name: "configuration", team: "team-honeybadger", template: TemplateMinimal},
	{name: "plans", team: "team-cabbage", template: TemplatePlans},
	{name: "customer", team: "team-planeteers", template: TemplateMinimal},
	{name: "python", team: "team-bumblebee", template: TemplateMinimal},
	{name: "kyverno-policy", team: "team-shield", template: TemplateMinimal},
}

// headerURL is the provenance line of a generated file: the URL of the
// devctl commit that last touched the template, which differs between a
// checkout and the release build, so the goldens carry a stable stand-in.
var headerURL = regexp.MustCompile(`https://github\.com/giantswarm/devctl/blob/[0-9a-f]+/`)

const fixedHeaderURL = "https://github.com/giantswarm/devctl/blob/<commit>/"

// anyProvenance matches the provenance link in both forms: the commit and
// template path of a checkout where `go generate` wrote the gitignored .sha
// files (what the goldens carry), and the bare module-ref tree link a
// checkout without them falls back to (input.TemplateSHA). Comparing with
// both masked keeps the test independent of whether `go generate` ran.
var anyProvenance = regexp.MustCompile(`https://github\.com/giantswarm/devctl/(?:blob/(?:[0-9a-f]+|<commit>)/\S+|tree/[^/\s]+)`)

func maskProvenance(s string) string {
	return anyProvenance.ReplaceAllString(s, "<provenance>")
}

func testRenderer() Renderer {
	return Renderer{Templates: DirTemplates{Root: filepath.Join("testdata", "templates")}}
}

// declaration is the fixture team file's entry, validated and rendered as
// the dry run renders it.
func declaration(t *testing.T, fixture, team string) Entry {
	t.Helper()

	tf, err := ReadTeamFile(filepath.Join("testdata", "render", fixture+".yaml"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	tf.Team = team

	schema, err := EmbeddedSchema()
	if err != nil {
		t.Fatalf("embedded schema: %v", err)
	}
	result, err := Validator{Schema: schema}.Validate(context.Background(), Request{TeamFile: tf})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if len(result.Entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(result.Entries))
	}
	entry := result.Entries[0]
	if !entry.Accepted {
		t.Fatalf("fixture refused: %v", entry.Problems)
	}
	return entry
}

// Test_Render renders every kind of the derivation and pins the tree: the
// command lines that generated it and every file with its content.
func Test_Render(t *testing.T) {
	for _, tc := range renderCases {
		t.Run(tc.name, func(t *testing.T) {
			entry := declaration(t, strings.TrimSuffix(tc.name, "-vendir"), tc.team)
			if entry.Template != tc.template {
				t.Fatalf("template = %s, want %s", entry.Template, tc.template)
			}
			if entry.Chart != tc.chart {
				t.Fatalf("chart = %q, want %q", entry.Chart, tc.chart)
			}

			renderer, mask := testRenderer(), func(s string) string { return s }
			if tc.library {
				renderer, mask = libraryRenderer(t)
			}

			dir := filepath.Join(t.TempDir(), entry.Name)
			scaffold, err := renderer.Render(context.Background(), RenderRequest{
				Team:    tc.team,
				Entry:   entry,
				Dir:     dir,
				Options: tc.options,
			})
			if err != nil {
				t.Fatalf("render: %v", err)
			}

			got := mask(manifest(t, scaffold))
			// Every kind generates, with or without generated CI, so every
			// created repository starts with its Renovate configuration.
			if !strings.Contains(got, "\n--- renovate.json5\n") {
				t.Errorf("the scaffold has no renovate.json5")
			}
			if !strings.Contains(got, "\n--- renovate-custom.json5\n") {
				t.Errorf("the scaffold has no repo-owned Renovate preset")
			}
			// A scaffold carries a CircleCI pipeline only where `devctl gen
			// circleci` wrote it, never the template's.
			hasPipeline := strings.Contains(got, "\n--- .circleci/config.yml\n")
			if want := GeneratesCircleCI(declarationFields(t, entry)); hasPipeline != want {
				t.Errorf(".circleci/config.yml in the scaffold = %t, want %t", hasPipeline, want)
			}
			assertGolden(t, filepath.Join("testdata", "golden", tc.name+".golden"), got)
		})
	}
}

// declarationFields are the fields of the entry as the dry run rendered it.
func declarationFields(t *testing.T, entry Entry) Fields {
	t.Helper()
	tf, err := ParseTeamFile("team", strings.NewReader(entry.Rendered))
	if err != nil {
		t.Fatalf("parse rendered entry: %v", err)
	}
	fields, err := tf.Entries[0].Fields()
	if err != nil {
		t.Fatalf("fields: %v", err)
	}
	return fields
}

// Test_Render_alignRunIsNoop is the acceptance criterion: the generated
// files are what align-files' devctl writes for the same declaration, so
// running the generators again over the scaffold -- the first align run
// after creation -- changes nothing.
func Test_Render_alignRunIsNoop(t *testing.T) {
	for _, tc := range renderCases {
		t.Run(tc.name, func(t *testing.T) {
			entry := declaration(t, strings.TrimSuffix(tc.name, "-vendir"), tc.team)
			renderer := testRenderer()
			if tc.library {
				renderer, _ = libraryRenderer(t)
			}
			dir := filepath.Join(t.TempDir(), entry.Name)
			scaffold, err := renderer.Render(context.Background(), RenderRequest{Team: tc.team, Entry: entry, Dir: dir, Options: tc.options})
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			before := manifest(t, scaffold)

			tf, err := ParseTeamFile(tc.team, strings.NewReader(entry.Rendered))
			if err != nil {
				t.Fatalf("parse rendered entry: %v", err)
			}
			fields, err := tf.Entries[0].Fields()
			if err != nil {
				t.Fatalf("fields: %v", err)
			}
			_, helmErr := os.Stat(filepath.Join(dir, "helm"))
			commands := genCommands(fields, genContext{HasHelm: helmErr == nil})
			if err := runGen(context.Background(), dir, nil, commands); err != nil {
				t.Fatalf("second generator run: %v", err)
			}

			if after := manifest(t, scaffold); after != before {
				t.Errorf("the generators changed the scaffold on the second run:\n%s", firstDifference(before, after))
			}
		})
	}
}

// Test_Render_refusals covers the request checks.
func Test_Render_refusals(t *testing.T) {
	entry := declaration(t, "chart-app", "team-shield")
	ctx := context.Background()

	cases := map[string]RenderRequest{
		"unknown option":        {Team: "team-shield", Entry: entry, Dir: t.TempDir(), Options: map[string]string{"colour": "blue"}},
		"value outside option":  {Team: "team-shield", Entry: entry, Dir: t.TempDir(), Options: map[string]string{OptionSync: "rsync"}},
		"vendir needs upstream": {Team: "team-shield", Entry: entry, Dir: t.TempDir(), Options: map[string]string{OptionSync: SyncVendir}},
		"script needs vendir":   {Team: "team-shield", Entry: entry, Dir: t.TempDir(), Options: map[string]string{OptionPatch: PatchScript}},
		"no team":               {Entry: entry, Dir: t.TempDir()},
		"refused entry":         {Team: "team-shield", Entry: Entry{Name: "x", Problems: []Problem{{Field: "name", Message: "taken"}}}, Dir: t.TempDir()},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := testRenderer().Render(ctx, req)
			if !IsInvalidConfig(err) {
				t.Fatalf("got %v, want an invalid config error", err)
			}
		})
	}

	t.Run("directory not empty", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := testRenderer().Render(ctx, RenderRequest{Team: "team-shield", Entry: entry, Dir: dir})
		if !IsInvalidConfig(err) {
			t.Fatalf("got %v, want an invalid config error", err)
		}
	})
}

// Test_Entry_Options pins what the dry run offers per template.
func Test_Entry_Options(t *testing.T) {
	if got := declaration(t, "chart-app", "team-shield").Options; len(got) != len(chartOptions) {
		t.Errorf("chart-only entry offers %d options, want %d", len(got), len(chartOptions))
	}
	if got := declaration(t, "go-service", "team-bumblebee").Options; got != nil {
		t.Errorf("Go entry offers options %v, want none", got)
	}
}

// manifest renders a scaffold as one text: the command lines, then every
// file with its mode and content, generated headers normalized.
func manifest(t *testing.T, s *Scaffold) string {
	t.Helper()

	var b strings.Builder
	fmt.Fprintf(&b, "template: %s\n", s.Template)
	if s.Chart != "" {
		fmt.Fprintf(&b, "chart: %s\n", s.Chart)
	}
	for _, c := range s.Commands {
		fmt.Fprintf(&b, "command: %s\n", c)
	}
	files, err := listFiles(s.Dir)
	if err != nil {
		t.Fatalf("list files: %v", err)
	}
	for _, f := range files {
		p := filepath.Join(s.Dir, filepath.FromSlash(f))
		// Lstat, never Stat: a symlink's own mode and target are what the
		// scaffold carries and what the commit step reads (os.Lstat,
		// os.Readlink); following it here would pin the file it happens to
		// point at instead of the link.
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "\n--- %s -> %s\n", f, filepath.ToSlash(target))
			continue
		}
		data, err := os.ReadFile(p) // #nosec G304 -- the scaffold rendered into t.TempDir()
		if err != nil {
			t.Fatal(err)
		}
		mode := ""
		if info.Mode()&0o111 != 0 {
			mode = " (executable)"
		}
		fmt.Fprintf(&b, "\n--- %s%s\n%s", f, mode, headerURL.ReplaceAllString(string(data), fixedHeaderURL))
		if len(data) > 0 && data[len(data)-1] != '\n' {
			b.WriteString("\n<no newline at end of file>\n")
		}
	}
	return b.String()
}

func assertGolden(t *testing.T, golden, got string) {
	t.Helper()

	want, err := os.ReadFile(golden) // #nosec G304 -- fixed in-package testdata path or t.TempDir()
	if err != nil && (!*update || !os.IsNotExist(err)) {
		t.Fatalf("read golden %s: %v (run with -update to create it)", golden, err)
	}

	if *update {
		got = preserveGoldenProvenance(string(want), got)
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil { // #nosec G306 -- test fixture
			t.Fatalf("update golden %s: %v", golden, err)
		}
		return
	}

	if maskGolden(got) != maskGolden(string(want)) {
		t.Errorf("scaffold does not match %s (run with -update to regenerate)\n%s", golden, firstDifference(maskGolden(string(want)), maskGolden(got)))
	}
}

// continuationOrbPin matches the continuation orb pin. assertGolden ignores its
// version, so a Renovate bump of circleci.ContinuationOrbVersion needs no golden
// regen; the circleci package's tests pin the rendered version instead.
var continuationOrbPin = regexp.MustCompile(`circleci/continuation@\S+`)

func maskGolden(s string) string {
	return continuationOrbPin.ReplaceAllString(maskProvenance(s), "circleci/continuation@VERSION")
}

// preserveGoldenProvenance keeps each file's old link when its generator had
// no .sha file. Match by file name so added, removed or reordered files cannot
// inherit another template's link. New files keep the module-ref fallback;
// available commit/path links from .sha files always take precedence.
func preserveGoldenProvenance(want, got string) string {
	links := map[string]string{}
	for _, file := range strings.Split(want, "\n--- ")[1:] {
		name, _, _ := strings.Cut(file, "\n")
		links[strings.TrimSuffix(name, " (executable)")] = anyProvenance.FindString(file)
	}
	files := strings.Split(got, "\n--- ")
	for i, file := range files[1:] {
		name, _, _ := strings.Cut(file, "\n")
		oldURL := links[strings.TrimSuffix(name, " (executable)")]
		url := anyProvenance.FindString(file)
		if oldURL != "" && strings.HasPrefix(url, "https://github.com/giantswarm/devctl/tree/") {
			files[i+1] = strings.Replace(file, url, oldURL, 1)
		}
	}
	return strings.Join(files, "\n--- ")
}

func Test_AssertGolden_update(t *testing.T) {
	previousUpdate := *update
	*update = true
	t.Cleanup(func() { *update = previousUpdate })

	const fallback = "https://github.com/giantswarm/devctl/tree/main"
	const firstURL = fixedHeaderURL + "pkg/first.template"
	const secondURL = fixedHeaderURL + "pkg/second.template"
	file := func(name, url, body string) string {
		return "\n--- " + name + "\n# DO NOT EDIT. Generated with devctl.\n# " + url + "\n" + body + "\n"
	}
	const prefix = "template: template\n"
	first := file("first.yaml", firstURL, "first: unchanged")
	second := file("second.yaml", secondURL, "second: unchanged")
	old := prefix + first + second

	cases := []struct {
		name     string
		existing string
		got      string
		want     string
	}{
		{
			name:     "case 0: unchanged content without sha files",
			existing: old,
			got:      prefix + file("first.yaml", fallback, "first: unchanged") + file("second.yaml", fallback, "second: unchanged"),
			want:     old,
		},
		{
			name:     "case 1: changed content keeps each file's provenance",
			existing: old,
			got:      prefix + file("first.yaml", fallback, "first: changed") + file("second.yaml", fallback, "second: unchanged"),
			want:     prefix + file("first.yaml", firstURL, "first: changed") + second,
		},
		{
			name:     "case 2: added removed and reordered files",
			existing: old,
			got:      prefix + file("second.yaml", fallback, "second: changed") + file("new.yaml", fallback, "new: true"),
			want:     prefix + file("second.yaml", secondURL, "second: changed") + file("new.yaml", fallback, "new: true"),
		},
		{
			name:     "case 3: available provenance is retained",
			existing: old,
			got:      prefix + file("first.yaml", fixedHeaderURL+"pkg/replacement.template", "first: changed") + file("second.yaml", fallback, "second: unchanged"),
			want:     prefix + file("first.yaml", fixedHeaderURL+"pkg/replacement.template", "first: changed") + second,
		},
		{
			name: "case 4: a new golden can be created without sha files",
			got:  prefix + file("first.yaml", fallback, "first: new"),
			want: prefix + file("first.yaml", fallback, "first: new"),
		},
		{
			name:     "case 5: an executable mode change keeps provenance",
			existing: old,
			got:      prefix + file("first.yaml (executable)", fallback, "first: changed"),
			want:     prefix + file("first.yaml (executable)", firstURL, "first: changed"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			golden := filepath.Join(t.TempDir(), "scaffold.golden")
			if tc.existing != "" {
				if err := os.WriteFile(golden, []byte(tc.existing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			assertGolden(t, golden, tc.got)
			got, err := os.ReadFile(golden) // #nosec G304 -- golden is created in t.TempDir() above
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("updated golden differs:\n%s", firstDifference(tc.want, string(got)))
			}
		})
	}
}

// firstDifference shows where two manifests diverge.
func firstDifference(want, got string) string {
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wantLines) || i < len(gotLines); i++ {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			return fmt.Sprintf("line %d:\n--- want ---\n%s\n--- got ---\n%s", i+1, w, g)
		}
	}
	return "no difference"
}
