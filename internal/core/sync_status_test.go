package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/prophetse7en/qui-sync/internal/core/customize"
)

// Tests for the per-rule status PlanSync works out, and for the
// auto-sync behaviour that follows from it.

func statusOf(t *testing.T, fx *subFixture) string {
	t.Helper()
	return mustFind(t, fx.plan(), rulePath).Status
}

// linkedFixture publishes one rule and lets auto-sync create it, so
// the rule is linked with Auto on and has both hashes stored.
func linkedFixture(t *testing.T) (*subFixture, int) {
	t.Helper()
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id, rule := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	if rule == nil {
		t.Fatal("rule not created")
	}
	e := fx.entry(rulePath)
	if e == nil || e.QuiHash == "" || e.AppliedInputHash == "" {
		t.Fatalf("state after create = %+v, want both hashes", e)
	}
	return fx, id
}

func TestStatusFollowsRepoAndManualApply(t *testing.T) {
	fx, id := linkedFixture(t)
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Fatalf("after create: %q", st)
	}
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	if st := statusOf(t, fx); st != RuleStatusUpdateAvailable {
		t.Fatalf("after a repo change: %q", st)
	}
	fx.autoSyncTick()
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 3.0 {
		t.Fatal("auto-sync did not apply an update to an untouched rule")
	}
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Errorf("after auto-sync applied it: %q", st)
	}

	// "Use the repo's version" on a rule changed in Qui is a manual
	// apply of that one rule; afterwards the rule is up to date.
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})
	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Fatalf("after an edit in Qui: %q", st)
	}
	fx.apply([]SyncApplyDecision{{RepoPath: rulePath, Action: "update_existing", QuiRuleID: id, AutoSync: true}})
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 3.0 {
		t.Fatal("manual apply did not put the repo's version back")
	}
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Errorf("after using the repo's version: %q", st)
	}
}

// Changing a preserved field in Qui (trackers, enabled ...) is normal
// use, not a change to report.
func TestStatusIgnoresPreservedFields(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.editRule(fixtureInstance, id, map[string]any{
		"enabled": true, "trackerPattern": "real", "trackerDomains": []any{"real.example"}, "intervalSeconds": 60,
	})
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Errorf("status = %q, want up_to_date", st)
	}
}

// Qui may store a rule in a slightly different form than it was sent.
// The baseline is read back from Qui after the write, so that alone is
// not a change, and auto-sync does not write again and again.
func TestStatusToleratesQuiNormalising(t *testing.T) {
	fx := newSubFixture(t)
	fx.qui.normalize = func(rule map[string]any) {
		if c, ok := rule["conditions"].(map[string]any); ok {
			c["addedByQui"] = false
		}
	}
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	fx.qui.resetRequests()

	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Fatalf("status = %q, want up_to_date", st)
	}
	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Errorf("auto-sync rewrote a rule Qui had normalised: %s", describeWrites(w))
	}
}

// A changed sort-order override is something new to apply.
func TestStatusSeesNewSortOverride(t *testing.T) {
	fx, id := linkedFixture(t)
	n := 42
	fx.state.SetRuleDecision(fx.slug, rulePath, fixtureInstance, id, "update_existing", &n)
	if st := statusOf(t, fx); st != RuleStatusUpdateAvailable {
		t.Errorf("status = %q, want update_available", st)
	}
}

// Keep my version, then drop it again. Capturing makes the user's edit
// a customization and its live rule the new baseline; dropping the
// customization brings the repo's version back on the next tick.
func TestStatusKeepThenDropCustomization(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 9.0}})
	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Fatalf("after the edit: %q", st)
	}

	// What the capture handler does: store the diff, take the live
	// rule as the baseline.
	upstream := LoadRepoRuleForTest(t, fx, rulePath)
	liveRaw, _ := json.Marshal(fx.qui.rule(fixtureInstance, id))
	ops, err := customize.DiffBridge(upstream, liveRaw)
	if err != nil || len(ops) == 0 {
		t.Fatalf("diff: %v, %d ops", err, len(ops))
	}
	if err := customize.SaveV2(fx.cfg.Paths().State, fx.slug, "delete-nohl", &customize.CustomizationV2{Ops: ops}); err != nil {
		t.Fatal(err)
	}
	fx.state.SetRuleQuiHash(fx.slug, rulePath, ManagedRuleHash(liveRaw, DefaultPreservedFields()), RuleSortOrder(liveRaw))

	if st := statusOf(t, fx); st != RuleStatusUpdateAvailable {
		t.Fatalf("after keeping the edit: %q, want update_available (repo plus customization)", st)
	}
	fx.autoSyncTick()
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 9.0 {
		t.Fatal("applying repo plus customization lost the user's edit")
	}
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Fatalf("after the apply: %q", st)
	}

	if err := customize.DeleteV2(fx.cfg.Paths().State, fx.slug, "delete-nohl"); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, fx); st != RuleStatusUpdateAvailable {
		t.Fatalf("after dropping the customization: %q", st)
	}
	fx.autoSyncTick()
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 2.0 {
		t.Error("dropping the customization did not bring the repo's version back")
	}
}

// State written before v0.7.0 has no hashes. The rule counts as up to
// date while the repo file is unchanged, and the first plan takes the
// live rule as the baseline without writing anything.
func TestStatusForStateFromBeforeHashes(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.state.RecordApplyInput(fx.slug, rulePath, "")
	fx.state.SetRuleQuiHash(fx.slug, rulePath, "", nil)
	fx.qui.resetRequests()

	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Fatalf("status = %q, want up_to_date", st)
	}
	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("tick wrote: %s", describeWrites(w))
	}
	if e := fx.entry(rulePath); e == nil || e.QuiHash == "" {
		t.Fatal("no baseline stored")
	}
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})
	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Errorf("edit after the baseline: %q, want changed_in_qui", st)
	}
}

func TestStatusMissingInQuiIsLeftAlone(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.deleteRule(fixtureInstance, id)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.qui.resetRequests()

	fx.autoSyncTick()
	if st := statusOf(t, fx); st != RuleStatusMissingInQui {
		t.Errorf("status = %q, want missing_in_qui", st)
	}
	if w := fx.qui.writes(); len(w) != 0 {
		t.Errorf("auto-sync wrote for a rule missing in Qui: %s", describeWrites(w))
	}
}

// When reading the rule back after a write fails, the baseline is
// cleared rather than left pointing at the old rule, and the next
// tick sets it again without writing.
func TestBaselineClearedWhenReadBackFails(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.failListAfter(2) // the apply's first list works, the read-back fails
	fx.apply([]SyncApplyDecision{{RepoPath: rulePath, Action: "update_existing", QuiRuleID: id, AutoSync: true}})
	if e := fx.entry(rulePath); e == nil || e.QuiHash != "" {
		t.Fatalf("QuiHash = %q, want cleared", e.QuiHash)
	}
	fx.qui.mu.Lock()
	fx.qui.failListFrom = 0
	fx.qui.mu.Unlock()
	fx.qui.resetRequests()

	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Errorf("tick wrote: %s", describeWrites(w))
	}
	if e := fx.entry(rulePath); e == nil || e.QuiHash == "" {
		t.Error("baseline not set again")
	}
}

// LoadRepoRuleForTest reads a rule file from the subscription clone.
func LoadRepoRuleForTest(t *testing.T, fx *subFixture, repoPath string) []byte {
	t.Helper()
	raw, _, notFound, err := LoadRepoRuleByPath(fx.cfg, fx.slug, repoPath)
	if err != nil || notFound {
		t.Fatalf("load %s: notFound=%v err=%v", repoPath, notFound, err)
	}
	return raw
}

// Linking the repo rule to another Qui rule clears the old hashes: the
// rule is an update for its new target, not "changed in Qui".
func TestStatusAfterRelink(t *testing.T) {
	fx, _ := linkedFixture(t)
	other := fx.qui.addRule(fixtureInstance, liveRule("Other", 5))
	if err := fx.state.SetRuleDecision(fx.slug, rulePath, fixtureInstance, other, "update_existing", nil); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, fx); st != RuleStatusUpdateAvailable {
		t.Errorf("status = %q, want update_available", st)
	}
}

// Same for a rule with Auto off, which auto-sync never looks at: the
// plan sets the baseline, so a later edit in Qui is reported and Apply
// leaves it out.
func TestStatusBaselineForAutoOffRule(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.state.SetRuleAutoSync(fx.slug, rulePath, false)
	fx.state.RecordApplyInput(fx.slug, rulePath, "")
	fx.state.SetRuleQuiHash(fx.slug, rulePath, "", nil)

	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Fatalf("status = %q, want up_to_date", st)
	}
	if e := fx.entry(rulePath); e == nil || e.QuiHash == "" {
		t.Fatal("plan did not store a baseline")
	}
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})
	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Errorf("status = %q, want changed_in_qui", st)
	}
}

// With Auto off and no baseline, a rule that does not match what an
// apply would write is reported as changed, not taken as the baseline.
func TestStatusNoBaselineAutoOffEditedBefore(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.state.SetRuleAutoSync(fx.slug, rulePath, false)
	fx.state.RecordApplyInput(fx.slug, rulePath, "")
	fx.state.SetRuleQuiHash(fx.slug, rulePath, "", nil)
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})

	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Errorf("status = %q, want changed_in_qui", st)
	}
	if e := fx.entry(rulePath); e == nil || e.QuiHash != "" {
		t.Error("an edited rule was taken as the baseline")
	}
}

// Reordering rules in Qui renumbers sortOrder. That is kept as the
// rule's sort override, not reported as a change, and a later repo
// update keeps the order.
func TestReorderInQuiIsKept(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.editRule(fixtureInstance, id, map[string]any{"sortOrder": 17})
	fx.qui.resetRequests()

	p := fx.plan()
	pr := mustFind(t, p, rulePath)
	if pr.Status != RuleStatusUpToDate || pr.SortOrder != 17 || pr.SortOrderFrom != "override" {
		t.Fatalf("plan rule = %+v, want up_to_date with override 17", pr)
	}
	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("tick wrote after a reorder: %s", describeWrites(w))
	}

	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()
	got := fx.qui.rule(fixtureInstance, id)
	if conditionRatio(got) != 3.0 {
		t.Fatal("repo update not applied")
	}
	if got["sortOrder"] != 17.0 {
		t.Errorf("sortOrder = %v after the update, want the user's 17", got["sortOrder"])
	}
}

// A rule updated in the same run as a failed deactivate still gets
// its new baseline, so it does not look changed in Qui afterwards.
func TestBaselineKeptWhenDeactivateListFails(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{
		"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2),
		"movies/Gone":        repoRuleFile("gone", "Gone", 1),
	})
	fx.autoSyncTick()

	fx.publish(map[string]map[string]any{
		"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3),
		"movies/Gone":        nil,
	})
	fx.pull()
	// Lists in this tick: plan (1), apply (2), the deactivate step (3)
	// fails, the read-back (4) works.
	fx.qui.failListCall(3)
	before := fx.qui.listCount()
	w := NewAutoSyncWorker(
		func() *Config { return fx.cfg },
		func() *ConsumerState { return fx.state },
		func() (*QuiClient, error) { return fx.qui.client(), nil },
	)
	w.runOnce(contextBackground())
	if n := fx.qui.listCount() - before; n != 4 {
		t.Fatalf("tick made %d list calls, want 4: the test no longer hits the failing deactivate", n)
	}
	if e := fx.entry("movies/gone"); e == nil || e.DeactivatedBecauseRemoved {
		t.Fatal("the deactivate step did not fail as set up")
	}

	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 3.0 {
		t.Fatal("update not applied")
	}
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Errorf("status = %q after a failed deactivate, want up_to_date", st)
	}
}

// Auto-sync re-checks each rule right before writing: an edit made in
// Qui after the plan is left alone.
func TestAutoSyncRechecksBeforeWriting(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	p := fx.plan()
	if st := mustFind(t, p, rulePath).Status; st != RuleStatusUpdateAvailable {
		t.Fatalf("status = %q", st)
	}
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})

	res, err := ApplySync(contextBackground(), fx.cfg, fx.qui.client(), fx.state, fx.slug, SyncApplyRequest{
		QuiInstanceID:        fixtureInstance,
		Decisions:            []SyncApplyDecision{{RepoPath: rulePath, Action: "update_existing", QuiRuleID: id, AutoSync: true}},
		OnlyIfUnchangedInQui: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.LeftAlone) != 1 || len(res.Updated) != 0 {
		t.Fatalf("result = %+v, want the rule left alone", res)
	}
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 9.0 {
		t.Error("the edit made after the plan was overwritten")
	}
}

func contextBackground() context.Context { return context.Background() }
