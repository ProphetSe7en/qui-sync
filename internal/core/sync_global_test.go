package core

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	globalPath = "global/delete-nohl"
	globalFile = "global/Delete noHL"
	moviesFile = "movies/Delete noHL"
)

// markGlobal puts the marker in the maintainer's Global folder, the way
// Publish does.
func (fx *subFixture) markGlobal() {
	fx.t.Helper()
	dir := filepath.Join(fx.remote, GlobalCategory)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, GlobalMarkerFile), []byte(globalMarkerText), 0o644); err != nil {
		fx.t.Fatal(err)
	}
}

// newGlobalFixture is a subscriber with Global rules and a maintainer who
// shares some.
func newGlobalFixture(t *testing.T) *subFixture {
	fx := newSubFixture(t)
	fx.qui.withGlobal()
	fx.markGlobal()
	return fx
}

// linkedOnInstance gives the fixture a rule from movies/ that the user
// has in use: created, turned on and with real trackers, with Auto on.
func (fx *subFixture) linkedOnInstance() int {
	fx.t.Helper()
	fx.publish(map[string]map[string]any{moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id, rule := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	if rule == nil {
		fx.t.Fatal("rule not created")
	}
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true, "trackerPattern": "real-tracker"})
	return id
}

func (fx *subFixture) decide(pr SyncPlanRule, action string) *SyncApplyResult {
	fx.t.Helper()
	return fx.apply([]SyncApplyDecision{{RepoPath: pr.RepoPath, Action: action, MovedFrom: pr.MovedFrom, AutoSync: pr.AutoSync}})
}

func TestGlobalRuleGoesToGlobal(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{
		globalFile:         repoRuleFile("delete-nohl", "Delete noHL", 2),
		"movies/Tag tier1": repoRuleFile("tag-tier1", "Tag tier1", 1),
	})
	fx.autoSyncTick()

	globals := fx.qui.globalRules()
	if len(globals) != 1 || globals[0]["name"] != "Delete noHL" || globals[0]["enabled"] != false {
		t.Fatalf("Global rules = %v, want the shared one, turned off", globals)
	}
	if rules := fx.qui.allRules(fixtureInstance); len(rules) != 1 || rules[0]["name"] != "Tag tier1" {
		t.Errorf("instance rules = %v, want only the one from movies/", rules)
	}
	e := fx.entry(globalPath)
	if e == nil || e.QuiInstanceID != GlobalID || e.QuiHash == "" {
		t.Fatalf("state = %+v, want linked to Global with a baseline", e)
	}

	// Updates go to the same Global rule and keep the user's fields.
	id := int(globals[0]["id"].(float64))
	fx.qui.editGlobal(id, map[string]any{"enabled": true, "trackerPattern": "real-tracker", "instanceSelection": map[string]any{"mode": "only", "instances": []any{1}}})
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()
	got := fx.qui.globalRule(id)
	if conditionRatio(got) != 3.0 || got["enabled"] != true || got["trackerPattern"] != "real-tracker" || got["instanceSelection"] == nil {
		t.Errorf("after update: %v", got)
	}
	if len(fx.qui.globalRules()) != 1 {
		t.Error("update made another Global rule")
	}
	if names, _ := ListInstanceBackups(fx.cfg, GlobalID); len(names) == 0 {
		t.Error("Global rules not backed up before the update")
	}
	fx.qui.resetRequests()
	fx.autoSyncTick()
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("an unchanged rule was written again: %s", describeWrites(ws))
	}
}

// A folder that only happens to be called global is an ordinary folder.
func TestFolderNamedGlobalWithoutMarker(t *testing.T) {
	fx := newSubFixture(t)
	fx.qui.withGlobal()
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	if n := len(fx.qui.globalRules()); n != 0 {
		t.Errorf("%d Global rules, want 0", n)
	}
	if n := len(fx.qui.allRules(fixtureInstance)); n != 1 {
		t.Errorf("%d rules on the instance, want 1", n)
	}
}

func TestGlobalRulesOutOfReach(t *testing.T) {
	for name, status := range map[string]int{"older Qui": 404, "limited key": 403, "Qui error": 500} {
		t.Run(name, func(t *testing.T) {
			fx := newGlobalFixture(t)
			fx.qui.setGlobalStatus(status)
			fx.publish(map[string]map[string]any{
				globalFile:         repoRuleFile("delete-nohl", "Delete noHL", 2),
				"movies/Tag tier1": repoRuleFile("tag-tier1", "Tag tier1", 1),
			})
			fx.autoSyncTick()
			if rules := fx.qui.allRules(fixtureInstance); len(rules) != 1 || rules[0]["name"] != "Tag tier1" {
				t.Fatalf("instance rules = %v: the Global one must wait, the other must not", rules)
			}
			p := fx.plan()
			pr := mustFind(t, p, globalPath)
			if pr.Status != RuleStatusGlobalUnavailable || p.GlobalUnavailable == "" {
				t.Fatalf("status %q, reason %q", pr.Status, p.GlobalUnavailable)
			}

			// The user puts it on the instance, and it stays there, also
			// when the Global rules come within reach.
			res := fx.apply([]SyncApplyDecision{{RepoPath: globalPath, Action: "create_new", QuiInstanceID: fixtureInstance, AutoSync: true}})
			if len(res.Created) != 1 {
				t.Fatalf("result = %+v", res)
			}
			fx.qui.setGlobalStatus(0)
			fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
			fx.autoSyncTick()
			if n := len(fx.qui.globalRules()); n != 0 {
				t.Errorf("%d Global rules, want 0", n)
			}
			if _, rule := fx.qui.ruleByName(fixtureInstance, "Delete noHL"); conditionRatio(rule) != 3.0 {
				t.Errorf("rule on the instance not updated: %v", rule)
			}
		})
	}
}

// A linked Global rule is left alone, not taken for deleted or turned
// off, while the Global rules cannot be read.
func TestLinkedGlobalRuleWhileOutOfReach(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id := int(fx.qui.globalRules()[0]["id"].(float64))
	fx.qui.editGlobal(id, map[string]any{"enabled": true})

	fx.qui.setGlobalStatus(403)
	if pr := mustFind(t, fx.plan(), globalPath); pr.Status != RuleStatusGlobalUnavailable {
		t.Errorf("status = %q", pr.Status)
	}
	fx.publish(map[string]map[string]any{globalFile: nil, "movies/Other": repoRuleFile("other", "Other", 1)})
	fx.autoSyncTick()
	if e := fx.entry(globalPath); e == nil || e.DeactivatedBecauseRemoved {
		t.Errorf("state = %+v: not turned off, so it must not be marked as if", e)
	}
	res := fx.apply(nil, globalPath)
	if len(res.Failed) != 1 || len(res.Deactivated) != 0 {
		t.Errorf("turn off by hand: %+v", res)
	}

	fx.qui.setGlobalStatus(0)
	fx.autoSyncTick()
	if got := fx.qui.globalRule(id); got["enabled"] != false {
		t.Error("removed rule not turned off once Global was in reach")
	}
}

// The maintainer makes a rule Global. The user's rule keeps running
// untouched, and no second copy appears, until the user decides.
func TestMovedToGlobalWaitsForUser(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.qui.resetRequests()
	fx.autoSyncTick()
	fx.autoSyncTick()
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Fatalf("auto-sync wrote to Qui: %s", describeWrites(ws))
	}
	p := fx.plan()
	pr := mustFind(t, p, globalPath)
	if pr.Status != RuleStatusMovedToGlobal || pr.MovedFrom != rulePath || pr.QuiRuleID != id || pr.Action != ActionDecide || !pr.AutoSync {
		t.Fatalf("plan rule = %+v", pr)
	}
	if len(p.Removed) != 0 || len(p.Orphans) != 0 {
		t.Errorf("also listed as removed %+v or the user's own %+v", p.Removed, p.Orphans)
	}

	t.Run("applying the plan as it is decides nothing", func(t *testing.T) {
		if res := fx.decide(pr, ActionDecide); len(res.Failed) != 1 {
			t.Errorf("result = %+v", res)
		}
	})

	res := fx.decide(pr, ActionMoveToGlobal)
	if len(res.Moved) != 1 || len(res.Failed) != 0 || res.Backup == "" {
		t.Fatalf("result = %+v", res)
	}
	if fx.qui.rule(fixtureInstance, id) != nil {
		t.Error("rule still on the instance")
	}
	got := fx.qui.globalRule(id)
	if got == nil || conditionRatio(got) != 3.0 || got["trackerPattern"] != "real-tracker" || got["enabled"] != false {
		t.Fatalf("Global rule = %v, want the new content, the user's trackers, turned off", got)
	}
	if got["sortOrder"] != 5.0 {
		t.Errorf("sortOrder = %v, want the maintainer's place among the Global rules", got["sortOrder"])
	}
	if e := fx.entry(rulePath); e != nil {
		t.Errorf("old state entry left: %+v", e)
	}
	if pr := mustFind(t, fx.plan(), globalPath); pr.Status != RuleStatusUpToDate || pr.QuiInstanceID != GlobalID || !pr.AutoSync {
		t.Errorf("next plan = %+v", pr)
	}
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if got := fx.qui.globalRule(id); conditionRatio(got) != 4.0 {
		t.Errorf("later update not applied: %v", got)
	}
}

func TestMovedToGlobalKeptOnInstance(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	fx.qui.resetRequests()
	res := fx.decide(mustFind(t, fx.plan(), globalPath), ActionKeepInPlace)
	if len(res.Kept) != 1 || len(res.Failed) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("keeping wrote to Qui: %s", describeWrites(ws))
	}
	fx.autoSyncTick()
	got := fx.qui.rule(fixtureInstance, id)
	if conditionRatio(got) != 3.0 || got["enabled"] != true {
		t.Errorf("rule on the instance = %v, want it updated and still on", got)
	}
	if n := len(fx.qui.globalRules()); n != 0 {
		t.Errorf("%d Global rules, want 0", n)
	}

	// The maintainer moves it back: the user's rule never left, so there
	// is nothing to ask.
	fx.publish(map[string]map[string]any{globalFile: nil, moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if got := fx.qui.rule(fixtureInstance, id); conditionRatio(got) != 4.0 || got["enabled"] != true {
		t.Errorf("after the move back: %v", got)
	}
	if n := len(fx.qui.allRules(fixtureInstance)); n != 1 {
		t.Errorf("%d rules on the instance, want 1", n)
	}
}

// The user's edits in Qui survive the move and show as edits after it.
func TestMovedToGlobalKeepsUserEdits(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	res := fx.decide(mustFind(t, fx.plan(), globalPath), ActionMoveToGlobal)
	if len(res.Moved) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if got := fx.qui.globalRule(id); conditionRatio(got) != 9.0 {
		t.Errorf("the user's edit was overwritten: %v", got)
	}
	if pr := mustFind(t, fx.plan(), globalPath); pr.Status != RuleStatusUpdateAndChanged {
		t.Errorf("status = %q", pr.Status)
	}
}

// Moving needs the Global rules; keeping does not.
func TestMovedToGlobalOnOlderQui(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.qui.setGlobalStatus(404)
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()
	p := fx.plan()
	pr := mustFind(t, p, globalPath)
	if pr.Status != RuleStatusMovedToGlobal || p.GlobalUnavailable == "" {
		t.Fatalf("plan rule = %+v, reason %q", pr, p.GlobalUnavailable)
	}
	if res := fx.decide(pr, ActionMoveToGlobal); len(res.Failed) != 1 || fx.qui.rule(fixtureInstance, id) == nil {
		t.Errorf("move on an older Qui: %+v", res)
	}
	if res := fx.decide(pr, ActionKeepInPlace); len(res.Kept) != 1 {
		t.Errorf("keep on an older Qui: %+v", res)
	}
}

// A failed update after the move leaves the rule linked where it now is.
func TestMovedToGlobalUpdateFails(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	pr := mustFind(t, fx.plan(), globalPath)
	fx.qui.failGlobalPUT = true
	if res := fx.decide(pr, ActionMoveToGlobal); len(res.Failed) != 1 || len(res.Moved) != 0 {
		t.Fatalf("result = %+v", res)
	}
	fx.qui.failGlobalPUT = false
	if pr := mustFind(t, fx.plan(), globalPath); pr.QuiRuleID != id || pr.QuiInstanceID != GlobalID || pr.Status != RuleStatusUpdateAvailable {
		t.Errorf("plan rule = %+v", pr)
	}
}

func TestMovedFromGlobal(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick()
	id := int(fx.qui.globalRules()[0]["id"].(float64))
	fx.qui.editGlobal(id, map[string]any{"enabled": true})
	fx.publish(map[string]map[string]any{globalFile: nil, moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.qui.resetRequests()
	fx.autoSyncTick()
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Fatalf("auto-sync wrote to Qui: %s", describeWrites(ws))
	}
	pr := mustFind(t, fx.plan(), rulePath)
	if pr.Status != RuleStatusMovedFromGlobal || pr.QuiInstanceID != GlobalID {
		t.Fatalf("plan rule = %+v", pr)
	}
	if res := fx.decide(pr, ActionKeepInPlace); len(res.Kept) != 1 {
		t.Fatalf("result = %+v", res)
	}
	fx.autoSyncTick()
	if got := fx.qui.globalRule(id); conditionRatio(got) != 3.0 || got["enabled"] != true {
		t.Errorf("Global rule = %v", got)
	}
	if n := len(fx.qui.allRules(fixtureInstance)); n != 0 {
		t.Errorf("%d rules on the instance, want 0", n)
	}
}

// The user moves the rule to Global in their own Qui. qui-sync follows it
// and keeps its place among the Global rules.
func TestFollowsUserMoveToGlobal(t *testing.T) {
	fx := newSubFixture(t)
	fx.qui.withGlobal()
	fx.qui.addGlobal(liveRule("Own", 1))
	id := fx.linkedOnInstance()
	fx.qui.moveToGlobal(fixtureInstance, id, "Delete noHL")
	fx.autoSyncTick()
	e := fx.entry(rulePath)
	if e == nil || e.QuiInstanceID != GlobalID || e.QuiRuleID != id {
		t.Fatalf("state = %+v", e)
	}
	if n := len(fx.qui.allRules(fixtureInstance)); n != 0 {
		t.Errorf("created again on the instance: %d rules", n)
	}
	fx.publish(map[string]map[string]any{moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()
	got := fx.qui.globalRule(id)
	if conditionRatio(got) != 3.0 || got["sortOrder"] != 6.0 {
		t.Errorf("Global rule = %v, want the update in the same place", got)
	}

	// The maintainer makes it Global too: the same place, nothing to ask.
	fx.markGlobal()
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if got := fx.qui.globalRule(id); conditionRatio(got) != 4.0 || len(fx.qui.globalRules()) != 2 {
		t.Errorf("Global rule = %v of %d", got, len(fx.qui.globalRules()))
	}
}

// A subscription to one folder does not take Global rules, but keeps a
// rule from its folder that became one.
func TestOneFolderSubscriptionAndGlobal(t *testing.T) {
	fx := newGlobalFixture(t)
	sub := fx.state.SubscriptionSnapshot(fx.slug)
	if err := fx.state.UpdateSubscription(fx.slug, sub.URL, sub.Branch, sub.Auth, "movies", fixtureInstance); err != nil {
		t.Fatal(err)
	}
	id := fx.linkedOnInstance()
	fx.publish(map[string]map[string]any{
		moviesFile:     nil,
		globalFile:     repoRuleFile("delete-nohl", "Delete noHL", 3),
		"global/Other": repoRuleFile("other", "Other", 1),
	})
	fx.autoSyncTick()
	if n := len(fx.qui.globalRules()); n != 0 {
		t.Errorf("%d Global rules, want 0", n)
	}
	p := fx.plan()
	pr := mustFind(t, p, globalPath)
	if len(p.Rules) != 1 || pr.Status != RuleStatusMovedToGlobal {
		t.Fatalf("plan = %+v", p.Rules)
	}
	fx.decide(pr, ActionMoveToGlobal)
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.autoSyncTick()
	if got := fx.qui.globalRule(id); conditionRatio(got) != 4.0 {
		t.Errorf("the moved rule no longer follows the repo: %v", got)
	}
}

// A rule the user skipped stays skipped when it becomes Global.
func TestSkippedRuleStaysSkippedAsGlobal(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	fx.apply([]SyncApplyDecision{{RepoPath: rulePath, Action: "skip"}})
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.autoSyncTick()
	if len(fx.qui.globalRules()) != 0 || len(fx.qui.allRules(fixtureInstance)) != 0 {
		t.Error("a skipped rule was created")
	}
	if pr := mustFind(t, fx.plan(), globalPath); pr.Action != "skip" || pr.QuiInstanceID != GlobalID {
		t.Errorf("plan rule = %+v", pr)
	}
}

// Auto turned off stays off through a move.
func TestSettledMoveKeepsAutoOff(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.state.SetRuleAutoSync(fx.slug, rulePath, false)
	fx.qui.moveToGlobal(fixtureInstance, id, "Delete noHL")
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.qui.resetRequests()
	fx.autoSyncTick()
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("Auto is off, but auto-sync wrote: %s", describeWrites(ws))
	}
	if pr := mustFind(t, fx.plan(), globalPath); pr.Status != RuleStatusUpdateAvailable || pr.QuiRuleID != id {
		t.Errorf("plan rule = %+v", pr)
	}
}

func TestApplyRefusesWrongTarget(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	fx.qui.resetRequests()
	for _, target := range []int{GlobalID, 2, -5} {
		res := fx.apply([]SyncApplyDecision{{RepoPath: rulePath, Action: "create_new", QuiInstanceID: target}})
		if len(res.Failed) != 1 {
			t.Errorf("target %d: %+v", target, res)
		}
	}
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("wrote to Qui: %s", describeWrites(ws))
	}
}

// The user moved the rule to Global from another subscription already.
// This one must not add a second copy, or write the same rule.
func TestMovedToGlobalWhenUserHasItAlready(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	have := fx.qui.addGlobal(liveRule("Delete noHL", 3))
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	pr := mustFind(t, fx.plan(), globalPath)
	if pr.SameGlobalID != have {
		t.Fatalf("plan rule = %+v", pr)
	}
	res := fx.apply([]SyncApplyDecision{{RepoPath: pr.RepoPath, Action: ActionUseExistingGlobal, MovedFrom: pr.MovedFrom, QuiRuleID: pr.SameGlobalID}})
	if len(res.Skipped) != 1 || len(res.Failed) != 0 || res.Backup == "" || res.GlobalBackup != "" {
		t.Fatalf("result = %+v", res)
	}
	if r := fx.qui.rule(fixtureInstance, id); r == nil || r["enabled"] != false || r["trackerPattern"] != "real-tracker" {
		t.Errorf("rule on the instance = %v, want it off and otherwise the same", r)
	}
	if n := len(fx.qui.globalRules()); n != 1 {
		t.Errorf("%d Global rules, want 1", n)
	}
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 4)})
	fx.qui.resetRequests()
	fx.autoSyncTick()
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("auto-sync wrote to Qui: %s", describeWrites(ws))
	}
	p := fx.plan()
	if pr := mustFind(t, p, globalPath); pr.Action != "skip" || len(p.Removed) != 0 {
		t.Errorf("next plan = %+v, removed %+v", pr, p.Removed)
	}
}

// The Global rule was moved from another instance and runs only there.
// Turning off this one would leave the instance without the rule.
func TestUseExistingGlobalThatSkipsTheInstance(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	have := fx.qui.addGlobal(liveRule("Delete noHL", 3))
	fx.qui.globalOnly = map[int]int{have: fixtureInstance + 1}
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	pr := mustFind(t, fx.plan(), globalPath)
	if !pr.SameGlobalSkips {
		t.Errorf("plan does not say the Global rule skips the instance: %+v", pr)
	}
	fx.qui.editRule(fixtureInstance, id, map[string]any{"enabled": true})
	use := []SyncApplyDecision{{RepoPath: pr.RepoPath, Action: ActionUseExistingGlobal, MovedFrom: pr.MovedFrom, QuiRuleID: pr.SameGlobalID}}
	if res := fx.apply(use); len(res.Failed) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if fx.qui.rule(fixtureInstance, id)["enabled"] != true {
		t.Error("the rule on the instance was turned off")
	}
	// The user lets the Global rule run here too.
	fx.qui.globalOnly = nil
	if pr := mustFind(t, fx.plan(), globalPath); pr.SameGlobalID != have || pr.SameGlobalSkips {
		t.Errorf("plan rule = %+v", pr)
	}
	if res := fx.apply(use); len(res.Skipped) != 1 || len(res.Failed) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if fx.qui.rule(fixtureInstance, id)["enabled"] != false {
		t.Error("the rule on the instance is still on")
	}
}

// Several answers in one Apply: each rule gets its own, one backup covers
// them all, and a rule that cannot be moved does not stop the others.
func TestAnswerSeveralMovesAtOnce(t *testing.T) {
	fx := newGlobalFixture(t)
	names := []string{"Rule A", "Rule B", "Rule C"}
	before, after := map[string]map[string]any{}, map[string]map[string]any{}
	for _, n := range names {
		file := repoRuleFile(Slugify(n), n, 2)
		before["movies/"+n+".json"] = file
		after["movies/"+n+".json"], after["global/"+n+".json"] = nil, file
	}
	fx.publish(before)
	fx.pull()
	var create []SyncApplyDecision
	for _, n := range names {
		create = append(create, SyncApplyDecision{RepoPath: "movies/" + Slugify(n), Action: "create_new"})
	}
	if res := fx.apply(create); len(res.Created) != 3 {
		t.Fatalf("result = %+v", res)
	}
	have := fx.qui.addGlobal(liveRule("Rule C", 2))
	fx.qui.globalOnly = map[int]int{have: fixtureInstance + 1}
	fx.publish(after)
	fx.pull()
	p := fx.plan()
	var answers []SyncApplyDecision
	for _, n := range names {
		pr := mustFind(t, p, "global/"+Slugify(n))
		d := SyncApplyDecision{RepoPath: pr.RepoPath, Action: ActionMoveToGlobal, MovedFrom: pr.MovedFrom, QuiRuleID: pr.QuiRuleID}
		if pr.SameGlobalID != 0 {
			d.Action, d.QuiRuleID = ActionUseExistingGlobal, pr.SameGlobalID
		}
		answers = append(answers, d)
	}
	res := fx.apply(answers)
	if len(res.Moved) != 2 || len(res.Failed) != 1 || res.Backup == "" {
		t.Fatalf("result = %+v", res)
	}
	if n := len(fx.qui.globalRules()); n != 3 {
		t.Errorf("%d Global rules, want 3", n)
	}
	if n := len(fx.qui.allRules(fixtureInstance)); n != 1 {
		t.Errorf("%d rules left on the instance, want Rule C only", n)
	}
	if pr := mustFind(t, fx.plan(), "global/"+Slugify("Rule C")); pr.Action != "decide" {
		t.Errorf("Rule C = %+v, want it still waiting", pr)
	}
}

// Moved to Global from another subscription after this plan was made:
// moving this one too would leave two rules with the same name.
func TestStaleMoveDoesNotDuplicateGlobalRule(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	pr := mustFind(t, fx.plan(), globalPath)
	fx.qui.addGlobal(liveRule("Delete noHL", 3))
	if res := fx.decide(pr, ActionMoveToGlobal); len(res.Failed) != 1 {
		t.Errorf("result = %+v", res)
	}
	if len(fx.qui.globalRules()) != 1 || fx.qui.rule(fixtureInstance, id) == nil {
		t.Error("the rule was moved")
	}
	if pr := mustFind(t, fx.plan(), globalPath); pr.SameGlobalID == 0 {
		t.Errorf("new plan = %+v", pr)
	}
}

func TestUseExistingGlobalForgetsOldLink(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.linkedOnInstance()
	have := fx.qui.addGlobal(liveRule("Delete noHL", 3))
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	pr := mustFind(t, fx.plan(), globalPath)
	fx.apply([]SyncApplyDecision{{RepoPath: pr.RepoPath, Action: ActionUseExistingGlobal, MovedFrom: pr.MovedFrom, QuiRuleID: have}})
	if e := fx.entry(globalPath); e == nil || e.QuiRuleID != 0 || e.LinkedAction != "skip" || e.QuiInstanceID != GlobalID {
		t.Errorf("entry = %+v", e)
	}
}

// Skipped and included again without access to Global rules: still held
// back, so it can be put on the instance.
func TestIncludeGlobalRuleAgainOnOlderQui(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.qui.setGlobalStatus(404)
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	for _, action := range []string{"skip", "create_new"} {
		if err := fx.state.SetRuleDecision(fx.slug, globalPath, GlobalID, 0, action, nil); err != nil {
			t.Fatal(err)
		}
	}
	if pr := mustFind(t, fx.plan(), globalPath); pr.Status != RuleStatusGlobalUnavailable || pr.Action != "create_new" {
		t.Errorf("plan rule = %+v", pr)
	}
}

// The same rule in two folders became one Global rule. The plan asks
// about one; auto-sync must not turn the other one off afterwards.
func TestSameRuleInTwoFoldersMadeGlobal(t *testing.T) {
	const tvFile = "tv/Delete noHL TV"
	for _, action := range []string{ActionKeepInPlace, ActionMoveToGlobal} {
		fx := newGlobalFixture(t)
		fx.publish(map[string]map[string]any{moviesFile: repoRuleFile("delete-nohl", "Delete noHL", 2), tvFile: repoRuleFile("delete-nohl", "Delete noHL TV", 2)})
		fx.autoSyncTick()
		id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL TV")
		other, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
		for _, r := range []int{id, other} {
			fx.qui.editRule(fixtureInstance, r, map[string]any{"enabled": true})
		}
		fx.publish(map[string]map[string]any{moviesFile: nil, tvFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
		fx.pull()
		if res := fx.decide(mustFind(t, fx.plan(), globalPath), action); len(res.Failed) != 0 {
			t.Fatalf("%s: %+v", action, res)
		}
		fx.autoSyncTick()
		on := 0
		for _, r := range fx.qui.allRules(fixtureInstance) {
			if r["enabled"] == true {
				on++
			}
		}
		if want := map[string]int{ActionKeepInPlace: 2, ActionMoveToGlobal: 1}[action]; on != want {
			t.Errorf("%s: %d rules on, want %d", action, on, want)
		}
		p := fx.plan()
		if len(p.Removed) != 1 || p.Removed[0].Hold != RemovedHoldMoved {
			t.Fatalf("%s: removed = %+v", action, p.Removed)
		}
		// The user can still turn it off.
		if res := fx.apply(nil, p.Removed[0].RepoPath); len(res.Deactivated) != 1 {
			t.Errorf("%s: turn off = %+v", action, res)
		}
	}
}

// The target was another instance for a while, and auto-sync put the
// Global rule in place there.
func TestMovedToGlobalWhileTargetWasAnotherInstance(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.qui.addRule(2, liveRule("Own", 1))
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.state.SetTargetInstanceID(fx.slug, 2)
	fx.autoSyncTick()
	fx.state.SetTargetInstanceID(fx.slug, fixtureInstance)
	fx.autoSyncTick()
	if fx.qui.rule(fixtureInstance, id)["enabled"] != true {
		t.Error("auto-sync turned the rule off")
	}
}

// Moved to Global in Qui after the plan: not the same as gone.
func TestTurnOffRemovedRuleThatWasMovedToGlobal(t *testing.T) {
	for _, status := range []int{0, 403} {
		fx := newGlobalFixture(t)
		id := fx.linkedOnInstance()
		fx.publish(map[string]map[string]any{moviesFile: nil})
		fx.pull()
		fx.plan()
		fx.qui.moveToGlobal(fixtureInstance, id, "Delete noHL")
		if status != 0 {
			fx.qui.setGlobalStatus(status)
		}
		if res := fx.apply(nil, rulePath); len(res.Failed) != 1 || len(res.Deactivated) != 0 || fx.entry(rulePath).DeactivatedBecauseRemoved {
			t.Errorf("status %d: %+v", status, res)
		}
	}
}

func TestLinkedRuleMayBeGlobalWithLimitedKey(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.qui.moveToGlobal(fixtureInstance, id, "Delete noHL")
	fx.qui.setGlobalStatus(403)
	p := fx.plan()
	if pr := mustFind(t, p, rulePath); pr.Status != RuleStatusMissingInQui || !pr.MaybeGlobal || p.GlobalUnavailable == "" {
		t.Errorf("plan rule = %+v, reason %q", pr, p.GlobalUnavailable)
	}
}

func TestMoveToGlobalWithoutBaselineKeepsContent(t *testing.T) {
	fx := newGlobalFixture(t)
	id := fx.linkedOnInstance()
	fx.state.SetRuleQuiHash(fx.slug, rulePath, "", nil)
	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"ratio": 9.0}})
	fx.publish(map[string]map[string]any{moviesFile: nil, globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	fx.pull()
	fx.decide(mustFind(t, fx.plan(), globalPath), ActionMoveToGlobal)
	if got := fx.qui.globalRule(id); conditionRatio(got) != 9.0 {
		t.Errorf("Global rule = %v", got)
	}
}
