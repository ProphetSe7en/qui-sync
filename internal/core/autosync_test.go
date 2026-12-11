package core

import (
	"strconv"
	"testing"
)

// Auto-sync ticks against a fake Qui. Each tick pulls the maintainer
// repo over file://, plans and applies, exactly as the background
// worker does.

func TestAutoSyncCreatesNewRulesDisabled(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})

	fx.autoSyncTick()

	id, rule := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	if rule == nil {
		t.Fatal("new rule not created")
	}
	if rule["enabled"] != false {
		t.Errorf("enabled = %v, want false", rule["enabled"])
	}
	e := fx.entry(rulePath)
	if e == nil || e.QuiRuleID != id || !e.AutoSync {
		t.Errorf("state = %+v, want linked with auto-sync on", e)
	}
}

func TestAutoSyncLeavesPrivateRuleWithSameName(t *testing.T) {
	fx := newSubFixture(t)
	id := fx.qui.addRule(fixtureInstance, liveRule("Delete noHL", 1))
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})

	fx.autoSyncTick()

	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("auto-sync wrote to Qui: %s", describeWrites(ws))
	}
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 1.0 {
		t.Error("the user's private rule changed")
	}
}

func TestAutoSyncAppliesUpstreamChange(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true, "trackerPattern": "real-tracker"})

	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()

	got := fx.qui.rule(fixtureInstance, id)
	if conditionRatio(got) != 3.0 {
		t.Errorf("ratio = %v, want the update", conditionRatio(got))
	}
	if got["enabled"] != true || got["trackerPattern"] != "real-tracker" {
		t.Errorf("user fields lost: enabled=%v trackerPattern=%v", got["enabled"], got["trackerPattern"])
	}
}

func TestAutoSyncRespectsOptOut(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	fx.applyPlan(fx.plan(), false)
	fx.qui.resetRequests()

	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()

	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("auto-sync wrote to an opted-out rule: %s", describeWrites(ws))
	}
}

// A tick with nothing new on either side writes nothing.
func TestAutoSyncLeavesUnchangedRulesAlone(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	fx.qui.resetRequests()

	fx.autoSyncTick()
	fx.autoSyncTick()

	if w := fx.qui.writes(); len(w) != 0 {
		t.Fatalf("unchanged ticks wrote to Qui: %s", describeWrites(w))
	}
	if st := mustFind(t, fx.plan(), rulePath).Status; st != RuleStatusUpToDate {
		t.Errorf("status = %q, want up_to_date", st)
	}
}

// An edit the user makes in Qui is reported,
// never overwritten, also when the repo later changes the same rule.
func TestAutoSyncLeavesEditMadeInQui(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 9.0}})
	fx.qui.resetRequests()

	fx.autoSyncTick()
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 9.0 {
		t.Fatal("auto-sync overwrote the user's edit")
	}
	if st := mustFind(t, fx.plan(), rulePath).Status; st != RuleStatusChangedInQui {
		t.Errorf("status = %q, want changed_in_qui", st)
	}

	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 9.0 {
		t.Fatal("a repo update overwrote the user's edit")
	}
	if st := mustFind(t, fx.plan(), rulePath).Status; st != RuleStatusUpdateAndChanged {
		t.Errorf("status = %q, want update_and_changed", st)
	}
	if w := fx.qui.writes(); len(w) != 0 {
		t.Errorf("auto-sync wrote to a rule changed in Qui: %s", describeWrites(w))
	}
}

func TestAutoSyncDeactivatesRemovedRuleOnce(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{
		"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2),
		"movies/Keep":        repoRuleFile("keep", "Keep", 1),
	})
	fx.autoSyncTick()
	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true})

	fx.publish(map[string]map[string]any{"movies/Delete noHL": nil})
	fx.autoSyncTick()

	got := fx.qui.rule(fixtureInstance, id)
	if got == nil || got["enabled"] != false {
		t.Fatalf("rule = %v, want kept and turned off", got)
	}
	if e := fx.entry(rulePath); e == nil || !e.DeactivatedBecauseRemoved {
		t.Errorf("state = %+v, want marked deactivated", e)
	}

	// The user turns it back on: later ticks leave it alone. "Keep"
	// changes in the repo, so this tick has something to apply and the
	// check below means something.
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true})
	fx.publish(map[string]map[string]any{"movies/Keep": repoRuleFile("keep", "Keep", 5)})
	fx.qui.resetRequests()
	fx.autoSyncTick()
	keepID, _ := fx.qui.ruleByName(fixtureInstance, "Keep")
	sawKeep := false
	for _, w := range fx.qui.writes() {
		if w.Path == "/api/instances/1/automations/"+strconv.Itoa(keepID) {
			sawKeep = true
		}
		if w.Path == "/api/instances/1/automations/"+strconv.Itoa(id) {
			t.Errorf("auto-sync touched the re-enabled rule: %s %s", w.Method, w.Path)
		}
	}
	if !sawKeep {
		t.Error("tick applied nothing, so the check above proves nothing")
	}
}

// A list call that fails during the deactivate step must not mark the
// rule as deactivated. That once happened: an empty live list made every
// removed rule look already gone from Qui.
func TestAutoSyncListFailureDuringDeactivateIsRetried(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true})
	fx.publish(map[string]map[string]any{"movies/Delete noHL": nil})

	// A tick lists three times: Plan, Apply, then the deactivate step.
	// Fail only from the third.
	fx.qui.failListAfter(3)
	fx.qui.resetRequests()
	before := fx.qui.listCount()
	fx.autoSyncTick()

	if n := fx.qui.listCount() - before; n != 3 {
		t.Fatalf("tick listed %d times, want 3: the test no longer reaches the deactivate step", n)
	}
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("writes while Qui's list failed: %s", describeWrites(ws))
	}
	if got := fx.qui.rule(fixtureInstance, id); got["enabled"] != true {
		t.Error("rule turned off although the list failed")
	}
	if e := fx.entry(rulePath); e == nil || e.DeactivatedBecauseRemoved {
		t.Errorf("state = %+v, want the deactivate left for a later tick", e)
	}
}
