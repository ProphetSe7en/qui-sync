package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for Plan and Apply against a fake Qui.

const rulePath = "movies/delete-nohl"

func TestApplyCreatesNewRuleDisabled(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()

	p := fx.plan()
	pr := mustFind(t, p, rulePath)
	if pr.Action != "create_new" {
		t.Fatalf("action = %q, want create_new", pr.Action)
	}
	res := fx.applyPlan(p, false)
	if len(res.Created) != 1 || len(res.Failed) != 0 {
		t.Fatalf("result = %+v", res)
	}

	id, rule := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	if rule == nil {
		t.Fatal("rule not created in Qui")
	}
	if rule["enabled"] != false {
		t.Errorf("enabled = %v, want false: new rules start off", rule["enabled"])
	}
	for _, k := range []string{"_slug", "_description"} {
		if _, ok := rule[k]; ok {
			t.Errorf("qui-sync field %s reached Qui", k)
		}
	}
	// The repo's placeholder trackers are sent as they are, so the new
	// rule matches no real tracker until the user sets its trackers.
	if rule["trackerPattern"] != "tracker_1" {
		t.Errorf("trackerPattern = %v, want the repo placeholder", rule["trackerPattern"])
	}

	e := fx.entry(rulePath)
	if e == nil || e.QuiRuleID != id || e.LinkedAction != "update_existing" || e.AppliedSHA == "" {
		t.Errorf("state entry = %+v, want linked to %d with an applied SHA", e, id)
	}
	if e != nil && e.AutoSync {
		t.Error("AutoSync stored as true, the decision said false")
	}
}

func liveRule(name string, ratio float64) map[string]any {
	return map[string]any{
		"name":            name,
		"trackerPattern":  "real-tracker",
		"trackerDomains":  []any{"real-tracker.example"},
		"intervalSeconds": 600,
		"freeSpaceSource": "qbittorrent",
		"enabled":         true,
		"dryRun":          false,
		"notify":          true,
		"sortOrder":       5,
		"conditions": map[string]any{
			"schemaVersion": "1",
			"delete":        map[string]any{"enabled": true, "mode": "delete"},
			"ratio":         ratio,
		},
	}
}

func TestApplyUpdateKeepsUserFields(t *testing.T) {
	fx := newSubFixture(t)
	id := fx.qui.addRule(fixtureInstance, liveRule("Delete noHL", 1))
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()

	p := fx.plan()
	pr := mustFind(t, p, rulePath)
	if pr.Action != "update_existing" || pr.QuiRuleID != id || pr.LinkSuggestion.MatchType != "name" {
		t.Fatalf("plan rule = %+v, want a name match to %d", pr, id)
	}
	res := fx.applyPlan(p, false)
	if len(res.Updated) != 1 {
		t.Fatalf("result = %+v", res)
	}

	got := fx.qui.rule(fixtureInstance, id)
	if conditionRatio(got) != 2.0 {
		t.Errorf("ratio = %v, want the repo's 2", conditionRatio(got))
	}
	want := map[string]any{
		"trackerPattern":  "real-tracker",
		"intervalSeconds": 600.0,
		"freeSpaceSource": "qbittorrent",
		"enabled":         true,
		"dryRun":          false,
		"notify":          true,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want the user's %v", k, got[k], v)
		}
	}
	if d, _ := got["trackerDomains"].([]any); len(d) != 1 || d[0] != "real-tracker.example" {
		t.Errorf("trackerDomains = %v, want the user's", got["trackerDomains"])
	}
	if _, ok := got["_slug"]; ok {
		t.Error("_slug reached Qui")
	}
}

// A field the user's Qui has and the repo file lacks (a newer Qui,
// say) survives an update, while the repo's own fields still win.
func TestApplyUpdateKeepsFieldTheRepoLacks(t *testing.T) {
	fx := newSubFixture(t)
	live := liveRule("Delete noHL", 1)
	live["fieldFromNewerQui"] = "kept"
	// A field today's Qui has and the export does not write.
	live["sortingConfig"] = map[string]any{"mode": "custom"}
	id := fx.qui.addRule(fixtureInstance, live)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()

	res := fx.applyPlan(fx.plan(), false)
	got := fx.qui.rule(fixtureInstance, id)
	if len(res.Updated) != 1 || got == nil {
		t.Fatalf("update did not happen: result=%+v rule=%v", res, got)
	}
	if got["fieldFromNewerQui"] != "kept" {
		t.Errorf("fieldFromNewerQui = %v, want it kept from live", got["fieldFromNewerQui"])
	}
	if sc, _ := got["sortingConfig"].(map[string]any); sc == nil || sc["mode"] != "custom" {
		t.Errorf("sortingConfig = %v, want it kept from live", got["sortingConfig"])
	}
	if conditionRatio(got) != 2.0 {
		t.Errorf("ratio = %v, want the repo's 2", conditionRatio(got))
	}
	if got["trackerPattern"] != "real-tracker" {
		t.Errorf("trackerPattern = %v, want the user's", got["trackerPattern"])
	}
	for _, k := range []string{"_slug", "_description"} {
		if _, ok := got[k]; ok {
			t.Errorf("qui-sync field %s reached Qui", k)
		}
	}
}

func TestApplyPartialFailure(t *testing.T) {
	fx := newSubFixture(t)
	okID := fx.qui.addRule(fixtureInstance, liveRule("Rule A", 1))
	badID := fx.qui.addRule(fixtureInstance, liveRule("Rule B", 1))
	fx.publish(map[string]map[string]any{
		"movies/Rule A": repoRuleFile("rule-a", "Rule A", 1),
		"movies/Rule B": repoRuleFile("rule-b", "Rule B", 1),
	})
	fx.pull()
	fx.applyPlan(fx.plan(), false)
	eb := fx.entry("movies/rule-b")
	if eb == nil || eb.QuiRuleID != badID {
		t.Fatalf("rule B not linked after the first apply: %+v", eb)
	}
	shaBefore := eb.AppliedSHA

	fx.publish(map[string]map[string]any{
		"movies/Rule A": repoRuleFile("rule-a", "Rule A", 3),
		"movies/Rule B": repoRuleFile("rule-b", "Rule B", 3),
	})
	fx.pull()
	fx.qui.setFailPUT(badID)
	res := fx.applyPlan(fx.plan(), false)

	if len(res.Updated) != 1 || res.Updated[0].QuiRuleID != okID {
		t.Errorf("updated = %+v, want only rule A", res.Updated)
	}
	if len(res.Failed) != 1 || res.Failed[0].QuiRuleID != badID || !strings.Contains(res.Failed[0].Error, "500") {
		t.Errorf("failed = %+v, want rule B with the HTTP error", res.Failed)
	}
	if conditionRatio(fx.qui.rule(fixtureInstance, okID)) != 3.0 {
		t.Error("rule A not updated")
	}
	if conditionRatio(fx.qui.rule(fixtureInstance, badID)) != 1.0 {
		t.Error("rule B changed although its PUT failed")
	}
	if got := fx.entry("movies/rule-b").AppliedSHA; got != shaBefore {
		t.Error("rule B's applied SHA moved although its PUT failed")
	}
}

func TestApplyUnreadableCustomizationLeavesRuleAlone(t *testing.T) {
	fx := newSubFixture(t)
	id := fx.qui.addRule(fixtureInstance, liveRule("Delete noHL", 1))
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	fx.applyPlan(fx.plan(), false)

	// A customization from a format this build can't read.
	custDir := filepath.Join(fx.cfg.Paths().State, "customizations", fx.slug)
	if err := os.MkdirAll(custDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(custDir, "delete-nohl.json"), []byte(`{"schemaVersion":"9","ops":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 7.0}})
	fx.qui.resetRequests()

	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.pull()
	res := fx.applyPlan(fx.plan(), false)

	if len(res.NeedsReview) != 1 || res.NeedsReview[0].Conflict == nil || res.NeedsReview[0].Conflict.Kind != "version_unsupported" {
		t.Fatalf("result = %+v, want the rule held for review", res)
	}
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("writes to Qui: %s", describeWrites(ws))
	}
	if conditionRatio(fx.qui.rule(fixtureInstance, id)) != 7.0 {
		t.Error("the user's rule was changed")
	}
}

func TestApplyDeactivatesRemovedRule(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	fx.applyPlan(fx.plan(), true)
	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true})

	fx.publish(map[string]map[string]any{"movies/Delete noHL": nil})
	fx.pull()
	p := fx.plan()
	if len(p.Removed) != 1 || p.Removed[0].QuiRuleID != id || !p.Removed[0].CurrentlyEnabled {
		t.Fatalf("removed = %+v", p.Removed)
	}
	res := fx.apply(nil, rulePath)
	if len(res.Deactivated) != 1 {
		t.Fatalf("result = %+v", res)
	}
	got := fx.qui.rule(fixtureInstance, id)
	if got == nil || got["enabled"] != false {
		t.Fatalf("rule = %v, want kept and turned off", got)
	}
	if conditionRatio(got) != 2.0 {
		t.Error("deactivate changed more than enabled")
	}
}

func TestPlanLeavesPrivateRulesAsOrphans(t *testing.T) {
	fx := newSubFixture(t)
	private := fx.qui.addRule(fixtureInstance, liveRule("My own rule", 1))
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()

	p := fx.plan()
	if len(p.Orphans) != 1 || p.Orphans[0].QuiRuleID != private {
		t.Errorf("orphans = %+v, want the private rule", p.Orphans)
	}
	fx.applyPlan(p, true)
	if conditionRatio(fx.qui.rule(fixtureInstance, private)) != 1.0 {
		t.Error("private rule changed")
	}
}
