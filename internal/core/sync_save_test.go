package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each rule Apply creates is linked in the state file on disk
// before the next write, so stopping partway never leaves a rule in Qui
// that qui-sync does not know it made.
func TestApply_StateSavedAfterEachCreate(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{
		"movies/Rule A": repoRuleFile("rule-a", "Rule A", 1),
		"movies/Rule B": repoRuleFile("rule-b", "Rule B", 2),
	})
	fx.pull()
	p := fx.plan()

	statePath := filepath.Join(fx.cfg.Paths().State, "consumer.state.json")
	posts := 0
	var linkedOnDisk []string
	fx.qui.onRequest = func(method, _ string) {
		if method != http.MethodPost {
			return
		}
		posts++
		if posts != 2 {
			return
		}
		// The second create is starting: the first must be on disk.
		data, err := os.ReadFile(statePath)
		if err != nil {
			return
		}
		var st ConsumerState
		if json.Unmarshal(data, &st) != nil || st.Subscriptions[fx.slug] == nil {
			return
		}
		for path, e := range st.Subscriptions[fx.slug].Rules {
			if e.LinkedAction == "update_existing" && e.QuiRuleID != 0 {
				linkedOnDisk = append(linkedOnDisk, path)
			}
		}
	}
	res := fx.applyPlan(p, true)
	if len(res.Created) != 2 {
		t.Fatalf("result = %+v, want 2 created", res)
	}
	if len(linkedOnDisk) != 1 {
		t.Fatalf("before the second create the state file linked %v, want the first rule", linkedOnDisk)
	}
}

// A state saved partway (after a create) must not show a rule this
// apply already updated as changed in Qui, if qui-sync stops there.
func TestApply_PartwayStateKeepsUpdatedRuleClean(t *testing.T) {
	fx, _ := linkedFixture(t)
	fx.publish(map[string]map[string]any{
		"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 4),
		"movies/Rule B":      repoRuleFile("rule-b", "Rule B", 1),
	})
	fx.pull()
	p := fx.plan()

	statePath := filepath.Join(fx.cfg.Paths().State, "consumer.state.json")
	var snapshot []byte
	sawPost := false
	fx.qui.onRequest = func(method, _ string) {
		if method == http.MethodPost {
			sawPost = true
			return
		}
		// The first request after the create: what is on disk now is
		// what a stop at this point would leave.
		if sawPost && snapshot == nil {
			snapshot, _ = os.ReadFile(statePath)
		}
	}
	fx.applyPlan(p, true)
	fx.qui.onRequest = nil
	if snapshot == nil {
		t.Fatal("no request after the create")
	}

	if err := os.WriteFile(statePath, snapshot, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadConsumerState(fx.cfg.Paths().State)
	if err != nil {
		t.Fatal(err)
	}
	fx.state = st
	if s := statusOf(t, fx); s != RuleStatusUpToDate {
		t.Fatalf("updated rule after a stop partway = %q, want up_to_date", s)
	}
}

// Saves of the same file from several goroutines never leave a broken
// file behind.
func TestState_ConcurrentSavesStayValid(t *testing.T) {
	dir := t.TempDir()
	st, err := LoadConsumerState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddSubscription("s", "https://example.invalid/r.git", "main", SubscriptionAuth{Mode: GitAuthPublic}, "", 1); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 400)
	done := make(chan struct{})
	for g := 0; g < 4; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < 100; i++ {
				errs <- st.Save(dir)
			}
		}()
	}
	for g := 0; g < 4; g++ {
		<-done
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	if _, err := LoadConsumerState(dir); err != nil {
		t.Fatalf("state file after concurrent saves: %v", err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

// Take into my Qui remembers each rule it creates before the next one.
func TestTakeIncoming_StateSavedAfterEachCreate(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	var items []TakeItem
	for _, name := range []string{"Rule A", "Rule B"} {
		data, _ := json.MarshalIndent(map[string]any{
			"_slug": strings.ToLower(strings.ReplaceAll(name, " ", "-")), "name": name,
			"trackerPattern": "tracker_1", "trackerDomains": []any{"tracker.xyz"},
			"conditions": map[string]any{"schemaVersion": "1", "ratio": 2},
		}, "", "  ")
		if err := os.WriteFile(filepath.Join(cfg.RepoDir, "movies", name+".json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		items = append(items, TakeItem{InstanceID: 1, File: name + ".json"})
	}
	mustExport(t, cfg, q, ExportOptions{DryRun: true})

	posts, assignedOnDisk := 0, -1
	q.onRequest = func(method, _ string) {
		if method != http.MethodPost {
			return
		}
		if posts++; posts != 2 {
			return
		}
		st, err := LoadMaintainerState(cfg.Paths().State)
		if err == nil {
			assignedOnDisk = len(st.Instance(1).Rules)
		}
	}
	res, err := TakeIncoming(context.Background(), cfg, q.client(), items)
	if err != nil || res.Created != 2 {
		t.Fatalf("take: %+v %v", res, err)
	}
	// "Delete noHL" plus the first created rule.
	if assignedOnDisk != 2 {
		t.Fatalf("before the second create the state file had %d rules, want 2", assignedOnDisk)
	}
}
