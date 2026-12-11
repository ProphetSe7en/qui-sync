package core

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Skipping a rule and including it again keeps the "changed in Qui"
// protection: the edit made in Qui is not overwritten.
func TestSkipThenIncludeKeepsQuiEdit(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 9.0}})
	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Fatalf("before skip: %q", st)
	}
	if err := fx.state.SetRuleDecision(fx.slug, rulePath, fixtureInstance, 0, "skip", nil); err != nil {
		t.Fatal(err)
	}
	if pr := mustFind(t, fx.plan(), rulePath); pr.Action != "skip" || pr.QuiRuleID != id {
		t.Fatalf("skipped row = %+v, want skip still pointing at #%d", pr, id)
	}
	if err := fx.state.SetRuleDecision(fx.slug, rulePath, fixtureInstance, id, "update_existing", nil); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, fx); st != RuleStatusChangedInQui {
		t.Fatalf("after skip and include: %q, want changed_in_qui", st)
	}
	fx.qui.resetRequests()
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("auto-sync overwrote the Qui edit: %s", describeWrites(w))
	}
}

// Auto turned off between auto-sync's plan and its apply: no write, and
// Auto stays off.
func TestAutoSyncHonoursAutoOffDuringRun(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.pull()
	p := fx.plan()
	pr := mustFind(t, p, rulePath)
	if pr.Status != RuleStatusUpdateAvailable {
		t.Fatalf("status %q", pr.Status)
	}
	fx.state.SetRuleAutoSync(fx.slug, rulePath, false) // the user, mid-run
	fx.qui.resetRequests()
	_, err := ApplySync(context.Background(), fx.cfg, fx.qui.client(), fx.state, fx.slug, SyncApplyRequest{
		QuiInstanceID:        fixtureInstance,
		Decisions:            []SyncApplyDecision{{RepoPath: rulePath, Action: "update_existing", QuiRuleID: id, AutoSync: true}},
		OnlyIfUnchangedInQui: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range fx.qui.writes() {
		if w.Method == "PUT" {
			t.Fatalf("auto-sync wrote after Auto was turned off: %s", describeWrites(fx.qui.writes()))
		}
	}
	if fx.entry(rulePath).AutoSync {
		t.Fatal("Auto turned back on")
	}
}

// qui-sync stops after its PUT and before saving state: the next plan
// sees Qui already holds the update and calls it up to date.
func TestStopAfterUpdateIsNotChangedInQui(t *testing.T) {
	fx, id := linkedFixture(t)
	before := *fx.entry(rulePath)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 4.0 {
		t.Fatal("update not written")
	}
	// Put back the state from before the apply, as a stop before the
	// final save would leave it.
	e := fx.state.Subscription(fx.slug).Rules[rulePath]
	e.AppliedSHA, e.AppliedInputHash, e.QuiHash, e.QuiSortOrder = before.AppliedSHA, before.AppliedInputHash, before.QuiHash, before.QuiSortOrder
	if st := statusOf(t, fx); st != RuleStatusUpToDate {
		t.Fatalf("status = %q, want up_to_date", st)
	}
}

// An Apply from a plan opened before auto-sync created the rule does
// not create it a second time.
func TestStaleCreateDoesNotDuplicate(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	stale := fx.plan()
	fx.autoSyncTick()
	res := fx.applyPlan(stale, false)
	if len(res.Created) != 0 || len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Error, "already created") {
		t.Fatalf("result = %+v, want the stale create refused", res)
	}
	n := 0
	for _, r := range fx.qui.allRules(fixtureInstance) {
		if r["name"] == "Delete noHL" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d copies of the rule in Qui", n)
	}
}

// Two rules with the same name: a restore puts each back in its own
// rule, and recreates the one that was deleted.
func TestRestoreSameNameRules(t *testing.T) {
	cfg := newBackupTestCfg(t)
	fq := newFakeQui(t)
	a := fq.addRule(1, liveRule("X", 1))
	b := fq.addRule(1, liveRule("X", 2))
	dir, _, err := CreateBackup(context.Background(), cfg, fq.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	fq.editRule(1, b, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 99.0}})
	fq.deleteRule(1, a)

	res, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, filepath.Base(dir), 1)
	if err != nil || res.Updated != 1 || res.Created != 1 || res.Failed != 0 {
		t.Fatalf("restore = %+v, %v; want 1 updated (B) and 1 created (A)", res, err)
	}
	if got := conditionRatio(fq.rule(1, b)); got == 99.0 {
		t.Fatal("rule B not restored")
	}
}

// A rule removed by the maintainer, after the subscriber restored it
// under a new id, is still found and switched off.
func TestRemovedRuleRestoredUnderNewIDIsDeactivated(t *testing.T) {
	fx, oldID := linkedFixture(t)
	// The user switched the rule on (auto-sync creates it switched off).
	fx.qui.editRule(fixtureInstance, oldID, map[string]any{"enabled": true})
	newID := restoreRule(t, fx, oldID)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": nil})
	fx.autoSyncTick()
	if r := fx.qui.rule(fixtureInstance, newID); r == nil || r["enabled"] != false {
		t.Fatalf("restored rule = %v, want switched off", r)
	}
}

// Into another instance, a name shared by two rules is not guessed: the
// rules are reported, and the existing rule there is left alone.
func TestRestoreSameNameIntoOtherInstanceIsNotGuessed(t *testing.T) {
	cfg := newBackupTestCfg(t)
	fq := newFakeQui(t)
	fq.mu.Lock()
	fq.instances[2] = "other"
	fq.rules[2] = map[int]map[string]any{}
	fq.mu.Unlock()
	fq.addRule(1, liveRule("X", 1))
	fq.addRule(1, liveRule("X", 2))
	fq.addRule(1, liveRule("Y", 3))
	dir, _, err := CreateBackup(context.Background(), cfg, fq.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	other := fq.addRule(2, liveRule("X", 7))
	fq.addRule(2, liveRule("Y", 8))

	res, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, filepath.Base(dir), 2)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || res.Failed != 2 || res.Created != 0 {
		t.Fatalf("restore = %+v, want Y updated and both X reported", res)
	}
	if got := conditionRatio(fq.rule(2, other)); got != 7.0 {
		t.Fatalf("existing X overwritten: ratio %v", got)
	}
}

// After the subscription's target instance changes, auto-sync still
// creates the rules in the new instance.
func TestAutoSyncCreatesInNewTargetInstance(t *testing.T) {
	fx, _ := linkedFixture(t)
	fx.qui.mu.Lock()
	fx.qui.instances[2] = "other"
	fx.qui.rules[2] = map[int]map[string]any{}
	fx.qui.mu.Unlock()
	fx.state.SetTargetInstanceID(fx.slug, 2)
	w := NewAutoSyncWorker(func() *Config { return fx.cfg }, func() *ConsumerState { return fx.state },
		func() (*QuiClient, error) { return fx.qui.client(), nil })
	w.runOnce(context.Background())
	if n := len(fx.qui.allRules(2)); n != 1 {
		t.Fatalf("instance 2 has %d rules, want auto-sync to create 1", n)
	}
}

// A saved "Create new" on a linked rule is honoured by Apply.
func TestSavedCreateNewOnLinkedRuleCreates(t *testing.T) {
	fx, _ := linkedFixture(t)
	if err := fx.state.SetRuleDecision(fx.slug, rulePath, fixtureInstance, 0, "create_new", nil); err != nil {
		t.Fatal(err)
	}
	res := fx.apply([]SyncApplyDecision{{RepoPath: rulePath, Action: "create_new"}})
	if len(res.Created) != 1 {
		t.Fatalf("result = %+v, want explicit create_new to create", res)
	}
}

// A restore into a rebuilt Qui that gave a backed-up id to another
// rule leaves that rule alone.
func TestRestoreIgnoresReusedID(t *testing.T) {
	cfg := newBackupTestCfg(t)
	fq := newFakeQui(t)
	a := fq.addRule(1, liveRule("A", 1))
	dir, _, err := CreateBackup(context.Background(), cfg, fq.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	// Qui reinstalled: instance 1 again, ids start over.
	fq.deleteRule(1, a)
	fq.mu.Lock()
	fq.nextID = a - 1
	fq.mu.Unlock()
	b := fq.addRule(1, liveRule("B-mine", 7))
	if b != a {
		t.Fatal("setup")
	}
	if _, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, filepath.Base(dir), 1); err != nil {
		t.Fatal(err)
	}
	if _, r := fq.ruleByName(1, "B-mine"); r == nil {
		t.Fatalf("user's rule B was overwritten by A via id match; rules=%v", fq.allRules(1))
	}
}

// A pending priority change is not called up to date just because the
// other fields already match.
func TestPendingSortOrderIsNotUpToDate(t *testing.T) {
	fx, id := linkedFixture(t)
	fx.qui.editRule(fixtureInstance, id, map[string]any{"extraField": "user"})
	r := repoRuleFile("delete-nohl", "Delete noHL", 2)
	r["sortOrder"] = 9
	fx.publish(map[string]map[string]any{"movies/Delete noHL": r})
	fx.pull()
	st := statusOf(t, fx)
	got := fx.qui.rule(fixtureInstance, id)["sortOrder"]
	t.Logf("status=%q live sortOrder=%v", st, got)
	if st == RuleStatusUpToDate {
		t.Fatalf("up_to_date while Qui sortOrder=%v and repo says 9", got)
	}
}
