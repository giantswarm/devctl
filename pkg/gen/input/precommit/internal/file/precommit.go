package file

import (
	"embed"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/giantswarm/devctl/v8/pkg/gen/input"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/precommit/internal/params"
)

//go:generate go run ../../../update-template-sha.go pre-commit-config.yaml.template
//go:embed pre-commit-config.yaml.template
var createPreCommitConfigTemplate string

//go:embed pre-commit-config.yaml.template*
var createPreCommitConfigTemplateFiles embed.FS

var createPreCommitConfigTemplateSha = input.TemplateSHA(createPreCommitConfigTemplateFiles, "pre-commit-config.yaml.template")

// refFixPython is the middle step of the generated helm-schema pipeline hook: for every
// object that has both `$ref` and `additionalProperties: false` it drops
// `additionalProperties` and sets `unevaluatedProperties: false` instead. Only the latter
// keyword considers properties pulled in through `$ref` in JSON Schema 2020-12.
//
// The generator stopped emitting that combination in v2.6.0, which shipped
// losisin/helm-values-schema-json#378 (fixing #317). This step is kept for schemas the
// generator BUNDLES rather than generates: `bundle: true` inlines a `# @schema $ref:
// <file>` target verbatim, defect included. See the template for the full rationale and
// for the repo that still depends on it.
//
// It lives here rather than inline in the template so Test_RefFixPython can execute the
// exact program that gets generated. Two constraints:
//   - no single quote: the template embeds this in a YAML single-quoted scalar, itself
//     wrapped in shell single quotes.
//   - explicit `encoding="utf-8"`: `open()` would otherwise decode with the ambient locale,
//     which is ASCII under `LC_ALL=C`, and helm-docs descriptions routinely carry
//     non-ASCII characters that `helm schema` writes out as raw UTF-8.
//
// No indentation or trailing newline is written: `schemalint normalize` runs right after
// and is the last writer, so any formatting done here would be discarded.
const refFixPython = `import json,sys; h=lambda o: {**{k:v for k,v in o.items() if k!="additionalProperties"},"unevaluatedProperties":False} if ("$ref" in o and o.get("additionalProperties") is False) else o; p=sys.argv[1]; f=open(p,encoding="utf-8"); d=json.load(f,object_hook=h); f.close(); f=open(p,"w",encoding="utf-8"); json.dump(d,f); f.close()`

// goModRequireCommentRegex is the pattern of the generated go-mod-require-comment hook
// (language pygrep, searched line by line): a require line -- `require <module> <version>`
// or a `<module> <version>` line of a require block -- whose trailing comment has two or
// more words. Renovate's gomod manager matches a single-word comment only and skips any
// other line without telling anyone, so `// indirect` passes and `// indirect; pinned
// until …` fails.
//
// The module path must contain a dot or a slash, which keeps the go.mod directives
// (`retract`, `exclude`, `replace`, `module`, `go`, `toolchain`, `tool`) and a retract
// block's `[v1, v2]` ranges out; a replace line fails at its `=>`. It lives here rather
// than inline in the template so Test_GoModRequireCommentRegex can run the exact pattern
// that gets generated, under Go's regexp and Python's re alike: the syntax is the subset
// both read the same, and it holds no single quote (a YAML single-quoted scalar).
const goModRequireCommentRegex = `^\s*(require\s+)?[A-Za-z0-9][^\s,]*[./][^\s,]*\s+v[0-9]\S*\s*//\s*\S+\s+\S`

func NewCreatePreCommitConfigInput(p params.Params) input.Input {
	i := input.Input{
		Path:         filepath.Join(p.Dir, ".pre-commit-config.yaml"),
		TemplateBody: createPreCommitConfigTemplate,
		TemplateData: map[string]interface{}{
			templateKeyHeader:             params.Header("#", createPreCommitConfigTemplateSha),
			"Language":                    p.Language,
			"HasBash":                     params.HasFlavor(p, "bash"),
			"HasMd":                       params.HasFlavor(p, "md"),
			"HasHelmchart":                params.HasFlavor(p, "helmchart"),
			"RepoName":                    p.RepoName,
			"HelmCharts":                  p.HelmCharts,
			"RefFixPython":                refFixPython,
			"GoModRequireCommentRegex":    goModRequireCommentRegex,
			"NodeRunPrefix":               p.NodeRunPrefix,
			"NodeDevLintHook":             p.NodeDevLintHook,
			"HelmValuesSchemaJSONVersion": p.HelmValuesSchemaJSONVersion,
			"SchemalintVersion":           p.SchemalintVersion,
			"HelmVersion":                 p.HelmVersion,
			"SchemaDependencies":          hookSchemaDependencies(p.SchemaDependencies),
			"RegenerateCommand":           shellQuote(regenerateCommand(p)),
		},
	}

	return i
}

// hookSchemaDependency is a params.SchemaDependency as the helm-schema hook renders it.
type hookSchemaDependency struct {
	Name    string
	Dir     string
	Fetched bool
	// SchemaDirPattern matches the directory of the dependency's schema in the hook's
	// files: regular expression.
	SchemaDirPattern string
	// ShellDir, ShellName and ShellHTTPRepositories are quoted for the hook's script.
	ShellDir              string
	ShellName             string
	ShellHTTPRepositories []string
}

func hookSchemaDependencies(deps map[string]params.SchemaDependency) map[string]hookSchemaDependency {
	hooks := make(map[string]hookSchemaDependency, len(deps))
	for chartName, dep := range deps {
		h := hookSchemaDependency{
			Name:             dep.Name,
			Dir:              dep.Dir,
			Fetched:          dep.Fetched(),
			SchemaDirPattern: regexp.QuoteMeta(path.Dir(path.Join(dep.Dir, librarySchemaPath))),
			ShellDir:         shellQuote(dep.Dir),
			ShellName:        shellQuote(dep.Name),
		}
		for _, repository := range dep.HTTPRepositories {
			h.ShellHTTPRepositories = append(h.ShellHTTPRepositories, shellQuote(repository))
		}
		hooks[chartName] = h
	}
	return hooks
}

// regenerateCommand retains the options needed to regenerate both the schema and
// its hooks. A bare `devctl gen precommit` has no language or helmchart flavor.
func regenerateCommand(p params.Params) string {
	args := []string{"devctl", "gen", "precommit"}
	for _, option := range []struct{ name, value string }{
		{"language", p.Language},
		{"repo-name", p.RepoName},
		{"flavors", strings.Join(p.Flavors, ",")},
		{"k8s-schema-version", p.K8sSchemaVersion},
	} {
		if option.value != "" {
			args = append(args, "--"+option.name+"="+shellQuote(option.value))
		}
	}
	if p.GoGenerate {
		args = append(args, "--go-generate")
	}
	return strings.Join(args, " ")
}

// shellQuote protects both the suggested command's arguments and the command
// itself when the hook prints it. Neither shell may expand repository options.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
