package file

import (
	"embed"

	"github.com/giantswarm/devctl/v8/pkg/gen/input"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/workflows/internal/params"
)

//go:embed nancy_remediation.yaml.template
var nancyRemediationTemplate string

//go:generate go run ../../../update-template-sha.go nancy_remediation.yaml.template
//go:embed nancy_remediation.yaml.template*
var nancyRemediationTemplateFiles embed.FS

var nancyRemediationTemplateSha = input.TemplateSHA(nancyRemediationTemplateFiles, "nancy_remediation.yaml.template")

func NewNancyRemediationInput(p params.Params) input.Input {
	i := input.Input{
		Path:         params.RegenerableFileName(p, "nancy_remediation.yaml"),
		TemplateBody: nancyRemediationTemplate,
		TemplateDelims: input.InputTemplateDelims{
			Left:  templateDelimLeft,
			Right: templateDelimRight,
		},
		TemplateData: map[string]interface{}{
			"NancyRemediation":              p.NancyRemediation,
			templateKeyHeader:               params.Header("#", nancyRemediationTemplateSha),
			templateKeyStepSetUpGitIdentity: params.StepSetUpGitIdentity(),
		},
	}

	return i
}
