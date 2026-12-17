package workflows

import (
	"fmt"
	"strings"

	"github.com/giantswarm/microerror"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/gen"
)

const (
	flagCheckSecrets                  = "check-secrets"
	flagChartTests                    = "chart-tests"
	flagCheckReadmeLinks              = "check-readme-links"
	flagFlavour                       = "flavour"
	flagLanguage                      = "language"
	flagInstallUpdateChart            = "install-update-chart"
	flagHelmDocsRegen                 = "helm-docs-regen"
	flagNancyRemediation              = "nancy-remediation"
	flagReservationSupport            = "reservation-support"
	flagRunSecurityScorecard          = "run-security-scorecard"
	flagAnalyzeGithubActions          = "analyze-github-actions"
	flagPublishTechdocs               = "publish-techdocs"
	flagUpstreamSyncAutomation        = "upstream-sync-automation"
	flagDispatchUpdateChartEventsRepo = "dispatch-update-chart-events-repo"
	flagReleaseBranch                 = "release-branch"
	flagMaintenanceBranches           = "maintenance-branches"
	flagPatchCandidates               = "patch-candidates"
	flagReleaseWorkflow               = "release-workflow"
	flagRepoName                      = "repo-name"
	flagImagesDir                     = "images-dir"

	releaseWorkflowLegacy      = "legacy"
	releaseWorkflowAutoRelease = "auto-release"
	// releaseWorkflowNone is for a repository that is never released, such
	// as a GitOps repository: it gets no release workflow, and the files of
	// either flow are deleted.
	releaseWorkflowNone = "none"
)

type flag struct {
	CheckSecrets                  bool
	ChartTests                    bool
	CheckReadmeLinks              bool
	Flavours                      gen.FlavourSlice
	Language                      string
	InstallUpdateChart            bool
	HelmDocsRegen                 bool
	NancyRemediation              bool
	ReservationSupport            bool
	RunSecurityScorecard          bool
	AnalyzeGithubActions          bool
	PublishTechdocs               bool
	UpstreamSyncAutomation        bool
	DispatchUpdateChartEventsRepo string
	ReleaseBranch                 string
	MaintenanceBranches           bool
	PatchCandidates               bool
	ReleaseWorkflow               string
	RepoName                      string
	ImagesDir                     string
}

func (f *flag) Init(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.CheckSecrets, flagCheckSecrets, true, "If true, also generate a secret-scanning workflow. Possible values: true (default), false.")
	cmd.Flags().BoolVar(&f.ChartTests, flagChartTests, true, "If true, also generate the chart_tests workflow, which runs the chart unit tests on pull requests. Only valid for app flavour. Possible values: true (default), false.")
	cmd.Flags().BoolVar(&f.CheckReadmeLinks, flagCheckReadmeLinks, true, "If true, also generate the check_readme_links workflow, which checks the links in README.md on pull requests and weekly. Only valid for app flavor. Possible values: true (default), false.")
	cmd.Flags().VarP(gen.NewFlavourSliceFlagValue(&f.Flavours, gen.FlavourSlice{}), flagFlavour, "f", fmt.Sprintf(`The type of project that you want to generate the workflows for. Possible values: <%s>`, strings.Join(gen.AllFlavours(), "|")))
	cmd.Flags().StringVarP(&f.Language, flagLanguage, "l", "", "Language of the repo, for generating additional language-specific workflows, like vulnerability remediation.")
	cmd.Flags().BoolVar(&f.InstallUpdateChart, flagInstallUpdateChart, false, "If true, also generate update_chart workflow. Only valid for app flavor.")
	cmd.Flags().BoolVar(&f.NancyRemediation, flagNancyRemediation, false, "Generate the Nancy failure listener and guarded merge workflow for Go repositories. Requires the remediation App review-only bypass and an orb that emits confirmed findings.")
	cmd.Flags().BoolVar(&f.HelmDocsRegen, flagHelmDocsRegen, false, "If true, also generate the helm-docs-regen workflow, which regenerates the chart README (helm-docs) and values.schema.json (helm-schema-<chart> hooks) on renovate/ and dependabot/ PR branches and pushes the result back onto the branch. Only valid for app flavor.")
	cmd.Flags().BoolVar(&f.ReservationSupport, flagReservationSupport, false, "If true, also generate the reservation_command workflow, which sends `/deploy`, `/undeploy` and `/extend` pull request comments and pull request closes to giantswarm/mc-reservations, to reserve a management cluster for the branch's dev build. Only valid for app flavor.")
	cmd.Flags().BoolVar(&f.RunSecurityScorecard, flagRunSecurityScorecard, true, "If true, also generate a security scorecard workflow. Possible values: true (default), false.")
	cmd.Flags().BoolVar(&f.AnalyzeGithubActions, flagAnalyzeGithubActions, false, "If true, also generate a workflow for GitHub Actions security scanning. Possible values: false (default), true.")
	cmd.Flags().BoolVar(&f.PublishTechdocs, flagPublishTechdocs, false, "If true, also generate the Publish Techdocs workflow. Possible values: false (default), true.")
	cmd.Flags().BoolVar(&f.UpstreamSyncAutomation, flagUpstreamSyncAutomation, false, "If true, also generate a workflow to dispatch update events for charts. Only valid for app flavor.")
	cmd.Flags().StringVar(&f.DispatchUpdateChartEventsRepo, flagDispatchUpdateChartEventsRepo, "", "The repository to dispatch update chart events to. Only valid if --upstream-sync-automation is true.")
	cmd.Flags().StringVar(&f.ReleaseWorkflow, flagReleaseWorkflow, releaseWorkflowLegacy, fmt.Sprintf("Release workflow to generate. Possible values: %s (default), %s, %s. %s generates no release workflow and deletes the files of both flows, for a repository that is never released. %s generates the create-release-pr / create-release / validate-changelog trio; %s generates a single push-based zz_generated.auto_release.yaml + cliff.toml that tags + publishes a GitHub Release from conventional commits; with --%s=%s, the only value it takes, that workflow tags each changed image directory <name>/vX.Y.Z instead, without cliff.toml.", releaseWorkflowLegacy, releaseWorkflowAutoRelease, releaseWorkflowNone, releaseWorkflowNone, releaseWorkflowLegacy, releaseWorkflowAutoRelease, flagFlavour, gen.FlavourMultiImage))
	cmd.Flags().StringVar(&f.ReleaseBranch, flagReleaseBranch, "main", fmt.Sprintf("Branch whose pushes cut releases, needed only with --%s=%s: the repository's default branch, `giantswarm` on a fork line.", flagReleaseWorkflow, releaseWorkflowAutoRelease))
	cmd.Flags().BoolVar(&f.MaintenanceBranches, flagMaintenanceBranches, false, fmt.Sprintf("If true, a fork line's maintenance branches release-X.Y cut releases too, each the patches of its own X.Y series counted from the series' highest stable tag. Only valid with --%s=%s and --%s=%s.", flagFlavour, gen.FlavourFork, flagReleaseWorkflow, releaseWorkflowAutoRelease))
	cmd.Flags().BoolVar(&f.PatchCandidates, flagPatchCandidates, false, fmt.Sprintf("If true, a patch of the last stable release is cut as a release candidate vX.Y.Z-rc.N too, never tagged stable on its push: every stable release is a promotion of a candidate, for a repository whose consumers take its next patch on their own. Only valid with --%s=%s.", flagReleaseWorkflow, releaseWorkflowAutoRelease))
	cmd.Flags().StringVar(&f.RepoName, flagRepoName, "", fmt.Sprintf("Repository name under the giantswarm organization for cliff.toml's [remote.github].repo field, needed only with --%s=%s. Defaults to <name> in the giantswarm/<name> path of the git origin remote (https or ssh URL, .git stripped); without an origin remote, or with one outside the giantswarm organization (a scaffold rendered into a bare directory has neither), the command fails and asks for this flag. The directory name is never used.", flagReleaseWorkflow, releaseWorkflowAutoRelease))
	cmd.Flags().StringVar(&f.ImagesDir, flagImagesDir, "", fmt.Sprintf("Directory of a %s repository whose <name>/ subdirectories holding a Dockerfile are its images: the auto-release workflow tags each one whose directory, or a shared file in this directory, changed. Empty means %s. A single lowercase path segment (e.g. harnesses). Only applies with --%s %s.", gen.FlavourMultiImage, gen.MultiImageDir, flagFlavour, gen.FlavourMultiImage))
}

func (f *flag) Validate() error {
	if len(f.Flavours) == 0 {
		return microerror.Maskf(invalidFlagError, "--%s must be one of: %s", flagFlavour, strings.Join(gen.AllFlavours(), ", "))
	}

	switch f.ReleaseWorkflow {
	case releaseWorkflowLegacy, releaseWorkflowAutoRelease, releaseWorkflowNone:
		// valid
	default:
		return microerror.Maskf(invalidFlagError, "--%s must be one of: %s, %s, %s", flagReleaseWorkflow, releaseWorkflowLegacy, releaseWorkflowAutoRelease, releaseWorkflowNone)
	}

	// A fork line carries its upstream's files: nothing but its auto-release
	// flow is ever generated for it, so none would silently delete nothing.
	if f.ReleaseWorkflow == releaseWorkflowNone && f.Flavours.Contains(gen.FlavourFork) {
		return microerror.Maskf(invalidFlagError, "--%s=%s does not apply to --%s=%s: nothing is generated for a fork line but its %s flow, and a run without that flow touches none of its files", flagReleaseWorkflow, releaseWorkflowNone, flagFlavour, gen.FlavourFork, releaseWorkflowAutoRelease)
	}

	if f.MaintenanceBranches && (!f.Flavours.Contains(gen.FlavourFork) || f.ReleaseWorkflow != releaseWorkflowAutoRelease) {
		return microerror.Maskf(invalidFlagError, "--%s is only valid with --%s=%s and --%s=%s: a repository of another flavour releases its release-X.x backport branches already", flagMaintenanceBranches, flagFlavour, gen.FlavourFork, flagReleaseWorkflow, releaseWorkflowAutoRelease)
	}

	if f.ImagesDir != "" {
		if !f.Flavours.Contains(gen.FlavourMultiImage) {
			return microerror.Maskf(invalidFlagError, "--%s only applies with --%s %s", flagImagesDir, flagFlavour, gen.FlavourMultiImage)
		}
		if _, err := gen.ResolveMultiImageDir(f.ImagesDir); err != nil {
			return microerror.Maskf(invalidFlagError, "--%s: %s", flagImagesDir, err)
		}
	}

	if f.Flavours.Contains(gen.FlavourMultiImage) {
		if f.ReleaseWorkflow != releaseWorkflowAutoRelease {
			return microerror.Maskf(invalidFlagError, "--%s=%s requires --%s=%s: each image is its own <name>/vX.Y.Z release line, which only the %s workflow cuts", flagFlavour, gen.FlavourMultiImage, flagReleaseWorkflow, releaseWorkflowAutoRelease, releaseWorkflowAutoRelease)
		}
		if f.PatchCandidates {
			return microerror.Maskf(invalidFlagError, "--%s does not apply to --%s=%s: its images are tagged stable on every push, with no candidates", flagPatchCandidates, flagFlavour, gen.FlavourMultiImage)
		}
	}

	if f.PatchCandidates && f.ReleaseWorkflow == releaseWorkflowNone {
		return microerror.Maskf(invalidFlagError, "--%s is only valid with --%s=%s: with --%s=%s no release workflow is generated", flagPatchCandidates, flagReleaseWorkflow, releaseWorkflowAutoRelease, flagReleaseWorkflow, releaseWorkflowNone)
	}
	if f.PatchCandidates && f.ReleaseWorkflow != releaseWorkflowAutoRelease {
		return microerror.Maskf(invalidFlagError, "--%s is only valid with --%s=%s: the %s release workflow cuts no candidates", flagPatchCandidates, flagReleaseWorkflow, releaseWorkflowAutoRelease, f.ReleaseWorkflow)
	}

	return nil
}
