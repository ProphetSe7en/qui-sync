package core

import (
	"context"
	"strings"
	"testing"
)

// followFolder makes the fixture's subscription follow one folder only.
func (fx *subFixture) followFolder(category string) {
	fx.t.Helper()
	sub := fx.state.SubscriptionSnapshot(fx.slug)
	if err := fx.state.UpdateSubscription(fx.slug, sub.URL, sub.Branch, sub.Auth, category, sub.TargetInstanceID); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *subFixture) instanceRequests() []string {
	fx.t.Helper()
	fx.qui.mu.Lock()
	defer fx.qui.mu.Unlock()
	var out []string
	for _, r := range fx.qui.requests {
		if strings.HasPrefix(r.Path, "/api/instances/") {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

// A subscription that takes only Global rules plans, applies and
// auto-syncs without an instance, and never touches one.
func TestGlobalOnlySubscriptionNeedsNoInstance(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{
		globalFile:         repoRuleFile("delete-nohl", "Delete noHL", 2),
		"movies/Tag tier1": repoRuleFile("tag-tier1", "Tag tier1", 1),
	})
	fx.followFolder(GlobalCategory)
	fx.pull()
	dir := SubscriptionCloneDir(fx.cfg.Paths().Sources, fx.slug)
	if !GlobalOnly(dir, GlobalCategory) || GlobalOnly(dir, "") || GlobalOnly(dir, "movies") {
		t.Fatal("GlobalOnly: want true for the Global folder only")
	}
	fx.qui.resetRequests()

	ctx := context.Background()
	plan, err := PlanSync(ctx, fx.cfg, fx.qui.client(), fx.state, fx.slug, GlobalID)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Rules) != 1 || plan.Rules[0].QuiInstanceID != GlobalID || plan.Rules[0].Action != "create_new" {
		t.Fatalf("plan = %+v, want the Global rule, created in Global", plan.Rules)
	}
	res, err := ApplySync(ctx, fx.cfg, fx.qui.client(), fx.state, fx.slug, SyncApplyRequest{
		QuiInstanceID: GlobalID,
		Decisions:     []SyncApplyDecision{{RepoPath: globalPath, Action: "create_new", AutoSync: true}},
	})
	if err != nil || len(res.Failed) != 0 || len(res.Created) != 1 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if g := fx.qui.globalRules(); len(g) != 1 || g[0]["name"] != "Delete noHL" {
		t.Fatalf("Global rules = %v", g)
	}
	if n := len(fx.qui.allRules(fixtureInstance)); n != 0 {
		t.Errorf("%d rules on the instance, want 0", n)
	}

	// Auto-sync follows the target that Plan in the web UI saves.
	fx.state.SetTargetInstanceID(fx.slug, GlobalID)
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 3)})
	w := NewAutoSyncWorker(
		func() *Config { return fx.cfg },
		func() *ConsumerState { return fx.state },
		func() (*QuiClient, error) { return fx.qui.client(), nil },
	)
	w.runOnce(ctx)
	if g := fx.qui.globalRules(); len(g) != 1 || conditionRatio(g[0]) != 3.0 {
		t.Errorf("after auto-sync: %v", g)
	}
	if names, _ := ListInstanceBackups(fx.cfg, GlobalID); len(names) == 0 {
		t.Error("Global rules not backed up before the update")
	}
	if names, _ := ListInstanceBackups(fx.cfg, fixtureInstance); len(names) != 0 {
		t.Errorf("instance backed up: %v", names)
	}
	if reqs := fx.instanceRequests(); len(reqs) != 0 {
		t.Errorf("requests to an instance: %v", reqs)
	}
}

// Without an instance, a subscription with rules for one is refused.
func TestGlobalOnlyRefusedForInstanceRules(t *testing.T) {
	fx := newGlobalFixture(t)
	fx.publish(map[string]map[string]any{
		globalFile:         repoRuleFile("delete-nohl", "Delete noHL", 2),
		"movies/Tag tier1": repoRuleFile("tag-tier1", "Tag tier1", 1),
	})
	fx.pull()
	ctx := context.Background()
	if _, err := PlanSync(ctx, fx.cfg, fx.qui.client(), fx.state, fx.slug, GlobalID); err == nil {
		t.Error("plan without an instance accepted a subscription with movies/")
	}
	_, err := ApplySync(ctx, fx.cfg, fx.qui.client(), fx.state, fx.slug, SyncApplyRequest{
		QuiInstanceID: GlobalID,
		Decisions:     []SyncApplyDecision{{RepoPath: "movies/tag-tier1", Action: "create_new"}},
	})
	if err == nil {
		t.Error("apply without an instance accepted a rule for movies/")
	}
	if ws := fx.qui.writes(); len(ws) != 0 {
		t.Errorf("writes: %s", describeWrites(ws))
	}
}

// A rule the subscription already placed on an instance keeps asking for
// that instance, even when its folder is now a Global folder.
func TestGlobalOnlyRefusedWhenPlacedOnInstance(t *testing.T) {
	fx := newSubFixture(t)
	fx.qui.withGlobal()
	fx.publish(map[string]map[string]any{globalFile: repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.followFolder(GlobalCategory)
	fx.pull()
	fx.applyPlan(fx.plan(), false)
	if e := fx.entry(globalPath); e == nil || e.QuiInstanceID != fixtureInstance {
		t.Fatalf("entry = %+v, want on the instance", e)
	}
	fx.markGlobal()
	fx.publish(nil)
	fx.pull()
	_, err := PlanSync(context.Background(), fx.cfg, fx.qui.client(), fx.state, fx.slug, GlobalID)
	if err == nil || !strings.Contains(err.Error(), "instance 1") {
		t.Errorf("plan error = %v, want it to name instance 1", err)
	}
}
