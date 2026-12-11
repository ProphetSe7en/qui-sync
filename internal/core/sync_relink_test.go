package core

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// restoreRule deletes a Qui rule and creates it again with the same
// content under a new id, as a restore from backup does.
func restoreRule(t *testing.T, fx *subFixture, id int) int {
	t.Helper()
	r := fx.qui.rule(fixtureInstance, id)
	if r == nil {
		t.Fatalf("rule #%d not in Qui", id)
	}
	fx.qui.deleteRule(fixtureInstance, id)
	return fx.qui.addRule(fixtureInstance, r)
}

func TestPlan_RestoredRuleIsRelinked(t *testing.T) {
	fx, oldID := linkedFixture(t)
	before := *fx.entry(rulePath)
	newID := restoreRule(t, fx, oldID)

	pr := mustFind(t, fx.plan(), rulePath)
	if pr.QuiRuleID != newID || !pr.Relinked || pr.Status != RuleStatusUpToDate {
		t.Fatalf("plan rule = %+v, want relinked to #%d and up to date", pr, newID)
	}
	e := fx.entry(rulePath)
	if e.QuiRuleID != newID || e.QuiHash != before.QuiHash || e.AppliedInputHash != before.AppliedInputHash || !e.AutoSync {
		t.Fatalf("state = %+v, want new id with the old hashes and Auto kept", e)
	}

	// Auto-sync carries on with the new id: nothing to do now, and the
	// next repo change updates the restored rule.
	fx.qui.resetRequests()
	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("tick wrote: %s", describeWrites(w))
	}
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if got := conditionRatio(fx.qui.rule(fixtureInstance, newID)); got != 4.0 {
		t.Fatalf("restored rule ratio = %v, want 4", got)
	}
}

// A same-name rule that differs from what qui-sync last applied may be
// the user's own: offered, never linked or written on its own.
func TestPlan_DifferentSameNameRuleIsOnlySuggested(t *testing.T) {
	fx, oldID := linkedFixture(t)
	newID := restoreRule(t, fx, oldID)
	fx.qui.editRule(fixtureInstance, newID, map[string]any{"conditions": map[string]any{"ratio": 9.0}})

	pr := mustFind(t, fx.plan(), rulePath)
	if pr.Status != RuleStatusMissingInQui || pr.Relinked {
		t.Fatalf("plan rule = %+v, want missing_in_qui", pr)
	}
	if pr.LinkSuggestion.MatchType != "name" || pr.LinkSuggestion.QuiRuleID != newID {
		t.Fatalf("suggestion = %+v, want name match #%d", pr.LinkSuggestion, newID)
	}
	if e := fx.entry(rulePath); e.QuiRuleID != oldID {
		t.Fatalf("state relinked to #%d without asking", e.QuiRuleID)
	}
	fx.qui.resetRequests()
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("tick wrote: %s", describeWrites(w))
	}
}

// A Qui rule another repo rule links to is never taken over, even when
// it looks like the missing one.
func TestPlan_NoRelinkOntoAnotherLinkedRule(t *testing.T) {
	fx := newSubFixture(t)
	a := repoRuleFile("rule-a", "Rule A", 2)
	b := repoRuleFile("rule-b", "Rule B", 2)
	fx.publish(map[string]map[string]any{"movies/Rule A": a, "movies/Rule B": b})
	fx.autoSyncTick()
	idA, _ := fx.qui.ruleByName(fixtureInstance, "Rule A")
	idB, _ := fx.qui.ruleByName(fixtureInstance, "Rule B")
	fx.qui.deleteRule(fixtureInstance, idA)
	// B renamed in Qui to A's name: same content as A had.
	fx.qui.editRule(fixtureInstance, idB, map[string]any{"name": "Rule A"})

	p := fx.plan()
	if pr := mustFind(t, p, "movies/rule-a"); pr.Status != RuleStatusMissingInQui || pr.QuiRuleID == idB {
		t.Fatalf("rule A = %+v, must not take over #%d", pr, idB)
	}
	if pr := mustFind(t, p, "movies/rule-a"); pr.LinkSuggestion.QuiRuleID == idB {
		t.Fatalf("rule A suggested #%d, which rule B links to", idB)
	}
	if e := fx.entry("movies/rule-b"); e.QuiRuleID != idB {
		t.Fatalf("rule B link moved to #%d", e.QuiRuleID)
	}
}

// The same through a real restore from a qui-sync backup.
func TestPlan_RelinkAfterRestoreFromBackup(t *testing.T) {
	fx, oldID := linkedFixture(t)
	dir, _, err := CreateBackup(context.Background(), fx.cfg, fx.qui.client(), fixtureInstance)
	if err != nil {
		t.Fatal(err)
	}
	fx.qui.deleteRule(fixtureInstance, oldID)
	res, err := RestoreBackup(context.Background(), fx.cfg, fx.qui.client(), fixtureInstance, filepath.Base(dir), fixtureInstance)
	if err != nil || res.Created != 1 {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	newID, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	pr := mustFind(t, fx.plan(), rulePath)
	if pr.QuiRuleID != newID || !pr.Relinked || pr.Status != RuleStatusUpToDate {
		t.Fatalf("plan rule = %+v, want relinked to #%d and up to date", pr, newID)
	}
}

// Two repo rules with the same name in two categories, both restored:
// each follows its own rule, and neither is offered the other's.
func TestPlan_SameNameInTwoCategories(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{
		"movies/X": repoRuleFile("x", "X", 2),
		"series/X": repoRuleFile("x", "X", 7),
	})
	fx.autoSyncTick()
	ids := map[string]int{}
	for _, p := range []string{"movies/x", "series/x"} {
		ids[p] = fx.entry(p).QuiRuleID
	}
	newIDs := map[string]int{}
	for p, id := range ids {
		newIDs[p] = restoreRule(t, fx, id)
	}
	plan := fx.plan()
	for p, want := range newIDs {
		pr := mustFind(t, plan, p)
		if pr.QuiRuleID != want || !pr.Relinked {
			t.Errorf("%s = %+v, want relinked to its own rule #%d", p, pr, want)
		}
	}
}

// The backup's sortOrder is not a reorder the user made in Qui.
func TestPlan_RelinkDoesNotAdoptRestoredSortOrder(t *testing.T) {
	fx, oldID := linkedFixture(t)
	fx.qui.editRule(fixtureInstance, oldID, map[string]any{"sortOrder": 42})
	newID := restoreRule(t, fx, oldID)
	pr := mustFind(t, fx.plan(), rulePath)
	if pr.QuiRuleID != newID || pr.SortOrderFrom != "repo" {
		t.Fatalf("plan rule = %+v, want relinked with the repo's order", pr)
	}
	// The next plan reads the relinked entry back from state.
	if pr := mustFind(t, fx.plan(), rulePath); pr.SortOrderFrom != "repo" {
		t.Fatalf("second plan = %+v, want the repo's order", pr)
	}
	if e := fx.entry(rulePath); e.SortOrderOverride != nil {
		t.Fatalf("override %d stored from the restored rule", *e.SortOrderOverride)
	}
}

// Without a stored baseline nothing proves it is the same rule.
func TestPlan_NoBaselineIsOnlySuggested(t *testing.T) {
	fx, oldID := linkedFixture(t)
	fx.state.SetRuleQuiHash(fx.slug, rulePath, "", nil)
	newID := restoreRule(t, fx, oldID)
	pr := mustFind(t, fx.plan(), rulePath)
	if pr.Status != RuleStatusMissingInQui || pr.LinkSuggestion.QuiRuleID != newID || pr.LinkSuggestion.Name != "Delete noHL" {
		t.Fatalf("plan rule = %+v, want missing with a suggestion of #%d", pr, newID)
	}
}

// A rule that stays missing fails cleanly if it is applied anyway.
func TestApply_MissingRuleFailsCleanly(t *testing.T) {
	fx, oldID := linkedFixture(t)
	fx.qui.deleteRule(fixtureInstance, oldID)
	fx.qui.resetRequests()
	res := fx.applyPlan(fx.plan(), false)
	if len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Error, "no longer exists") {
		t.Fatalf("result = %+v, want one failure naming the missing rule", res)
	}
	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("wrote: %s", describeWrites(w))
	}
}
