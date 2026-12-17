package workflows

import (
	"github.com/giantswarm/microerror"

	"github.com/giantswarm/devctl/v8/pkg/gen"
	"github.com/giantswarm/devctl/v8/pkg/gen/input"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/workflows/internal/file"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/workflows/internal/params"
)

type Config struct {
	Flavours gen.FlavourSlice

	// NancyRemediation opts into confirmed-finding dispatch and guarded merging.
	NancyRemediation bool

	// ReleaseBranch is the branch whose pushes cut releases in the
	// auto-release workflow; main when empty.
	ReleaseBranch string

	// MaintenanceBranches says a fork line's maintenance branches
	// (release-X.Y) cut releases too, each the patches of its X.Y series.
	MaintenanceBranches bool

	// PatchCandidates says a patch of the last stable release is cut as a
	// release candidate too, never tagged stable on its push.
	PatchCandidates bool

	// RepoName is the repository's name under the giantswarm organization,
	// for cliff.toml's `[remote.github].repo` field.
	RepoName string

	// ImagesDir is the directory of a multi-image repository whose
	// subdirectories holding a Dockerfile are its images. Empty means
	// gen.MultiImageDir. Only applies to the multi-image flavour.
	ImagesDir string
}

type Workflows struct {
	params params.Params
}

func New(config Config) (*Workflows, error) {
	releaseBranch := config.ReleaseBranch
	if releaseBranch == "" {
		releaseBranch = "main"
	}

	if config.ImagesDir != "" && !config.Flavours.Contains(gen.FlavourMultiImage) {
		return nil, microerror.Maskf(invalidConfigError, "ImagesDir only applies to the %s flavour", gen.FlavourMultiImage)
	}
	imagesDir, err := gen.ResolveMultiImageDir(config.ImagesDir)
	if err != nil {
		return nil, microerror.Maskf(invalidConfigError, "ImagesDir: %s", err)
	}

	w := &Workflows{
		params: params.Params{
			Dir:                 ".github/workflows",
			Flavours:            config.Flavours,
			NancyRemediation:    config.NancyRemediation,
			ReleaseBranch:       releaseBranch,
			MaintenanceBranches: config.MaintenanceBranches,
			PatchCandidates:     config.PatchCandidates,
			RepoName:            config.RepoName,
			ImagesDir:           imagesDir,
		},
	}

	return w, nil
}

func (w *Workflows) AddCustomerBoardAutomation() input.Input {
	return file.NewCustomerBoardAutomationInput(w.params)
}

func (w *Workflows) CheckReadmeLinks() input.Input {
	return file.NewCheckReadmeLinksInput(w.params)
}

func (w *Workflows) CheckValuesSchema() input.Input {
	return file.NewCheckValuesSchemaInput(w.params)
}

// ChartTests runs the chart unit tests (`make helm-test`) on a pull request.
// CircleCI calls `make test` only through architect/go-build, so in a
// chart-only app repository nothing else runs the suites.
func (w *Workflows) ChartTests() input.Input {
	return file.NewChartTestsInput(w.params)
}

// ReservationCommand sends reservation commands from pull request comments,
// and pull request closes, to giantswarm/mc-reservations.
func (w *Workflows) ReservationCommand() input.Input {
	return file.NewReservationCommandInput(w.params)
}

func (w *Workflows) ClusterAppDocumentationValidation() input.Input {
	return file.NewClusterAppDocumentationValidation(w.params)
}
func (w *Workflows) ClusterAppValuesValidationUsingSchema() input.Input {
	return file.NewClusterAppValuesValidationUsingSchemaTemplate(w.params)
}

func (w *Workflows) ClusterAppSchemaValidation() input.Input {
	return file.NewClusterAppSchemaValidation(w.params)
}

func (w *Workflows) AutoRelease() input.Input {
	return file.NewAutoReleaseInput(w.params)
}

// AutoReleaseMultiImage is the Auto Release of a multi-image repository: one
// <name>/vX.Y.Z release line per image directory.
func (w *Workflows) AutoReleaseMultiImage() input.Input {
	return file.NewAutoReleaseMultiImageInput(w.params)
}

func (w *Workflows) AutoReleaseDeletion() input.Input {
	return file.NewAutoReleaseDeletionInput(w.params)
}

func (w *Workflows) AutoReleaseLegacyDeletion() input.Input {
	return file.NewAutoReleaseLegacyDeletionInput(w.params)
}

func (w *Workflows) ChangelogDeletion() input.Input {
	return file.NewChangelogDeletionInput(w.params)
}

// ChangelogPointer freezes a repository's CHANGELOG.md as a pointer at its
// GitHub Releases.
func (w *Workflows) ChangelogPointer() input.Input {
	return file.NewChangelogPointerInput(w.params)
}

func (w *Workflows) CliffToml() input.Input {
	return file.NewCliffTomlInput(w.params)
}

func (w *Workflows) CliffTomlDeletion() input.Input {
	return file.NewCliffTomlDeletionInput()
}

func (w *Workflows) CreateRelease() input.Input {
	return file.NewCreateReleaseInput(w.params)
}

func (w *Workflows) CreateReleaseDeletion() input.Input {
	return file.NewCreateReleaseDeletionInput(w.params)
}

func (w *Workflows) CreateReleasePR() input.Input {
	return file.NewCreateReleasePRInput(w.params)
}

func (w *Workflows) CreateReleasePRDeletion() input.Input {
	return file.NewCreateReleasePRDeletionInput(w.params)
}

func (w *Workflows) DispatchUpdateChartEvents(targetRepo string) input.Input {
	return file.NewDispatchUpdateChartEventsInput(w.params, targetRepo)
}

func (w *Workflows) FixVulnerabilities() input.Input {
	return file.NewFixVulnerabilitiesInput(w.params)
}

// NestedGoModules tests independent modules and publishes directory-prefixed tags.
func (w *Workflows) NestedGoModules() input.Input {
	return file.NewNestedGoModulesInput(w.params)
}

func (w *Workflows) Gitleaks() input.Input {
	return file.NewGitleaksInput(w.params)
}

func (w *Workflows) HelmDocsRegen() input.Input {
	return file.NewHelmDocsRegenInput(w.params)
}

func (w *Workflows) HelmRenderDiff() input.Input {
	return file.NewHelmRenderDiff(w.params)
}

// Mctl returns the mctl workflows of a management-clusters repository.
func (w *Workflows) Mctl() []input.Input {
	return file.NewMctlInputs(w.params)
}

// MctlLegacyDeletion deletes the unprefixed workflows and op.env written by `mctl create cmc-repo`.
func (w *Workflows) MctlLegacyDeletion() []input.Input {
	return file.NewMctlLegacyDeletionInputs(w.params)
}

func (w *Workflows) PublishTechdocsInput() input.Input {
	return file.NewPublishTechdocs(w.params)
}

func (w *Workflows) RunOSSFScorecard() input.Input {
	return file.NewRunOSSFScorecardInput(w.params)
}

func (w *Workflows) SemanticPullRequest() input.Input {
	return file.NewSemanticPullRequestInput(w.params)
}

func (w *Workflows) SyncFromUpstream() input.Input {
	return file.NewSyncFromUpstreamInput(w.params)
}

func (w *Workflows) TestKyvernoPoliciesWithChainsaw() input.Input {
	return file.NewTestKyvernoPoliciesWithChainsawInput(w.params)
}

func (w *Workflows) UpdateChart() input.Input {
	return file.NewUpdateChartInput(w.params)
}

// PullRequestTemplate drops the checklist item asking for a CHANGELOG.md edit
// from a repository's existing pull request template.
func (w *Workflows) PullRequestTemplate() input.Input {
	return file.NewPullRequestTemplateInput()
}

func (w *Workflows) ValidateChangelog() input.Input {
	return file.NewValidateChangelogInput(w.params)
}

func (w *Workflows) ValidateChangelogDeletion() input.Input {
	return file.NewValidateChangelogDeletionInput(w.params)
}

// ValidateOrganizationKustomizations checks, on every pull request of a
// management-clusters repository, that no Agent Platform organization's
// kustomization file loads anything outside its own directory.
func (w *Workflows) ValidateOrganizationKustomizations() input.Input {
	return file.NewValidateOrganizationKustomizationsInput(w.params)
}

func (w *Workflows) AnalyzeGithubActions() input.Input {
	return file.NewAnalyzeGithubActionsInput(w.params)
}

func (w *Workflows) ZizmorBaseYml() input.Input {
	return file.NewZizmorBaseInput(w.params)
}

// NancyRemediation reacts to confirmed Nancy findings and completed CI.
func (w *Workflows) NancyRemediation() input.Input {
	return file.NewNancyRemediationInput(w.params)
}
