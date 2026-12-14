package reposetup

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/giantswarm/microerror"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/devctl/v8/pkg/gen"
)

const (
	// DefaultOwner is the GitHub organisation repositories are created in.
	DefaultOwner = "giantswarm"
	// FallbackTeam is the CODEOWNERS fallback owner of giantswarm/github; its
	// members may add entries to any team file without the team's review.
	FallbackTeam = "team-planeteers"
	// MaxMachineApprovedEntries is how many entries a creation-only pull
	// request may add and still be approved by the machine; more is a
	// migration and gets a person.
	MaxMachineApprovedEntries = 3
)

// Mode says what the entries are validated for: their creation, or the
// set-up of repositories that exist.
type Mode string

const (
	// ModeCreate: the entries are being added and the reconciler creates
	// their repositories — the schema, the creation rules and a free name.
	ModeCreate Mode = "create"
	// ModeExisting: the entries declare repositories that exist — the schema
	// and the refusal of a release workflow none that cannot apply; the
	// creation rules are for a repository the reconciler creates,
	// and so is the creation default: the entry is rendered as declared, and
	// gen.ci.generate left unset says the repository keeps its own CircleCI
	// configuration (the reconciler reads the branch for one). The name is
	// checked when a [NameChecker] is configured and the verdict reported,
	// but it never refuses: a missing repository is a finding of the
	// reconciler's, not a validation error.
	ModeExisting Mode = "existing"
)

// Validator validates the entries of a team file — the ones about to create
// repositories, or the ones declaring repositories that exist — and returns
// the dry-run value.
type Validator struct {
	// Schema the entries are validated against. Required.
	Schema *Schema
	// Names checks whether a repository name is free on GitHub. Optional:
	// without one every name is reported unchecked and the result says so.
	Names NameChecker
	// Owner is the GitHub organisation; DefaultOwner when empty.
	Owner string
}

// Request is one validation: the team file, the entries being added and the
// author of the change.
type Request struct {
	// TeamFile the entries live in; its team is the owning team. Required.
	TeamFile *TeamFile
	// Names of the entries to validate. Nil means every entry of the file.
	Names []string
	// Mode says what the entries are validated for: [ModeCreate] applies the
	// creation rules to entries being added, [ModeExisting] the schema and the release-workflow none refusal
	// to entries whose repositories exist. Empty means ModeCreate.
	Mode Mode
	// Author is the GitHub login of the person opening the change; empty
	// when unknown, which skips the team guard.
	Author string
	// AuthorTeams are the GitHub team slugs the author is a member of
	// (team-bumblebee; a giantswarm/ or @giantswarm/ prefix is accepted).
	AuthorTeams []string
	// AuthorTeamsUnread are the team slugs whose membership the caller's
	// token could not read: the author's membership there is unknown, so
	// the team guard says so instead of calling the author an outsider.
	AuthorTeamsUnread []string
}

// Result is the dry-run value: what the reconciler would do with the entries
// and why it would refuse. `devctl repo validate` prints it as JSON,
// giantswarm-repo-manager's validate_repository returns it and the validation
// workflow renders it.
type Result struct {
	// Team that owns the entries: the team file's.
	Team string `json:"team"`
	// Mode the entries were validated in.
	Mode Mode `json:"mode"`
	// Schema the entries were validated against.
	Schema SchemaOrigin `json:"schema"`
	// Entries in request order.
	Entries []Entry `json:"entries"`
	// Notices are the guard notices that apply to the change as a whole.
	Notices []Notice `json:"notices,omitempty"`
	// Accepted is true when every entry is accepted.
	Accepted bool `json:"accepted"`
}

// Entry is the dry run of one declaration.
type Entry struct {
	// Name of the repository.
	Name string `json:"name"`
	// Rendered is the entry as it would be written to the team file, defaults
	// applied (gen.ci.generate: true), as a one-item YAML list.
	Rendered string `json:"rendered"`
	// Template the repository would be scaffolded from; empty when the
	// declaration does not derive one.
	Template Template `json:"template,omitempty"`
	// Chart is the template whose chart is added at helm/<name> when the
	// flavours produce one and Template has no chart of its own (the Go
	// template); empty otherwise.
	Chart Template `json:"chart,omitempty"`
	// Options the template's scaffold offers, selected by name through
	// [RenderRequest.Options]; nil when the template has none.
	Options []Option `json:"options,omitempty"`
	// NameCheck is the verdict of the GitHub name check.
	NameCheck NameCheck `json:"nameCheck"`
	// Problems are the refusals, each naming the field. Empty when accepted.
	Problems []Problem `json:"problems,omitempty"`
	// Accepted is true when the entry has no problems.
	Accepted bool `json:"accepted"`
}

// RefusedForTakenName says whether the entry's one refusal is its taken
// name — the repository exists. A caller resuming a creation of its own
// (the repository is there and the caller administers it) validates the
// entry again in [ModeExisting]; anyone else's repository stays refused.
func (e Entry) RefusedForTakenName() bool {
	return !e.Accepted && len(e.Problems) == 1 && e.Problems[0].Field == "name" && e.NameCheck.Verdict == VerdictTaken
}

// Problem is one refusal: the field in dotted form (gen.ci.chartName,
// gen.flavours[1]; "(entry)" for the entry as a whole) and why.
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (p Problem) String() string {
	return p.Field + ": " + p.Message
}

// NoticeKind classifies a guard notice.
type NoticeKind string

const (
	// NoticeTeamReview: the author is outside the owning team and the
	// fallback team, so the team's review is required.
	NoticeTeamReview NoticeKind = "team-review"
	// NoticeTeamReviewUnknown: the author is a member of neither the
	// owning team nor the fallback team as far as the token reads, and it
	// cannot read one of them, so whether the team's review is required is
	// the validation check's to say.
	NoticeTeamReviewUnknown NoticeKind = "team-review-unknown"
	// NoticeBatchReview: more than MaxMachineApprovedEntries entries are
	// added, so a person reviews.
	NoticeBatchReview NoticeKind = "batch-review"
	// NoticeNamesUnchecked: no NameChecker was configured.
	NoticeNamesUnchecked NoticeKind = "names-unchecked"
)

// Notice is a guard notice about the change as a whole. A notice does not
// refuse; it tells the author what review the change will get.
type Notice struct {
	Kind    NoticeKind `json:"kind"`
	Message string     `json:"message"`
}

// Validate validates the requested entries and returns the dry-run value.
// A refused entry is data in the result, not an error; an error means the
// validation itself could not run (a requested entry that is not in the
// file, GitHub unreachable).
func (v Validator) Validate(ctx context.Context, req Request) (*Result, error) {
	if v.Schema == nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.Schema must not be nil", v)
	}
	if req.TeamFile == nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.TeamFile must not be nil", req)
	}
	owner := v.Owner
	if owner == "" {
		owner = DefaultOwner
	}
	mode := req.Mode
	switch mode {
	case "":
		mode = ModeCreate
	case ModeCreate, ModeExisting:
	default:
		return nil, microerror.Maskf(invalidConfigError, "%T.Mode %q: want %s or %s", req, req.Mode, ModeCreate, ModeExisting)
	}

	entries, err := SelectEntries(req.TeamFile, req.Names)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	duplicates := duplicateNames(req.TeamFile)

	result := &Result{
		Team:     req.TeamFile.Team,
		Mode:     mode,
		Schema:   v.Schema.Origin,
		Entries:  make([]Entry, 0, len(entries)),
		Accepted: true,
	}
	for _, d := range entries {
		entry, err := v.validateEntry(ctx, owner, mode, req.TeamFile, d, duplicates[d.Name])
		if err != nil {
			return nil, microerror.Mask(err)
		}
		result.Entries = append(result.Entries, entry)
		if !entry.Accepted {
			result.Accepted = false
		}
	}
	result.Notices = v.notices(req, mode, len(entries))

	return result, nil
}

// SelectEntries picks the named entries in request order, or every entry
// when names is nil; a name the file has no entry for is [IsEntryNotFound].
func SelectEntries(tf *TeamFile, names []string) ([]Declaration, error) {
	if names == nil {
		return tf.Entries, nil
	}
	entries := make([]Declaration, 0, len(names))
	for _, name := range names {
		d, ok := tf.Entry(name)
		if !ok {
			return nil, microerror.Maskf(entryNotFoundError, "no entry named %q in the team file of %s", name, tf.Team)
		}
		entries = append(entries, d)
	}
	return entries, nil
}

// duplicateNames returns the names that appear more than once in the file.
func duplicateNames(tf *TeamFile) map[string]bool {
	seen := map[string]int{}
	for _, d := range tf.Entries {
		if d.Name != "" {
			seen[d.Name]++
		}
	}
	duplicates := map[string]bool{}
	for name, n := range seen {
		if n > 1 {
			duplicates[name] = true
		}
	}
	return duplicates
}

func (v Validator) validateEntry(ctx context.Context, owner string, mode Mode, tf *TeamFile, d Declaration, duplicate bool) (Entry, error) {
	entry := Entry{
		Name:      d.Name,
		NameCheck: NameCheck{Verdict: VerdictUnchecked, Detail: "not checked"},
	}

	// The entry as the team file would carry it: that is what the schema and
	// the rules see, and what is rendered. A creation writes its defaults
	// out; an existing repository's entry is read as declared — its defaults
	// were written when it was created, or it predates them and keeps what
	// it has.
	if mode == ModeCreate {
		d = withDefaults(d)
	}

	// The schema first: it names type and enum violations and unknown
	// fields, so the rules below can read the fields they need.
	instance, err := d.Instance()
	if err != nil {
		entry.refuse(entryField, "cannot read the entry: %v", err)
	} else {
		entry.Problems = append(entry.Problems, v.Schema.Problems(instance)...)
	}
	if duplicate {
		entry.refuse("name", "%q is declared more than once in the team file of %s", d.Name, tf.Team)
	}

	fields, err := d.Fields()
	if err != nil {
		if len(entry.Problems) == 0 {
			entry.refuse(entryField, "cannot read the entry: %v", err)
		}
		fields = Fields{Name: d.Name}
	}

	switch mode {
	case ModeExisting:
		err = v.existingRules(ctx, owner, &entry, fields)
	default:
		err = v.creationRules(ctx, owner, &entry, fields)
	}
	if err != nil {
		return Entry{}, microerror.Mask(err)
	}

	rendered, err := d.YAML()
	if err != nil {
		return Entry{}, microerror.Mask(err)
	}
	entry.Rendered = rendered
	entry.Accepted = len(entry.Problems) == 0

	return entry, nil
}

// withDefaults returns a copy of the declaration with the creation defaults
// written out: gen.ci.generate is true unless the entry says otherwise. The
// team file's node is left as it was read.
func withDefaults(d Declaration) Declaration {
	node := cloneNode(d.node)

	if genNode := mappingValue(node, "gen"); genNode != nil && genNode.Kind == yaml.MappingNode {
		ci := mappingValue(genNode, "ci")
		if ci == nil {
			ci = mappingNode()
			setMappingValue(genNode, "ci", ci)
		}
		if ci.Kind == yaml.MappingNode && mappingValue(ci, "generate") == nil {
			ci.Content = append([]*yaml.Node{scalarNode("generate"), boolNode(true)}, ci.Content...)
		}
	}

	return Declaration{Name: d.Name, node: node}
}

// hasProblem says whether a problem names the field already.
func (e *Entry) hasProblem(field string) bool {
	for _, p := range e.Problems {
		if p.Field == field {
			return true
		}
	}
	return false
}

// refuse adds a problem naming the field.
func (e *Entry) refuse(field, format string, args ...any) {
	e.Problems = append(e.Problems, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
}

// creationRules are the rules of a repository the reconciler creates, on top
// of the schema: the declaration says what to generate and a template exists
// for it, generated CI has a job, the name follows the convention and is free
// on GitHub.
func (v Validator) creationRules(ctx context.Context, owner string, entry *Entry, fields Fields) error {
	var flavours []string
	var language string
	if fields.Gen == nil {
		entry.refuse("gen.flavours", "required for a repository the reconciler creates")
		entry.refuse("gen.language", "required for a repository the reconciler creates")
	} else {
		flavours, language = fields.Gen.Flavours, fields.Gen.Language
		if len(flavours) == 0 {
			entry.refuse("gen.flavours", "required for a repository the reconciler creates")
		}
		if language == "" {
			entry.refuse("gen.language", "required for a repository the reconciler creates")
		}
	}
	// A field the schema refused already is not named twice.
	for _, p := range unknownGen(flavours, language) {
		if !entry.hasProblem(p.Field) {
			entry.Problems = append(entry.Problems, p)
		}
	}

	// The template: derived, never declared.
	if derivesTemplate(fields) {
		switch err := derive(entry, fields); {
		case IsTemplateUnavailable(err):
			entry.refuse("gen.language", "%s", unavailableTemplateReason(flavours, language))
		case err != nil:
			return microerror.Mask(err)
		}
	}

	// Generated CI needs something to build: align-files' `devctl gen
	// circleci` refuses a declaration with no job, so the dry run does.
	if derivesTemplate(fields) && fields.Gen.CI != nil && fields.Gen.CI.Generate != nil && *fields.Gen.CI.Generate && !hasCIJob(fields) {
		entry.refuse("gen.ci.generate", "no CircleCI job for language %s without the app flavour or gen.ci.image.dockerfile; set it to false", language)
	}

	// Template content is no pipeline of the repository's own, a generated
	// pipeline is.
	if fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.TemplateContent && fields.Gen.CI.Generate != nil && *fields.Gen.CI.Generate {
		entry.refuse("gen.ci.templateContent", "contradicts gen.ci.generate: true: a generated pipeline is the repository's own, template content is not built here")
	}

	// Maintenance branches are a fork line's auto-release knob: another
	// flavour's auto-release covers its release-X.x branches already.
	if fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.MaintenanceBranches &&
		(!slices.Contains(fields.Gen.Flavours, gen.FlavourFork.String()) || effectiveReleaseWorkflow(fields.Gen.CI) != releaseWorkflowAutoRelease) {
		entry.refuse("gen.ci.maintenanceBranches", "needs gen.flavours fork and gen.ci.releaseWorkflow auto-release: it releases a fork line's release-X.Y branches")
	}

	// Patch candidates change what auto-release tags: the legacy flow cuts
	// no candidate to promote.
	if fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.PatchCandidates && effectiveReleaseWorkflow(fields.Gen.CI) != releaseWorkflowAutoRelease {
		entry.refuse("gen.ci.patchCandidates", "needs gen.ci.releaseWorkflow auto-release: only the auto-release flow cuts release candidates")
	}

	refuseReleaseNone(entry, fields)
	refuseImagesDir(entry, fields)

	// The name: lowercase, the chart's name where a chart exists, free on
	// GitHub. A name the schema already refused is not checked on GitHub.
	name := entry.Name
	nameValid := name != ""
	if name != "" {
		switch {
		case HasChart(flavours) && !chartNamePattern.MatchString(name):
			entry.refuse("name", "%s", chartNameRule)
			nameValid = false
		case !repositoryNamePattern.MatchString(name):
			entry.refuse("name", "%s", repositoryNameRule)
			nameValid = false
		}
		if HasChart(flavours) {
			if strings.HasSuffix(name, chartSuffix) {
				entry.refuse("name", "a chart repository is named after its chart, without the %s suffix", chartSuffix)
			}
			if fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.ChartName != "" && fields.Gen.CI.ChartName != name {
				entry.refuse("gen.ci.chartName", "must equal the repository name %q: the repository is named after its chart", name)
			}
		}
	}
	if !nameValid {
		return nil
	}
	if err := v.checkName(ctx, owner, entry); err != nil {
		return microerror.Mask(err)
	}
	if entry.NameCheck.Verdict == VerdictTaken {
		entry.refuse("name", "taken: %s", entry.NameCheck.Detail)
	}
	return nil
}

// existingRules are what an existing declaration adds to the schema: the
// template, where the declaration is complete enough to derive one (the
// scaffold step has nothing to render otherwise), and the verdict of the
// name check, which never refuses — the repository is expected to exist,
// and one that is missing is the reconciler's finding.
func (v Validator) existingRules(ctx context.Context, owner string, entry *Entry, fields Fields) error {
	refuseReleaseNone(entry, fields)
	refuseImagesDir(entry, fields)
	if derivesTemplate(fields) {
		if err := derive(entry, fields); err != nil && !IsTemplateUnavailable(err) {
			return microerror.Mask(err)
		}
	}
	if entry.Name == "" {
		return nil
	}
	return microerror.Mask(v.checkName(ctx, owner, entry))
}

// refuseReleaseNone refuses gen.ci.releaseWorkflow none on the fork and
// multi-image flavours, for an entry being created and for one whose
// repository exists alike: none is declared on existing repositories most.
func refuseReleaseNone(entry *Entry, fields Fields) {
	// None generates no release workflow. On a multi-image entry `devctl gen
	// workflows` refuses it, so align-files would fail on every run. On a fork
	// line nothing but the auto-release flow is ever rendered, so none would
	// render nothing and leave the line's auto-release workflow tagging
	// silently.
	if fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.ReleaseWorkflow == releaseWorkflowNone &&
		(slices.Contains(fields.Gen.Flavours, gen.FlavourFork.String()) || slices.Contains(fields.Gen.Flavours, gen.FlavourMultiImage.String())) {
		entry.refuse("gen.ci.releaseWorkflow", "none does not apply to the fork and multi-image flavours: a fork line releases through auto-release alone, and each image of a multi-image repository is its own release line")
	}
}

// refuseImagesDir refuses gen.ci.imagesDir on an entry without the
// multi-image flavour, for an entry being created and for one whose
// repository exists alike: `devctl gen` refuses --images-dir there, so
// align-files would fail on every run.
func refuseImagesDir(entry *Entry, fields Fields) {
	if fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.ImagesDir != "" &&
		!slices.Contains(fields.Gen.Flavours, gen.FlavourMultiImage.String()) {
		entry.refuse("gen.ci.imagesDir", "needs gen.flavours multi-image: it names the directory of a multi-image repository's images")
	}
}

// unknownGen returns a problem for each flavour and the language devctl has
// no generator for. The embedded schema's enums say the same (a test pins
// them); a schema read from a file or from giantswarm/github may be older
// than this devctl.
func unknownGen(flavours []string, language string) []Problem {
	var problems []Problem
	for i, f := range flavours {
		if _, err := gen.NewFlavour(f); err != nil {
			problems = append(problems, Problem{Field: fmt.Sprintf("gen.flavours[%d]", i), Message: "must be one of " + strings.Join(gen.AllFlavours(), "|")})
		}
	}
	if language != "" {
		if _, err := gen.NewLanguage(language); err != nil {
			problems = append(problems, Problem{Field: "gen.language", Message: "must be one of " + strings.Join(gen.AllLanguages(), "|")})
		}
	}
	return problems
}

// derivesTemplate says whether the declaration is complete, and known to
// devctl, enough for [DeriveTemplate].
func derivesTemplate(fields Fields) bool {
	g := fields.Gen
	return g != nil && len(g.Flavours) > 0 && g.Language != "" && len(unknownGen(g.Flavours, g.Language)) == 0
}

// derive sets the entry's template and its options from the declaration.
// The unavailable Node template is returned as it is, for the caller to
// judge with [IsTemplateUnavailable].
func derive(entry *Entry, fields Fields) error {
	template, err := DeriveTemplate(fields.ComponentType, fields.Gen.Flavours, fields.Gen.Language)
	if err != nil {
		return err
	}
	entry.Template = template
	entry.Chart = DeriveChart(template, fields.Gen.Flavours)
	entry.Options = templateOptions(template)
	return nil
}

// checkName records the verdict of the name check on GitHub, or that none
// ran for want of a [NameChecker].
func (v Validator) checkName(ctx context.Context, owner string, entry *Entry) error {
	if v.Names == nil {
		entry.NameCheck = NameCheck{Verdict: VerdictUnchecked, Detail: "not checked: no GitHub client"}
		return nil
	}
	check, err := v.Names.CheckName(ctx, owner, entry.Name)
	if err != nil {
		return microerror.Mask(err)
	}
	entry.NameCheck = check
	return nil
}

// notices are the guards on the change as a whole. The review guards are
// about entries being added; existing entries get none.
func (v Validator) notices(req Request, mode Mode, added int) []Notice {
	var notices []Notice

	team := req.TeamFile.Team
	if mode == ModeCreate && req.Author != "" && !memberOf(req.AuthorTeams, team) && !memberOf(req.AuthorTeams, FallbackTeam) {
		var unread []string
		for _, t := range []string{team, FallbackTeam} {
			if memberOf(req.AuthorTeamsUnread, t) {
				unread = append(unread, t)
			}
		}
		if len(unread) > 0 {
			notices = append(notices, Notice{
				Kind:    NoticeTeamReviewUnknown,
				Message: fmt.Sprintf("whether your team's review will be required is unknown: this token cannot read whether %s is a member of %s; the validation check reads the membership as the giantswarm-align-files App and says so on the pull request", req.Author, strings.Join(unread, " or ")),
			})
		} else {
			notices = append(notices, Notice{
				Kind:    NoticeTeamReview,
				Message: fmt.Sprintf("your team's review will be required: %s is not a member of %s or %s, so the machine does not approve the pull request", req.Author, team, FallbackTeam),
			})
		}
	}
	if mode == ModeCreate && added > MaxMachineApprovedEntries {
		notices = append(notices, Notice{
			Kind:    NoticeBatchReview,
			Message: fmt.Sprintf("a person will review: %d entries are added and the machine approves at most %d", added, MaxMachineApprovedEntries),
		})
	}
	if v.Names == nil {
		notices = append(notices, Notice{
			Kind:    NoticeNamesUnchecked,
			Message: "repository names were not checked on GitHub: no GitHub client was configured",
		})
	}

	return notices
}

// memberOf says whether a team slug is in the list; the slugs may carry the
// organisation prefix CODEOWNERS uses (@giantswarm/team-bumblebee).
func memberOf(teams []string, team string) bool {
	for _, t := range teams {
		t = strings.TrimPrefix(strings.TrimPrefix(t, "@"), DefaultOwner+"/")
		if strings.EqualFold(t, team) {
			return true
		}
	}
	return false
}

// GeneratesCircleCI says whether the declaration's generated CI includes a
// CircleCI pipeline: gen.ci.generate is on and the CircleCI generator has a
// job for it ([hasCIJob]). Generated CI without a job is GitHub Actions only
// (auto-release and the other generated workflows): no .circleci/config.yml
// is generated, and CircleCI has nothing to build.
func GeneratesCircleCI(f Fields) bool {
	g := f.Gen
	return g != nil && g.CI != nil && g.CI.Generate != nil && *g.CI.Generate && hasCIJob(f)
}

// hasCIJob says whether the CircleCI generator has a job for the
// declaration: a Go or Node build, an image (a scaffold has a Dockerfile only
// where gen.ci.image.dockerfile names one), a chart, or the per-image
// pipeline of a multi-image repository, whatever its language.
func hasCIJob(f Fields) bool {
	g := f.Gen
	switch {
	case !generates(g.Flavours):
		return false
	case g.Language == gen.LanguageGo.String(), g.Language == gen.LanguageNode.String():
		return true
	case g.CI != nil && g.CI.Image != nil && g.CI.Image.Dockerfile != "":
		return true
	}
	for _, flavour := range g.Flavours {
		if flavour == gen.FlavourApp.String() || flavour == gen.FlavourMultiImage.String() {
			return true
		}
	}
	return false
}
