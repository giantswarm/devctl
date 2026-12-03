package reconcile

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/githubclient"
)

// RulesetName is the name of the repository ruleset the protection step
// writes: one per repository, the engine's own. Every other ruleset of the
// repository is left alone, unless the entry's pruneRulesets deletes the
// undeclared active ones.
const RulesetName = "devctl: default branch"

// LineGateRulesetName is the engine's second ruleset, written for an entry
// that declares a lineGate alone: the fork line's land gate.
const LineGateRulesetName = "devctl: line gate"

// ReviewRulesetName is the engine's ruleset of the review rule alone,
// written when [Runner.AlignFilesAppID] is set and the entry allows agent
// merges: the align-files and Renovate Apps, and the release App
// ([Runner.ReleaseAppID]) when set, bypass it, and not
// [RulesetName], whose required checks bind their pull requests as
// everyone's.
const ReviewRulesetName = "devctl: review"

// IsEngineRuleset says whether name is one of the rulesets the engine
// writes.
func IsEngineRuleset(name string) bool {
	return name == RulesetName || name == ReviewRulesetName || name == LineGateRulesetName
}

// defaultBranchRef is the ruleset condition that follows the repository's
// default branch, so a rename or a fork line's declared branch needs no
// change to the ruleset.
const defaultBranchRef = "~DEFAULT_BRANCH"

// gitHubActionsAppID is the id of the GitHub Actions App on github.com. A
// GitHub Actions gate is pinned to it in the ruleset, so no other
// integration satisfies the context.
const gitHubActionsAppID int64 = 15368

// renovateAppID is the id of the Renovate GitHub App on github.com. It
// bypasses the review in [ReviewRulesetName], so the automerge a repository
// configures in its own Renovate configuration lands a green dependency pull
// request; the required checks of [RulesetName] still hold it.
const renovateAppID int64 = 2740

// teamPrivacySecret is the privacy of a team GitHub shows to its members
// alone. Such a team cannot be a bypass actor of a ruleset: GitHub refuses
// it with 422.
const teamPrivacySecret = "secret"

// repositoryAdminRoleID is the id GitHub gives the repository role Admin in
// a bypass actor (Maintain is 2, Write 4).
const repositoryAdminRoleID int64 = 5

// stepProtection protects the default branch and keeps the required checks
// on the reported-only rule: a context is required once it has reported on
// the default branch or a recently merged pull request; a required context
// nothing reports, a CircleCI context without a job in the pipeline and an
// ignored context are removed; the entry's requiredChecks are required
// whatever reported and never removed. The protection is the repository
// ruleset [RulesetName] (stepRulesetProtection). [Runner.DevctlAppID] is
// what the ruleset's bypass list takes to be compared and written: a run
// without the id reads the repository's ruleset and compares its rules
// alone, reporting what only a run with the id writes; a repository without
// the ruleset yet keeps its classic branch protection, applied and verified
// in full, with the advisory finding [FindingRulesetsNotEnabled] naming the
// run that writes the ruleset. The reconciler's wiring passes the id; a
// devctl release alone changes no repository. Under the entry's
// pruneRulesets the undeclared active rulesets are deleted first by a run
// with the id; a run without it reports each as [FindingRulesetPending].
// The entry's lineGate adds the ruleset [LineGateRulesetName] (stepLineGate);
// [Runner.AlignFilesAppID] moves the review rule into [ReviewRulesetName]
// (stepReviewRuleset).
func (r *Runner) stepProtection(ctx context.Context, s *run, sr *StepResult) error {
	own, err := r.ownRuleset(ctx, s, sr)
	if err != nil {
		return err
	}
	have, gate := own.main, own.gate
	for _, rs := range own.prune {
		if r.DevctlAppID == 0 {
			s.report(sr, FindingRulesetPending,
				fmt.Sprintf("ruleset %q is neither declared nor the engine's, and the entry prunes such rulesets", rs.Name),
				"a run with --devctl-app-id, the reconciler's, deletes it; this run has no App id and deletes no ruleset")
			continue
		}
		err := s.plan(sr, fmt.Sprintf("delete ruleset %q (not declared, pruneRulesets)", rs.Name), func() error {
			_, err := r.GitHub.Repositories.DeleteRuleset(ctx, s.owner, s.name, rs.GetID())
			return err
		})
		if err != nil {
			return err
		}
	}
	if have == nil && r.DevctlAppID == 0 {
		s.report(sr, FindingRulesetsNotEnabled,
			fmt.Sprintf("classic branch protection: the ruleset %q is not written yet, and this run has no devctl App id to write it with its bypass actors (the owning team and the repository admins for pull requests, the devctl App for the reconciler)", RulesetName),
			"the reconciler's run passes --devctl-app-id and writes the ruleset, then removes the classic protection; a laptop run passes the App's numeric id (its settings page; not the client id) with --devctl-app-id")
		if err := r.stepClassicProtection(ctx, s, sr); err != nil {
			return err
		}
	} else if err := r.stepRulesetProtection(ctx, s, sr, have, own.review); err != nil {
		return err
	}
	return r.stepLineGate(ctx, s, sr, gate)
}

// stepLineGate keeps the ruleset [LineGateRulesetName] of the entry's
// lineGate: on the default branch and the declared maintenance branches, no
// deletion and the gate's checks, pinned to GitHub Actions, required for
// every push. It has no bypass actor, so the sync's App, the repository
// admins and the devctl App alike land only a commit the checks passed on;
// the App's bypass of [RulesetName] (bypassActors) lets its land past the
// pull-request rule and replace the line. Without a lineGate the gate
// ruleset is deleted. As the engine's other ruleset, it is written by a run
// with [Runner.DevctlAppID] alone; a run without the id reports the
// difference as [FindingRulesetPending]. have is the gate ruleset as
// ownRuleset read it, nil when there is none.
func (r *Runner) stepLineGate(ctx context.Context, s *run, sr *StepResult, have *github.RepositoryRuleset) error {
	g := s.fields.LineGate
	if g == nil && have == nil {
		return nil
	}
	var from, desired rulesetState
	if have != nil {
		from = stateOfRuleset(have)
	}
	var changes []string
	if g == nil {
		changes = []string{fmt.Sprintf("delete ruleset %q (no lineGate)", LineGateRulesetName)}
	} else {
		include := []string{defaultBranchRef}
		for _, b := range g.Branches {
			include = append(include, "refs/heads/"+b)
		}
		desired = rulesetState{
			enforcement: github.RulesetEnforcementActive,
			include:     include,
			checks:      ruleChecks(g.RequiredChecks, toSet(g.RequiredChecks), nil),
			noDeletion:  true,
			bypass:      []*github.BypassActor{},
		}
		if have == nil {
			// The creation names the target; what it adds is the checks.
			from = desired
			from.checks = nil
		}
		changes = diffRulesetStates(from, desired)
		if have == nil {
			changes = append([]string{fmt.Sprintf("create ruleset %q on %s, deletion forbidden, no bypass actor", LineGateRulesetName, describe(desired.include))}, changes...)
		}
	}
	if len(changes) == 0 {
		if sr.Summary != "" {
			sr.Summary += fmt.Sprintf("; ruleset %q on %s requires %s", LineGateRulesetName, describe(desired.include), describe(g.RequiredChecks))
		}
		return nil
	}
	if r.DevctlAppID == 0 {
		s.report(sr, FindingRulesetPending,
			fmt.Sprintf("the ruleset %q differs from the declared lineGate: %s", LineGateRulesetName, strings.Join(changes, "; ")),
			"a run with --devctl-app-id, the reconciler's, writes it; this run has no App id and writes no ruleset")
		return nil
	}
	return s.plan(sr, strings.Join(changes, "; "), func() error {
		if g == nil {
			_, err := r.GitHub.Repositories.DeleteRuleset(ctx, s.owner, s.name, have.GetID())
			return err
		}
		return r.writeRuleset(ctx, s, LineGateRulesetName, have, desired)
	})
}

// stepClassicProtection writes classic branch protection as the baseline
// says: the required reviews, administrators bound (EnforceAdmins), no force
// push, no deletion, the required checks on the reported-only rule with the
// baseline's strictness.
func (r *Runner) stepClassicProtection(ctx context.Context, s *run, sr *StepResult) error {
	b := s.baseline
	branch := s.branch()

	protection, known, err := r.classicProtection(ctx, s, sr, branch)
	if err != nil || !known {
		return err
	}

	// An entry that omits dismissStaleReviews leaves the repository's own
	// setting standing: the write replaces the whole protection, so it
	// carries the setting it read, and the omission is no drift of its own.
	dismissStale := protection.GetRequiredPullRequestReviews().GetDismissStaleReviews()
	if s.fields.DismissStaleReviews != nil {
		dismissStale = *s.fields.DismissStaleReviews
	}

	var current []string
	if protection != nil && protection.RequiredStatusChecks != nil && protection.RequiredStatusChecks.Checks != nil {
		for _, c := range *protection.RequiredStatusChecks.Checks {
			current = append(current, c.GetContext())
		}
	}

	reported, reportedKnown := r.reportedChecks(ctx, s, sr, branch)
	gates, pipelineKnown, err := r.gates(ctx, s)
	if err != nil {
		return err
	}
	want, err := requiredChecks(b, s.fields.RequiredChecks, current, reported, reportedKnown, gates, pipelineKnown)
	if err != nil {
		return err
	}

	var changes []string
	if protection == nil {
		changes = append(changes, "protect "+branch)
	} else if r.WriteClassicChecks == nil {
		if got := protection.GetRequiredPullRequestReviews().GetRequiredApprovingReviewCount(); got != b.RequiredReviews {
			changes = append(changes, fmt.Sprintf("required reviews %d → %d", got, b.RequiredReviews))
		}
		if got := protection.GetRequiredPullRequestReviews().GetDismissStaleReviews(); got != dismissStale {
			changes = append(changes, fmt.Sprintf("dismiss stale reviews %t → %t", got, dismissStale))
		}
		if got := protection.GetEnforceAdmins().GetEnabled(); got != b.EnforceAdmins {
			changes = append(changes, fmt.Sprintf("enforce admins %t → %t", got, b.EnforceAdmins))
		}
		if protection.GetAllowForcePushes().GetEnabled() {
			changes = append(changes, "forbid force pushes")
		}
		if protection.GetAllowDeletions().GetEnabled() {
			changes = append(changes, "forbid deletions")
		}
		if protection.RequiredStatusChecks != nil && protection.RequiredStatusChecks.Strict != b.StrictChecks && len(want) > 0 {
			changes = append(changes, fmt.Sprintf("strict checks %t → %t", protection.RequiredStatusChecks.Strict, b.StrictChecks))
		}
	}
	if !sameSet(current, want) {
		added, removed := diffNames(current, want)
		if len(added) > 0 {
			changes = append(changes, "require "+strings.Join(added, ", "))
		}
		if len(removed) > 0 {
			changes = append(changes, "stop requiring "+strings.Join(removed, ", "))
		}
	}
	if len(changes) == 0 {
		sr.Summary = fmt.Sprintf("%s protected; required: %s", branch, describe(want))
		return nil
	}

	return s.plan(sr, strings.Join(changes, "; "), func() error {
		if r.WriteClassicChecks != nil {
			return r.WriteClassicChecks(ctx, s.owner, s.name, branch, protection, want)
		}
		req := &github.ProtectionRequest{
			RequiredPullRequestReviews: &github.PullRequestReviewsEnforcementRequest{
				RequiredApprovingReviewCount: b.RequiredReviews,
				DismissStaleReviews:          dismissStale,
			},
			EnforceAdmins:    b.EnforceAdmins,
			AllowForcePushes: new(false),
			AllowDeletions:   new(false),
		}
		if len(want) > 0 {
			checks := make([]*github.RequiredStatusCheck, 0, len(want))
			for _, name := range want {
				checks = append(checks, &github.RequiredStatusCheck{Context: name})
			}
			req.RequiredStatusChecks = &github.RequiredStatusChecks{Strict: b.StrictChecks, Checks: &checks}
		}
		_, _, err := r.GitHub.Repositories.UpdateBranchProtection(ctx, s.owner, s.name, branch, req)
		return err
	})
}

// stepRulesetProtection protects the default branch with the repository
// ruleset [RulesetName]: the baseline's review requirement, the required
// checks on the reported-only rule, no deletion and no force push, and the
// devctl App, the repository admins and the owning team as bypass actors
// for pull requests unless the entry opts out of agent merges (agentMerge:
// false; see bypassActors). The ruleset targets the default branch
// wherever it moves. Classic branch protection gives way to the ruleset in
// the same run: its required checks are carried over, then it is removed.
// Rulesets the engine did not create are left alone and reported (see
// ownRuleset for the entry's pruneRulesets). have is
// the repository's ruleset as ownRuleset read it, nil when there is none;
// review is its [ReviewRulesetName] likewise. With [Runner.AlignFilesAppID]
// the review rule lives in the review ruleset instead (stepReviewRuleset),
// written before [RulesetName] drops the rule and deleted after it takes
// the rule back, so the review requirement never lapses.
//
// Without [Runner.DevctlAppID] the step reads and compares alone: the
// bypass list, whose App actor the id names, is neither compared nor
// written, and a difference in the rules or a classic protection still
// standing beside the ruleset is the finding [FindingRulesetPending] for
// the run that has the id; nothing is written.
func (r *Runner) stepRulesetProtection(ctx context.Context, s *run, sr *StepResult, have, review *github.RepositoryRuleset) error {
	b := s.baseline
	branch := s.branch()

	classic, known, err := r.classicProtection(ctx, s, sr, branch)
	if err != nil || (!known && have == nil) {
		return err
	}

	var from rulesetState
	switch {
	case have != nil:
		from = stateOfRuleset(have)
	case classic != nil:
		from = stateOfClassic(classic)
	}
	// Carry the repository's review requirements when splitting the rule or
	// moving it back on rollback. Only the baseline's review count and stale
	// approval setting are managed here; CODEOWNERS and the other fields stay.
	reviewParameters := from.reviewParameters
	if review != nil && review.Rules != nil && review.Rules.PullRequest != nil {
		reviewParameters = review.Rules.PullRequest
	}
	current := contexts(from.checks)

	reported, reportedKnown := r.reportedChecks(ctx, s, sr, branch)
	gates, pipelineKnown, err := r.gates(ctx, s)
	if err != nil {
		return err
	}
	want, err := requiredChecks(b, s.fields.RequiredChecks, current, reported, reportedKnown, gates, pipelineKnown)
	if err != nil {
		return err
	}
	if b.KeepRequiredChecks && have != nil {
		return r.stepRulesetChecks(ctx, s, sr, have, from, want)
	}
	// The bypass list takes the App id, and GitHub returns it to an identity
	// with write access to the ruleset alone: a read identity gets the
	// ruleset without the field, and an empty list it can read is an array.
	// Without either the list stays as it is, neither compared nor written.
	bypassReadable := have == nil || have.BypassActors != nil
	bypass := from.bypass
	if r.DevctlAppID != 0 && bypassReadable {
		bypass, err = r.bypassActors(ctx, s, sr, from.bypass)
		if err != nil {
			return err
		}
	}

	split := r.splitsReview(s, review)
	desired := rulesetState{
		enforcement: github.RulesetEnforcementActive,
		include:     []string{defaultBranchRef},
		pullRequest: !split,
		checks:      ruleChecks(want, r.actionsGates(b, s.fields.RequiredChecks), from.checks),
		strict:      b.StrictChecks,
		noDeletion:  true,
		noForcePush: true,
		bypass:      bypass,
		team:        s.team,
	}
	if !split {
		desired.reviews = b.RequiredReviews
		desired.dismissStale = s.dismissStaleReviews()
		desired.reviewParameters = reviewParameters
	}

	var changes []string
	switch {
	case have == nil && classic == nil:
		// The creation carries the baseline; what the repository adds are
		// its checks and its bypass actor.
		base := desired
		base.checks, base.bypass = nil, nil
		changes = append([]string{fmt.Sprintf("create ruleset %q", RulesetName)}, diffRulesetStates(base, desired)...)
	case have == nil:
		changes = append([]string{fmt.Sprintf("create ruleset %q", RulesetName)}, diffRulesetStates(from, desired)...)
	default:
		changes = diffRulesetStates(from, desired)
	}
	if r.DevctlAppID == 0 {
		// Read and compared; the write is the run's that has the id.
		var pending []string
		if classic != nil {
			pending = append(pending, fmt.Sprintf("the switch to the ruleset is pending: classic protection of %s still stands beside it", branch))
		}
		if len(changes) > 0 {
			pending = append(pending, "the ruleset differs from the declared protection: "+strings.Join(changes, "; "))
		}
		if len(pending) > 0 {
			s.report(sr, FindingRulesetPending,
				strings.Join(pending, "; "),
				"a run with --devctl-app-id, the reconciler's, writes the ruleset with its bypass actors and removes the classic protection; this run has no App id and writes neither")
		}
		sr.Summary = fmt.Sprintf("%s: ruleset %q; required: %s; bypass actors not compared (no devctl App id)", branch, RulesetName, describe(want))
		return r.stepReviewRuleset(ctx, s, sr, review, split, bypass, reviewParameters)
	}
	if split {
		if err := r.stepReviewRuleset(ctx, s, sr, review, split, bypass, reviewParameters); err != nil {
			return err
		}
	}
	if len(changes) > 0 {
		err := s.plan(sr, strings.Join(changes, "; "), func() error {
			return r.writeRulesetTeamRefused(ctx, s, sr, RulesetName, have, desired)
		})
		if err != nil {
			return err
		}
	}
	if classic != nil {
		err := s.plan(sr, "remove classic protection of "+branch, func() error {
			_, err := r.GitHub.Repositories.RemoveBranchProtection(ctx, s.owner, s.name, branch)
			return err
		})
		if err != nil {
			return err
		}
	}
	if !split {
		if err := r.stepReviewRuleset(ctx, s, sr, review, split, bypass, reviewParameters); err != nil {
			return err
		}
	}
	if len(sr.Changes) == 0 {
		sr.Summary = fmt.Sprintf("%s: ruleset %q; required: %s", branch, RulesetName, describe(want))
		if split {
			sr.Summary += fmt.Sprintf("; review in ruleset %q, which the align-files and Renovate Apps bypass", ReviewRulesetName)
		}
		if !bypassReadable {
			sr.Summary += "; bypass actors not readable by this identity, not compared"
		}
	}
	return nil
}

// stepRulesetChecks is the protection step of a run that changes the
// required checks alone (the baseline's KeepRequiredChecks, `devctl repo
// checks`) on a repository [RulesetName] protects: the ruleset's
// required_status_checks rule becomes want, and its other rules, target,
// enforcement and bypass actors are sent as they were read, so the write
// needs no devctl App id. A rule not there yet takes the baseline's
// strictness. from is have as stateOfRuleset reads it.
func (r *Runner) stepRulesetChecks(ctx context.Context, s *run, sr *StepResult, have *github.RepositoryRuleset, from rulesetState, want []string) error {
	desired := from
	desired.checks = ruleChecks(want, r.actionsGates(s.baseline, s.fields.RequiredChecks), from.checks)
	if from.checks == nil {
		desired.strict = s.baseline.StrictChecks
	}
	changes := diffRulesetStates(from, desired)
	if len(changes) == 0 {
		sr.Summary = fmt.Sprintf("%s: ruleset %q; required: %s", s.branch(), RulesetName, describe(want))
		return nil
	}
	return s.plan(sr, strings.Join(changes, "; "), func() error {
		var rules github.RepositoryRulesetRules
		if have.Rules != nil {
			rules = *have.Rules
		}
		rules.RequiredStatusChecks = nil
		if len(desired.checks) > 0 {
			params := github.RequiredStatusChecksRuleParameters{}
			if have.Rules != nil && have.Rules.RequiredStatusChecks != nil {
				params = *have.Rules.RequiredStatusChecks
			}
			params.RequiredStatusChecks = desired.checks
			params.StrictRequiredStatusChecksPolicy = desired.strict
			rules.RequiredStatusChecks = &params
		}
		// A nil bypass list (an identity that cannot read it) is omitted
		// and so kept; a read one is sent back unchanged.
		body := github.RepositoryRuleset{
			Name:         have.Name,
			Target:       have.Target,
			Enforcement:  have.Enforcement,
			BypassActors: have.BypassActors,
			Conditions:   have.Conditions,
			Rules:        &rules,
		}
		_, _, err := r.GitHub.Repositories.UpdateRuleset(ctx, s.owner, s.name, have.GetID(), body)
		return err
	})
}

// splitsReview says whether the review rule lives in [ReviewRulesetName]:
// the run has the align-files App's id or an opted-in Nancy App's id, and
// the entry allows agent merges.
// Under agentMerge: false nothing bypasses the review, so the rule stays
// in [RulesetName]. A run without [Runner.DevctlAppID] writes nothing and
// compares the rules alone, the reading of `repo status` among them: the
// review ruleset it finds (review) is the writing run's layout, not a
// drift.
func (r *Runner) splitsReview(s *run, review *github.RepositoryRuleset) bool {
	if !s.agentMerge() {
		return false
	}
	return r.AlignFilesAppID != 0 || (r.NancyAppID != 0 && s.nancyRemediation()) || (r.DevctlAppID == 0 && review != nil)
}

// stepReviewRuleset keeps the ruleset [ReviewRulesetName] of a run that
// splits the review rule out (split): on the default branch, the
// baseline's required reviews alone, with the bypass actors of
// [RulesetName] (bypass, as stepRulesetProtection worked them out) and the
// align-files and Renovate Apps, and the release App when
// [Runner.ReleaseAppID] is set, for pull requests beside them. An opted-in
// Go entry adds [Runner.NancyAppID] for its guarded remediation merges. The Apps
// bypass the review and nothing else: the required checks of [RulesetName],
// which they do not bypass, still hold their pull requests until they are
// green.
// Without split the ruleset is deleted. As the engine's other rulesets, it
// is written by a run with [Runner.DevctlAppID] alone; a run without the id
// reports the difference as [FindingRulesetPending]. have is the review
// ruleset as ownRuleset read it, nil when there is none.
func (r *Runner) stepReviewRuleset(ctx context.Context, s *run, sr *StepResult, have *github.RepositoryRuleset, split bool, bypass []*github.BypassActor, reviewParameters *github.PullRequestRuleParameters) error {
	if !split && have == nil {
		return nil
	}
	var from, desired rulesetState
	if have != nil {
		from = stateOfRuleset(have)
	}
	var changes []string
	if !split {
		changes = []string{fmt.Sprintf("delete ruleset %q (the review rule is back in %q)", ReviewRulesetName, RulesetName)}
	} else {
		desired = rulesetState{
			enforcement:      github.RulesetEnforcementActive,
			include:          []string{defaultBranchRef},
			pullRequest:      true,
			reviews:          s.baseline.RequiredReviews,
			dismissStale:     s.dismissStaleReviews(),
			reviewParameters: reviewParameters,
			bypass:           slices.Clone(bypass),
			team:             s.team,
		}
		if r.AlignFilesAppID != 0 {
			desired.bypass = append(desired.bypass, appActor(r.AlignFilesAppID), appActor(renovateAppID))
		}
		if r.NancyAppID != 0 && s.nancyRemediation() {
			desired.bypass = append(desired.bypass, appActor(r.NancyAppID))
		}
		if r.ReleaseAppID != 0 {
			desired.bypass = append(desired.bypass, appActor(r.ReleaseAppID))
		}
		if r.DevctlAppID == 0 || (have != nil && have.BypassActors == nil) {
			// Without the devctl App id, or not readable by this identity,
			// the list is neither compared nor written.
			desired.bypass = from.bypass
		}
		if have == nil {
			// The creation names the rule; what it adds is the bypass list.
			from = desired
			from.bypass = nil
		}
		changes = diffRulesetStates(from, desired)
		if have == nil {
			changes = append([]string{fmt.Sprintf("create ruleset %q, %d required review(s)", ReviewRulesetName, desired.reviews)}, changes...)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	if r.DevctlAppID == 0 {
		s.report(sr, FindingRulesetPending,
			fmt.Sprintf("the ruleset %q differs from the declared review rule: %s", ReviewRulesetName, strings.Join(changes, "; ")),
			"a run with --devctl-app-id, the reconciler's, writes it; this run has no App id and writes no ruleset")
		return nil
	}
	return s.plan(sr, strings.Join(changes, "; "), func() error {
		if !split {
			_, err := r.GitHub.Repositories.DeleteRuleset(ctx, s.owner, s.name, have.GetID())
			return err
		}
		return r.writeRulesetTeamRefused(ctx, s, sr, ReviewRulesetName, have, desired)
	})
}

// writeRulesetTeamRefused writes the ruleset name as writeRuleset does and,
// when GitHub refuses the owning team as bypass actor (422), reports it and
// writes the ruleset without the team: GitHub's own judgment on the team,
// beyond what its privacy shows.
func (r *Runner) writeRulesetTeamRefused(ctx context.Context, s *run, sr *StepResult, name string, have *github.RepositoryRuleset, desired rulesetState) error {
	err := r.writeRuleset(ctx, s, name, have, desired)
	if statusCode(err) != 422 || s.team == nil || !hasActor(desired.bypass, teamActor(s.team.GetID())) {
		return err
	}
	s.report(sr, FindingTeamBypassRefused,
		fmt.Sprintf("GitHub refused team %s (privacy %s) as bypass actor of the ruleset %q: %v; the ruleset is written with the App and the repository admins", s.team.GetSlug(), s.team.GetPrivacy(), name, err),
		teamBypassFix(s.owner, s.team.GetSlug()))
	without := desired
	without.bypass = slices.DeleteFunc(slices.Clone(desired.bypass), func(a *github.BypassActor) bool {
		return actorKey(a) == actorKey(teamActor(s.team.GetID()))
	})
	return r.writeRuleset(ctx, s, name, have, without)
}

// classicProtection reads the classic branch protection of branch, nil when
// the branch has none. In check mode a forbidden read is reported unchecked
// and known is false, so an unreadable protection is never taken for absent.
// Repair mode requires the read to succeed before planning any migration.
func (r *Runner) classicProtection(ctx context.Context, s *run, sr *StepResult, branch string) (protection *github.Protection, known bool, err error) {
	protection, resp, err := r.GitHub.Repositories.GetBranchProtection(ctx, s.owner, s.name, branch)
	switch {
	case errors.Is(err, github.ErrBranchNotProtected) || isNotFound(resp, err):
		return nil, true, nil
	case s.req.Mode == ModeCheck && isForbidden(err):
		sr.Findings = append(sr.Findings, Finding{
			Kind:     FindingUnchecked,
			Message:  fmt.Sprintf("cannot read classic protection with this token on %s; classic protection check skipped", branch),
			Fix:      "run with a token that has administration: read permission to check classic protection and any pending migration to rulesets",
			Advisory: true,
		})
		sr.Summary = "classic protection check skipped"
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return protection, true, nil
}

// engineRulesets are the engine's rulesets of a repository, read in full,
// each nil when there is none, and the undeclared ones the entry prunes.
type engineRulesets struct {
	main, review, gate *github.RepositoryRuleset
	prune              []*github.RepositoryRuleset
}

// ownRuleset reads the repository's own rulesets and returns the engine's
// with their rules: [RulesetName], [ReviewRulesetName] and
// [LineGateRulesetName]. Every other one is left alone — the engine
// writes its own and nothing else — and reported unless
// the entry declares it in rulesets, the team's decision to keep it. Under
// the entry's pruneRulesets an undeclared active one is returned in prune
// instead, for the step to delete: the declaration is then the whole set. A
// ruleset with enforcement disabled enforces nothing, so it neither
// conflicts with the engine's nor leaves a person anything to weigh: it is
// passed over declared or not. One on evaluate is reported, its rules being
// live in the audit log. A declared name the repository carries no ruleset
// for is reported in turn, so that a deleted ruleset does not leave the
// declaration standing. The organization's rulesets are not read.
func (r *Runner) ownRuleset(ctx context.Context, s *run, sr *StepResult) (engineRulesets, error) {
	var own engineRulesets
	list, err := ListRepositoryRulesets(ctx, r.GitHub, s.owner, s.name)
	if err != nil {
		return own, err
	}
	declared := toSet(s.fields.Rulesets)
	carried := make(map[string]bool, len(list))
	summaries := map[string]*github.RepositoryRuleset{}
	for _, rs := range list {
		carried[rs.Name] = true
		switch {
		case IsEngineRuleset(rs.Name):
			summaries[rs.Name] = rs
		case rs.Enforcement == github.RulesetEnforcementDisabled, declared[rs.Name]:
		case s.fields.PruneRulesets && rs.Enforcement == github.RulesetEnforcementActive:
			own.prune = append(own.prune, rs)
		default:
			s.report(sr, FindingForeignRuleset,
				fmt.Sprintf("ruleset %q is not the engine's and is left alone", rs.Name),
				fmt.Sprintf("name it in the entry's rulesets to keep it knowingly, delete it, or set the entry's pruneRulesets to have the reconciler delete every undeclared active ruleset; the engine manages %q alone", RulesetName))
		}
	}
	for _, name := range s.fields.Rulesets {
		if !carried[name] {
			s.report(sr, FindingDeclaredRulesetMissing,
				fmt.Sprintf("the entry declares the ruleset %q, which the repository does not carry", name),
				"create the ruleset on GitHub, or drop the name from the entry's rulesets; the engine creates no ruleset but its own")
		}
	}
	// The list carries the summary; the rules, conditions and bypass actors
	// come with the ruleset itself.
	for _, read := range []struct {
		name string
		into **github.RepositoryRuleset
	}{{RulesetName, &own.main}, {ReviewRulesetName, &own.review}, {LineGateRulesetName, &own.gate}} {
		if *read.into, err = r.ruleset(ctx, s, summaries[read.name]); err != nil {
			return own, err
		}
	}
	return own, nil
}

// ruleset reads the ruleset of a summary in full, nil for no summary.
func (r *Runner) ruleset(ctx context.Context, s *run, summary *github.RepositoryRuleset) (*github.RepositoryRuleset, error) {
	if summary == nil {
		return nil, nil
	}
	rs, _, err := r.GitHub.Repositories.GetRuleset(ctx, s.owner, s.name, summary.GetID(), false)
	return rs, err
}

// reportedChecks asks Checks which contexts have reported on branch; known
// is false when the answer is not to be had, and the reason is logged or
// reported so that nothing is required or removed on a guess. The
// discovery is read once per run and shared by every step that asks, the
// error included: one page of the recently merged pull requests, and the
// statuses and check runs of the newest head.
func (r *Runner) reportedChecks(ctx context.Context, s *run, sr *StepResult, branch string) (reported []string, known bool) {
	if r.Checks == nil {
		return nil, false
	}
	if !s.reportedRead {
		s.reported, s.reportedErr = r.Checks.ReportedChecks(ctx, s.repo, branch)
		s.reportedRead = true
	}
	reported, err := s.reported, s.reportedErr
	switch code := statusCode(err); {
	case err == nil:
		return reported, true
	case isNotFound(nil, err), githubclient.IsNotFound(err):
		// No commit on the branch, or no pull request merged into it:
		// nothing has reported yet.
		fmt.Fprintf(s.log, "%s/%s %s: nothing has reported on %s yet\n", s.owner, s.name, sr.Step, branch)
	case code == 401 || code == 403:
		// Discovery reads statuses and check runs, which an App token can
		// only do with the statuses and checks read permissions.
		s.report(sr, FindingUnchecked,
			fmt.Sprintf("cannot read the checks reported on %s with this token: %v", branch, err),
			"grant the token the commit-status and checks read permissions (statuses: read, checks: read); the conditional checks are required on a later run")
	default:
		s.report(sr, FindingUnchecked,
			fmt.Sprintf("cannot read the checks reported on %s: %v", branch, err),
			"the read failed for a reason other than access; the conditional checks are required on a later run")
	}
	return nil, false
}

// writeRuleset creates the engine's ruleset name from st, or updates have to
// it.
func (r *Runner) writeRuleset(ctx context.Context, s *run, name string, have *github.RepositoryRuleset, st rulesetState) error {
	body := st.ruleset(name, have)
	if have == nil {
		_, _, err := r.GitHub.Repositories.CreateRuleset(ctx, s.owner, s.name, body)
		return err
	}
	_, _, err := r.GitHub.Repositories.UpdateRuleset(ctx, s.owner, s.name, have.GetID(), body)
	return err
}

// bypassActors is the ruleset's bypass list, none when the entry opts out
// of agent merges (agentMerge: false): the devctl App for pull requests
// and, beside it, the repository admins and the owning team in the same
// mode. GitHub evaluates a request under the App's user access token as the
// person, not as the App, so the App's bypass covers the App acting as
// itself — which devctl never does — while the admins' and the team's cover
// a person merging their own green pull request through their token: a
// member of the owning team in its repositories, an admin in every aligned
// repository, as classic protection without enforce_admins let them; direct
// pushes stay forbidden and every bypass is audited. A secret team cannot
// be a bypass actor: it is reported with the fix and the App and the admins
// stand. A run without a team (an undeclared entry) keeps the team actors
// the ruleset has. The entry's lineGate adds the sync's App in every mode,
// whatever agentMerge says: its land replaces the line without a pull
// request, within the gate ruleset no actor bypasses (stepLineGate). current
// is the bypass list of the ruleset as it is.
func (r *Runner) bypassActors(ctx context.Context, s *run, sr *StepResult, current []*github.BypassActor) ([]*github.BypassActor, error) {
	actors, err := r.mergeActors(ctx, s, sr, current)
	if err != nil {
		return nil, err
	}
	if g := s.fields.LineGate; g != nil && g.App != 0 {
		actors = append(actors, lineAppActor(g.App))
	}
	return actors, nil
}

// mergeActors are the bypass actors for pull requests (see bypassActors).
func (r *Runner) mergeActors(ctx context.Context, s *run, sr *StepResult, current []*github.BypassActor) ([]*github.BypassActor, error) {
	if !s.agentMerge() {
		return nil, nil
	}
	actors := []*github.BypassActor{appActor(r.DevctlAppID), adminActor()}
	team, err := r.owningTeam(ctx, s)
	if err != nil {
		return nil, err
	}
	switch {
	case team == nil:
		for _, a := range current {
			if actorType(a) == github.BypassActorTypeTeam {
				actors = append(actors, a)
			}
		}
	case team.GetPrivacy() == teamPrivacySecret:
		s.report(sr, FindingTeamBypassRefused,
			fmt.Sprintf("team %s is secret and cannot be a bypass actor of the ruleset: the App and the repository admins stand, so a member's own pull request does not merge through the API without a second review unless they are an admin", team.GetSlug()),
			teamBypassFix(s.owner, team.GetSlug()))
	default:
		actors = append(actors, teamActor(team.GetID()))
	}
	return actors, nil
}

// owningTeam reads the team whose file declares the entry — the
// organization's team of the team file's slug — once per run; nil when the
// run has no team (an undeclared entry).
func (r *Runner) owningTeam(ctx context.Context, s *run) (*github.Team, error) {
	if s.req.Team == "" {
		return nil, nil
	}
	if !s.teamRead {
		s.team, _, s.teamErr = r.GitHub.Teams.GetTeamBySlug(ctx, s.owner, s.req.Team)
		s.teamRead = true
	}
	if s.teamErr != nil {
		return nil, fmt.Errorf("team %s/%s: %w", s.owner, s.req.Team, s.teamErr)
	}
	return s.team, nil
}

// teamBypassFix is the fix of a team GitHub does not take as bypass actor.
func teamBypassFix(owner, slug string) string {
	return fmt.Sprintf("make %s/%s a visible team of the organization (privacy: closed, in the team's settings); the next run adds it beside the App and the repository admins", owner, slug)
}

// appActor is a GitHub App as bypass actor for pull requests.
func appActor(id int64) *github.BypassActor {
	return &github.BypassActor{
		ActorID:    new(id),
		ActorType:  new(github.BypassActorTypeIntegration),
		BypassMode: new(github.BypassModePullRequest),
	}
}

// lineAppActor is a fork line's sync App as bypass actor in every mode: its
// direct push of a checked commit passes the pull-request and
// non-fast-forward rules.
func lineAppActor(id int64) *github.BypassActor {
	return &github.BypassActor{
		ActorID:    new(id),
		ActorType:  new(github.BypassActorTypeIntegration),
		BypassMode: new(github.BypassModeAlways),
	}
}

// adminActor is the repository role Admin as bypass actor for pull
// requests: what classic protection without enforce_admins granted the
// administrators, on the record this time.
func adminActor() *github.BypassActor {
	return &github.BypassActor{
		ActorID:    new(repositoryAdminRoleID),
		ActorType:  new(github.BypassActorTypeRepositoryRole),
		BypassMode: new(github.BypassModePullRequest),
	}
}

// teamActor is a team as bypass actor for pull requests.
func teamActor(id int64) *github.BypassActor {
	return &github.BypassActor{
		ActorID:    new(id),
		ActorType:  new(github.BypassActorTypeTeam),
		BypassMode: new(github.BypassModePullRequest),
	}
}

// rulesetState is the ruleset as the step compares it: its rules as data,
// without ids, links and timestamps. The classic protection it replaces
// reads into the same shape.
type rulesetState struct {
	enforcement github.RulesetEnforcement
	include     []string
	// pullRequest is the pull_request rule, which reviews and dismissStale
	// configure.
	pullRequest  bool
	reviews      int
	dismissStale bool
	// reviewParameters preserves the fields outside the managed review count
	// and stale approval setting, including when the rule moves rulesets.
	reviewParameters *github.PullRequestRuleParameters
	// checks is the required_status_checks rule; nil when there is none.
	checks      []*github.RuleStatusCheck
	strict      bool
	noDeletion  bool
	noForcePush bool
	bypass      []*github.BypassActor
	// team is the owning team, when the run read it: the name of its actor
	// in the description of a change. The comparison is by id.
	team *github.Team
}

func stateOfRuleset(rs *github.RepositoryRuleset) rulesetState {
	st := rulesetState{enforcement: rs.Enforcement, bypass: rs.BypassActors}
	if rs.Conditions != nil && rs.Conditions.RefName != nil {
		st.include = rs.Conditions.RefName.Include
	}
	if rules := rs.Rules; rules != nil {
		if pr := rules.PullRequest; pr != nil {
			st.pullRequest = true
			st.reviews = pr.RequiredApprovingReviewCount
			st.dismissStale = pr.DismissStaleReviewsOnPush
			st.reviewParameters = pr
		}
		if rc := rules.RequiredStatusChecks; rc != nil {
			st.checks = rc.RequiredStatusChecks
			st.strict = rc.StrictRequiredStatusChecksPolicy
		}
		st.noDeletion = rules.Deletion != nil
		st.noForcePush = rules.NonFastForward != nil
	}
	return st
}

// stateOfClassic reads a classic branch protection into the ruleset's shape,
// so that the migration is described as the differences between the two.
func stateOfClassic(p *github.Protection) rulesetState {
	st := rulesetState{
		enforcement:  github.RulesetEnforcementActive,
		include:      []string{defaultBranchRef},
		pullRequest:  true,
		reviews:      p.GetRequiredPullRequestReviews().GetRequiredApprovingReviewCount(),
		dismissStale: p.GetRequiredPullRequestReviews().GetDismissStaleReviews(),
		noDeletion:   !p.GetAllowDeletions().GetEnabled(),
		noForcePush:  !p.GetAllowForcePushes().GetEnabled(),
		reviewParameters: &github.PullRequestRuleParameters{
			RequireCodeOwnerReview:         p.GetRequiredPullRequestReviews().GetRequireCodeOwnerReviews(),
			RequireLastPushApproval:        p.GetRequiredPullRequestReviews().GetRequireLastPushApproval(),
			RequiredReviewThreadResolution: p.GetRequiredConversationResolution().GetEnabled(),
		},
	}
	if rc := p.RequiredStatusChecks; rc != nil {
		st.strict = rc.Strict
		if rc.Checks != nil {
			for _, c := range *rc.Checks {
				st.checks = append(st.checks, &github.RuleStatusCheck{Context: c.GetContext(), IntegrationID: c.AppID})
			}
		}
	}
	return st
}

// ruleset is the API object of the state, the ruleset name: the engine's
// rules over the rules of have it does not manage, which stay. An empty
// bypass list is sent as such, since an omitted one keeps the actors the
// ruleset has.
func (st rulesetState) ruleset(name string, have *github.RepositoryRuleset) github.RepositoryRuleset {
	var rules github.RepositoryRulesetRules
	if have != nil && have.Rules != nil {
		rules = *have.Rules
	}
	rules.PullRequest = nil
	if st.pullRequest {
		var policy github.PullRequestRuleParameters
		if st.reviewParameters != nil {
			policy = *st.reviewParameters
		}
		policy.RequiredApprovingReviewCount = st.reviews
		policy.DismissStaleReviewsOnPush = st.dismissStale
		rules.PullRequest = &policy
	}
	rules.RequiredStatusChecks = nil
	if len(st.checks) > 0 {
		rules.RequiredStatusChecks = &github.RequiredStatusChecksRuleParameters{
			RequiredStatusChecks:             st.checks,
			StrictRequiredStatusChecksPolicy: st.strict,
		}
	}
	rules.Deletion, rules.NonFastForward = nil, nil
	if st.noDeletion {
		rules.Deletion = &github.EmptyRuleParameters{}
	}
	if st.noForcePush {
		rules.NonFastForward = &github.EmptyRuleParameters{}
	}
	bypass := st.bypass
	if bypass == nil {
		bypass = []*github.BypassActor{}
	}
	return github.RepositoryRuleset{
		Name:         name,
		Target:       new(github.RulesetTargetBranch),
		Enforcement:  st.enforcement,
		BypassActors: bypass,
		Conditions: &github.RepositoryRulesetConditions{
			RefName: &github.RepositoryRulesetRefConditionParameters{Include: st.include, Exclude: []string{}},
		},
		Rules: &rules,
	}
}

// diffRulesetStates describes what turns from into to, one change per
// difference; nothing when they are the same.
func diffRulesetStates(from, to rulesetState) []string {
	var changes []string
	if from.enforcement != to.enforcement {
		changes = append(changes, fmt.Sprintf("enforcement %s → %s", from.enforcement, to.enforcement))
	}
	if !slices.Equal(from.include, to.include) {
		changes = append(changes, fmt.Sprintf("target %s → %s", describe(from.include), describe(to.include)))
	}
	if from.pullRequest != to.pullRequest {
		if to.pullRequest {
			changes = append(changes, "require pull requests")
		} else {
			changes = append(changes, "stop requiring pull requests")
		}
	}
	// A dropped pull_request rule takes its reviews with it.
	if from.reviews != to.reviews && to.pullRequest {
		changes = append(changes, fmt.Sprintf("required reviews %d → %d", from.reviews, to.reviews))
	}
	if from.dismissStale != to.dismissStale && to.pullRequest {
		changes = append(changes, fmt.Sprintf("dismiss stale reviews %t → %t", from.dismissStale, to.dismissStale))
	}
	if !from.noForcePush && to.noForcePush {
		changes = append(changes, "forbid force pushes")
	}
	if from.noForcePush && !to.noForcePush {
		changes = append(changes, "allow force pushes")
	}
	if !from.noDeletion && to.noDeletion {
		changes = append(changes, "forbid deletions")
	}
	added, removed := diffNames(contexts(from.checks), contexts(to.checks))
	if len(added) > 0 {
		changes = append(changes, "require "+strings.Join(added, ", "))
	}
	if len(removed) > 0 {
		changes = append(changes, "stop requiring "+strings.Join(removed, ", "))
	}
	pins := map[string]*int64{}
	for _, c := range from.checks {
		pins[c.Context] = c.IntegrationID
	}
	for _, c := range to.checks {
		was, ok := pins[c.Context]
		switch {
		case !ok || sameID(was, c.IntegrationID):
		case c.IntegrationID == nil:
			changes = append(changes, fmt.Sprintf("unpin %s", c.Context))
		default:
			changes = append(changes, fmt.Sprintf("pin %s to app %d", c.Context, *c.IntegrationID))
		}
	}
	if len(to.checks) > 0 && from.strict != to.strict {
		changes = append(changes, fmt.Sprintf("strict checks %t → %t", from.strict, to.strict))
	}
	if !sameActors(from.bypass, to.bypass) {
		switch len(to.bypass) {
		case 0:
			changes = append(changes, "remove bypass actors")
		case 1:
			changes = append(changes, "bypass actor: "+describeActors(to.bypass, to.team))
		default:
			changes = append(changes, "bypass actors: "+describeActors(to.bypass, to.team))
		}
	}
	return changes
}

// ruleChecks turns the required contexts into the rule's checks. A GitHub
// Actions gate is pinned to the GitHub Actions App, so no other integration
// satisfies it; any other context keeps the pin it has, none for a CircleCI
// status.
func ruleChecks(want []string, actions map[string]bool, current []*github.RuleStatusCheck) []*github.RuleStatusCheck {
	pins := map[string]*int64{}
	for _, c := range current {
		pins[c.Context] = c.IntegrationID
	}
	checks := make([]*github.RuleStatusCheck, 0, len(want))
	for _, name := range want {
		id := pins[name]
		if actions[name] {
			id = new(gitHubActionsAppID)
		}
		checks = append(checks, &github.RuleStatusCheck{Context: name, IntegrationID: id})
	}
	return checks
}

// actionsGates are the contexts known to be GitHub Actions checks: the
// baseline's gates and the entry's declared requiredChecks.
func (r *Runner) actionsGates(b Baseline, declared []string) map[string]bool {
	if r.PreserveCheckSources {
		return nil
	}
	return toSet(slices.Concat(b.RequiredChecks, b.RequiredChecksIfReported, declared))
}

// sameID says whether two optional ids are both absent or the same.
func sameID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func contexts(checks []*github.RuleStatusCheck) []string {
	names := make([]string, 0, len(checks))
	for _, c := range checks {
		names = append(names, c.Context)
	}
	return names
}

// sameActors says whether two bypass lists name the same actors in the same
// modes, in any order: the lists are compared as sets.
func sameActors(a, b []*github.BypassActor) bool {
	return sameSet(actorKeys(a), actorKeys(b))
}

// actorKey identifies a bypass actor: its type, id and mode.
func actorKey(a *github.BypassActor) string {
	return fmt.Sprintf("%s/%d/%s", actorType(a), a.GetActorID(), bypassMode(a))
}

// actorType and bypassMode are the actor's type and mode, "" when unset.
func actorType(a *github.BypassActor) github.BypassActorType {
	if a.ActorType == nil {
		return ""
	}
	return *a.ActorType
}

func bypassMode(a *github.BypassActor) github.BypassMode {
	if a.BypassMode == nil {
		return ""
	}
	return *a.BypassMode
}

func actorKeys(actors []*github.BypassActor) []string {
	out := make([]string, 0, len(actors))
	for _, a := range actors {
		out = append(out, actorKey(a))
	}
	return out
}

// hasActor says whether actors holds actor: same type, id and mode.
func hasActor(actors []*github.BypassActor, actor *github.BypassActor) bool {
	return slices.Contains(actorKeys(actors), actorKey(actor))
}

func describeActors(actors []*github.BypassActor, team *github.Team) string {
	out := make([]string, 0, len(actors))
	for _, a := range actors {
		out = append(out, describeActor(a, team))
	}
	return strings.Join(out, ", ")
}

// describeActor is "App 123 on pull requests" for the devctl App, "App 123
// always" for a line's sync App,
// "repository admins on pull requests" for the admin role, "team <slug> on
// pull requests" for the owning team (by id for any other team), "<type>
// <id> (<mode>)" for any other actor.
func describeActor(a *github.BypassActor, team *github.Team) string {
	kind, mode := actorType(a), bypassMode(a)
	if kind == github.BypassActorTypeIntegration && mode == github.BypassModeAlways {
		return fmt.Sprintf("App %d always", a.GetActorID())
	}
	if mode != github.BypassModePullRequest {
		return fmt.Sprintf("%s %d (%s)", kind, a.GetActorID(), mode)
	}
	switch kind {
	case github.BypassActorTypeIntegration:
		return fmt.Sprintf("App %d on pull requests", a.GetActorID())
	case github.BypassActorTypeRepositoryRole:
		if a.GetActorID() == repositoryAdminRoleID {
			return "repository admins on pull requests"
		}
		return fmt.Sprintf("repository role %d on pull requests", a.GetActorID())
	case github.BypassActorTypeTeam:
		if team != nil && team.GetID() == a.GetActorID() {
			return fmt.Sprintf("team %s on pull requests", team.GetSlug())
		}
		return fmt.Sprintf("team %d on pull requests", a.GetActorID())
	}
	return fmt.Sprintf("%s %d (%s)", kind, a.GetActorID(), mode)
}

// gates returns the contexts required once they have reported: the
// pipeline's branch-side jobs (known as pipelineGates says) and Heimdall's
// gatekeeper when the default branch has a tests/e2e directory.
func (r *Runner) gates(ctx context.Context, s *run) (gates []string, known bool, err error) {
	gates, known, err = r.pipelineGates(ctx, s)
	if err != nil {
		return nil, false, err
	}
	_, dir, resp, err := r.GitHub.Repositories.GetContents(ctx, s.owner, s.name, E2ETestsDir, &github.RepositoryContentGetOptions{Ref: s.branch()})
	switch {
	case isNotFound(resp, err):
	case err != nil:
		return nil, false, fmt.Errorf("%s: %s: %w", s.slug(), E2ETestsDir, err)
	case dir != nil:
		gates = append(gates, HeimdallContext)
	}
	return gates, known, nil
}

// pipelineGates reads the pipeline — the request's documents, the
// repository's generated .circleci, or, while the default branch has none,
// the one the open align-files pull request brings, else the hand-kept
// config.yml of the default branch — and returns the contexts of its
// branch-side jobs; known is false when there is no pipeline file. Reading
// the pull request's pipeline lets a repository move from a hand-kept
// pipeline to the generated one: the old pipeline's contexts are stale
// against it and stop being required, so the pull request can merge; the
// generated jobs are required once they have reported on the default
// branch, by the run after the merge. A hand-kept pipeline's jobs are the
// repository's own: candidates like the generated ones, but never known, so
// no CircleCI context is removed on a reading of a file the generator does
// not write (dynamic configuration, anchors). Under the baseline's
// KeepRequiredChecks only the request's pipeline is known: one read from the
// repository still names candidates, but removes no CircleCI context.
func (r *Runner) pipelineGates(ctx context.Context, s *run) (gates []string, known bool, err error) {
	files := s.req.Pipeline
	told := files != nil
	if files == nil {
		files, err = r.pipelineFiles(ctx, s, s.branch())
		if err != nil {
			return nil, false, err
		}
	}
	if files == nil {
		files, err = r.alignPipelineFiles(ctx, s)
		if err != nil {
			return nil, false, err
		}
	}
	handKept := false
	if files == nil {
		config, found, err := r.fileContent(ctx, s.owner, s.name, circleCIConfig, s.branch())
		if err != nil {
			return nil, false, err
		}
		if found {
			files, handKept = [][]byte{config}, true
		}
	}
	if len(files) == 0 {
		return nil, false, nil
	}
	gates, err = GateContexts(files...)
	if err != nil {
		return nil, false, fmt.Errorf("%s: .circleci: %w", s.slug(), err)
	}
	return gates, !handKept && (told || !s.baseline.KeepRequiredChecks), nil
}

// pipelineFiles reads the generated pipeline's files at ref; nil when it
// has none.
func (r *Runner) pipelineFiles(ctx context.Context, s *run, ref string) ([][]byte, error) {
	var files [][]byte
	for _, name := range PipelineFiles {
		data, found, err := r.fileContent(ctx, s.owner, s.name, ".circleci/"+name, ref)
		if err != nil {
			return nil, err
		}
		if found {
			files = append(files, data)
		}
	}
	return files, nil
}

// alignPipelineFiles reads the generated pipeline the open align-files pull
// request into the default branch brings; nil when there is no such pull
// request or it brings none. Only the App's own pull request counts: one a
// person opens from the branch does not change what is required.
func (r *Runner) alignPipelineFiles(ctx context.Context, s *run) ([][]byte, error) {
	open, _, err := r.GitHub.PullRequests.List(ctx, s.owner, s.name, &github.PullRequestListOptions{
		State: stateOpen,
		Head:  s.owner + ":" + AlignFilesBranch,
		Base:  s.branch(),
	})
	if err != nil {
		return nil, fmt.Errorf("%s: align-files pull request: %w", s.slug(), err)
	}
	i := slices.IndexFunc(open, func(pr *github.PullRequest) bool { return pr.GetUser().GetLogin() == AlignFilesLogin })
	if i < 0 {
		return nil, nil
	}
	pr := open[i]
	files, err := r.pipelineFiles(ctx, s, pr.GetHead().GetRef())
	if err != nil {
		return nil, err
	}
	if files != nil {
		fmt.Fprintf(s.log, "%s/%s %s: the required CircleCI contexts follow the generated pipeline of align-files pull request #%d\n", s.owner, s.name, StepProtection, pr.GetNumber())
	}
	return files, nil
}

// requiredChecks computes the required contexts: the baseline's
// unconditional checks and the entry's declared ones, whatever reported;
// the currently required ones that are neither ignored, nor CircleCI jobs
// the pipeline no longer has, nor unreported (when what reported is known);
// and the candidates — the baseline's conditional checks and the pipeline's
// gates — once they have reported. A declared context is in the first set,
// so neither the ignore rule nor the ghost removal reaches it. Nothing is
// added or removed on a guess: an unknown pipeline keeps every CircleCI
// context, unknown reports keep every current context.
func requiredChecks(b Baseline, declared, current, reported []string, reportedKnown bool, gates []string, pipelineKnown bool) ([]string, error) {
	ignored := make([]*regexp.Regexp, 0, len(b.IgnoredChecks))
	for _, expr := range b.IgnoredChecks {
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("baseline IgnoredChecks %q: %w", expr, err)
		}
		ignored = append(ignored, re)
	}
	isIgnored := func(name string) bool {
		for _, re := range ignored {
			if re.MatchString(name) {
				return true
			}
		}
		return false
	}
	isReported := toSet(reported)
	stale := toSet(StaleCircleCIContexts(current, gates))

	var want []string
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			want = append(want, name)
		}
	}
	for _, name := range append(append([]string{}, b.RequiredChecks...), declared...) {
		add(name)
	}
	for _, name := range current {
		switch {
		case isIgnored(name):
		case pipelineKnown && stale[name]:
		case reportedKnown && !isReported[name] && !b.KeepRequiredChecks:
		default:
			add(name)
		}
	}
	if reportedKnown {
		for _, name := range append(append([]string{}, b.RequiredChecksIfReported...), gates...) {
			if isReported[name] && !isIgnored(name) {
				add(name)
			}
		}
	}
	return want, nil
}

// statusCode is the HTTP status of a go-github error, 0 for any other.
func statusCode(err error) int {
	var ghErr *github.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		return ghErr.Response.StatusCode
	}
	return 0
}

func toSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// diffNames returns what want adds to and removes from current.
func diffNames(current, want []string) (added, removed []string) {
	has, wants := toSet(current), toSet(want)
	for _, n := range want {
		if !has[n] {
			added = append(added, n)
		}
	}
	for _, n := range current {
		if !wants[n] {
			removed = append(removed, n)
		}
	}
	return added, removed
}

func describe(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

func (s *run) nancyRemediation() bool {
	return s.fields.Gen != nil && s.fields.Gen.Language == "go" && s.fields.Gen.NancyRemediation
}
