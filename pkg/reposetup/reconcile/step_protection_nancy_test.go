package reconcile

import (
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
)

func TestNancyReviewBypass(t *testing.T) {
	const nancyAppID int64 = 414149
	optedIn := strings.Replace(entryYAML, "language: go", "language: go\n    nancyRemediation: true", 1)
	for _, tc := range []struct {
		name       string
		entry      string
		appID      int64
		alignAppID int64
		wantBypass bool
	}{
		{"opted in", optedIn, nancyAppID, testAlignAppID, true},
		{"without align App", optedIn, nancyAppID, 0, true},
		{"not opted in", entryYAML, nancyAppID, testAlignAppID, false},
		{"App not configured", optedIn, 0, testAlignAppID, false},
		{"agent merges disabled", optedIn + "  agentMerge: false\n", nancyAppID, testAlignAppID, false},
		{"not a Go repository", strings.Replace(optedIn, "language: go", "language: generic", 1), nancyAppID, testAlignAppID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.entry)
			h.runner.NancyAppID = tc.appID
			h.runner.AlignFilesAppID = tc.alignAppID
			r := h.gh.addRepo(owner, name)
			r.statuses = []string{ctxGoBuild}
			r.addRuleset(RulesetName, []*github.RuleStatusCheck{statusCheck(ctxGoBuild)}, appBypass(testAppID), adminBypass(), teamBypass(testTeamID))

			h.run(ModeRepair, false, StepProtection)
			main := h.repo().ruleset(RulesetName)
			require.Equal(t, []string{ctxGoBuild}, checkContexts(main))
			require.NotContains(t, actorKeys(main.BypassActors), actorKey(appBypass(nancyAppID)))
			review := h.repo().ruleset(ReviewRulesetName)
			if tc.wantBypass {
				require.NotNil(t, review)
				require.Contains(t, actorKeys(review.BypassActors), actorKey(appBypass(nancyAppID)))
				require.Nil(t, review.Rules.RequiredStatusChecks)
				require.Nil(t, review.Rules.Deletion)
				require.Nil(t, review.Rules.NonFastForward)
			} else if review != nil {
				require.NotContains(t, actorKeys(review.BypassActors), actorKey(appBypass(nancyAppID)))
			}
			again := h.run(ModeCheck, false, StepProtection)
			require.Empty(t, again.Step(StepProtection).Changes)
		})
	}
}

func TestRemovingNancyOptInRemovesOnlyItsReviewBypass(t *testing.T) {
	const nancyAppID int64 = 414149
	h := newHarness(t, entryYAML)
	h.runner.NancyAppID = nancyAppID
	h.runner.AlignFilesAppID = testAlignAppID
	r := h.gh.addRepo(owner, name)
	r.statuses = []string{ctxGoBuild}
	r.addRuleset(RulesetName, []*github.RuleStatusCheck{statusCheck(ctxGoBuild)}, appBypass(testAppID), adminBypass(), teamBypass(testTeamID)).Rules.PullRequest = nil
	review := r.addRuleset(ReviewRulesetName, nil, appBypass(testAppID), adminBypass(), teamBypass(testTeamID), appBypass(testAlignAppID), appBypass(renovateAppID), appBypass(nancyAppID))
	review.Rules.Deletion, review.Rules.NonFastForward = nil, nil
	h.run(ModeRepair, false, StepProtection)
	require.NotContains(t, actorKeys(h.repo().ruleset(ReviewRulesetName).BypassActors), actorKey(appBypass(nancyAppID)))
	require.Contains(t, actorKeys(h.repo().ruleset(ReviewRulesetName).BypassActors), actorKey(appBypass(testAlignAppID)))
	require.Equal(t, []string{ctxGoBuild}, checkContexts(h.repo().ruleset(RulesetName)))
}

func TestNancyReconciliationPreservesReviewRequirements(t *testing.T) {
	const nancyAppID int64 = 414149
	optedIn := strings.Replace(entryYAML, "language: go", "language: go\n    nancyRemediation: true", 1)
	for _, tc := range []struct {
		name       string
		entry      string
		alignAppID int64
		combined   bool
		wantSplit  bool
	}{
		{"case 0: enable review bypass", optedIn, testAlignAppID, false, true},
		{"case 1: remove review bypass", entryYAML, testAlignAppID, false, true},
		{"case 2: disable agent merges", optedIn + "  agentMerge: false\n", testAlignAppID, false, false},
		{"case 3: split the original review rule", optedIn, 0, true, true},
		{"case 4: recombine the review rule on rollback", entryYAML, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.entry)
			h.runner.NancyAppID = nancyAppID
			h.runner.AlignFilesAppID = tc.alignAppID
			r := h.gh.addRepo(owner, name)
			r.statuses = []string{ctxGoBuild}
			main := r.addRuleset(RulesetName, []*github.RuleStatusCheck{statusCheck(ctxGoBuild)}, appBypass(testAppID), adminBypass(), teamBypass(testTeamID))
			policy := &github.PullRequestRuleParameters{
				RequiredApprovingReviewCount:   1,
				RequireCodeOwnerReview:         true,
				RequireLastPushApproval:        true,
				RequiredReviewThreadResolution: true,
				AllowedMergeMethods:            []github.PullRequestMergeMethod{"squash"},
			}
			if tc.combined {
				main.Rules.PullRequest = policy
			} else {
				main.Rules.PullRequest = nil
				actors := []*github.BypassActor{appBypass(testAppID), adminBypass(), teamBypass(testTeamID)}
				if tc.alignAppID != 0 {
					actors = append(actors, appBypass(tc.alignAppID), appBypass(renovateAppID))
				}
				if tc.entry == entryYAML {
					actors = append(actors, appBypass(nancyAppID))
				}
				review := r.addRuleset(ReviewRulesetName, nil, actors...)
				review.Rules.Deletion, review.Rules.NonFastForward = nil, nil
				review.Rules.PullRequest = policy
			}

			h.run(ModeRepair, false, StepProtection)
			main = h.repo().ruleset(RulesetName)
			require.Equal(t, []string{ctxGoBuild}, checkContexts(main))
			require.NotContains(t, actorKeys(main.BypassActors), actorKey(appBypass(nancyAppID)))
			review := h.repo().ruleset(ReviewRulesetName)
			if tc.wantSplit {
				require.NotNil(t, review)
				require.Nil(t, main.Rules.PullRequest)
				require.Equal(t, policy, review.Rules.PullRequest)
			} else {
				require.Nil(t, review)
				require.Equal(t, policy, main.Rules.PullRequest)
			}
			require.Empty(t, h.run(ModeCheck, false, StepProtection).Step(StepProtection).Changes)
		})
	}
}
