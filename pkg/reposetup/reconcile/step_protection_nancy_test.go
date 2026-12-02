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
