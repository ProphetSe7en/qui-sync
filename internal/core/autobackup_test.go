package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the backup qui-sync takes before it writes to Qui:
// Apply, auto-sync and restore each snapshot the target instance first
// and write nothing when that fails.

// snapshotRules reads a snapshot directory into rule name -> rule.
func snapshotRules(t *testing.T, cfg *Config, inst int, name string) map[string]map[string]any {
	t.Helper()
	dir := filepath.Join(InstanceBackupDir(cfg, inst), name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read snapshot %s: %v", name, err)
	}
	out := map[string]map[string]any{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var r map[string]any
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		out[r["name"].(string)] = r
	}
	return out
}

func autoBackups(t *testing.T, cfg *Config, inst int, kind string) []string {
	t.Helper()
	names, err := listAutoBackups(cfg, inst, kind)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// blockBackupDir puts a file where the instance's backup directory
// should be, so every attempt to write a snapshot there fails.
func blockBackupDir(t *testing.T, cfg *Config, inst int) {
	t.Helper()
	p := InstanceBackupDir(cfg, inst)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestApplyBacksUpBeforeWriting(t *testing.T) {
	fx := newSubFixture(t)
	fx.qui.addRule(fixtureInstance, liveRule("Delete noHL", 1))
	fx.qui.addRule(fixtureInstance, liveRule("Private rule", 7))
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()

	res := fx.applyPlan(fx.plan(), false)
	if len(res.Updated) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if res.Backup == "" {
		t.Fatal("apply wrote to Qui without reporting a backup")
	}
	if got := autoBackups(t, fx.cfg, fixtureInstance, BackupKindBeforeSync); len(got) != 1 || got[0] != res.Backup {
		t.Fatalf("before-sync snapshots = %v, want [%s]", got, res.Backup)
	}
	snap := snapshotRules(t, fx.cfg, fixtureInstance, res.Backup)
	if len(snap) != 2 {
		t.Fatalf("snapshot has %d rules, want the whole instance (2)", len(snap))
	}
	if conditionRatio(snap["Delete noHL"]) != 1.0 {
		t.Errorf("snapshot ratio = %v, want 1: the state before the write", conditionRatio(snap["Delete noHL"]))
	}
	if snap["Delete noHL"]["trackerPattern"] != "real-tracker" {
		t.Error("snapshot lost the user's trackers")
	}
	if _, rule := fx.qui.ruleByName(fixtureInstance, "Delete noHL"); conditionRatio(rule) != 2.0 {
		t.Error("the update itself did not land")
	}
}

func TestApplyWritesNothingWhenBackupFails(t *testing.T) {
	fx := newSubFixture(t)
	fx.qui.addRule(fixtureInstance, liveRule("Delete noHL", 1))
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()
	p := fx.plan()
	blockBackupDir(t, fx.cfg, fixtureInstance)
	fx.qui.resetRequests()

	var ds []SyncApplyDecision
	for _, r := range p.Rules {
		ds = append(ds, SyncApplyDecision{RepoPath: r.RepoPath, Action: r.Action, QuiRuleID: r.QuiRuleID})
	}
	res, err := ApplySync(context.Background(), fx.cfg, fx.qui.client(), fx.state, fx.slug, SyncApplyRequest{
		QuiInstanceID: fixtureInstance,
		Decisions:     ds,
	})
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err = %v, result = %+v; want a backup error", err, res)
	}
	if w := fx.qui.writes(); len(w) != 0 {
		t.Errorf("Qui was written to without a backup: %s", describeWrites(w))
	}
	if e := fx.entry(rulePath); e != nil && e.AppliedSHA != "" {
		t.Errorf("state recorded an apply that never happened: %+v", e)
	}
}

func TestApplyWithOnlySkipsTakesNoBackup(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.pull()

	res := fx.apply([]SyncApplyDecision{{RepoPath: rulePath, Action: "skip"}})
	if res.Backup != "" {
		t.Errorf("backup %q taken for an apply that writes nothing", res.Backup)
	}
	if got := autoBackups(t, fx.cfg, fixtureInstance, BackupKindBeforeSync); len(got) != 0 {
		t.Errorf("snapshots = %v, want none", got)
	}
}

// A snapshot is taken only when Qui differs from the last one. Qui
// bumps updatedAt on every write; that alone may not add a snapshot.
// An edit made in Qui does, so the edit can be got back from the
// Backups page.
func TestApplyBacksUpOnlyWhenQuiChanged(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/Delete noHL": repoRuleFile("delete-nohl", "Delete noHL", 2)})
	fx.autoSyncTick() // creates the rule; snapshot of the empty instance
	id, _ := fx.qui.ruleByName(fixtureInstance, "Delete noHL")
	update := []SyncApplyDecision{{RepoPath: rulePath, Action: "update_existing", QuiRuleID: id, AutoSync: true}}

	fx.apply(update) // snapshot with the rule
	fx.apply(update) // only updatedAt differs from that snapshot
	fx.apply(update)
	if got := autoBackups(t, fx.cfg, fixtureInstance, BackupKindBeforeSync); len(got) != 2 {
		t.Fatalf("snapshots = %v, want 2: writes over an unchanged Qui added snapshots", got)
	}

	fx.qui.editRule(fixtureInstance, id, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 9.0}})
	fx.apply(update)
	got := autoBackups(t, fx.cfg, fixtureInstance, BackupKindBeforeSync)
	if len(got) != 3 {
		t.Fatalf("an edit in Qui did not get a snapshot: %v", got)
	}
	if r := snapshotRules(t, fx.cfg, fixtureInstance, got[0])["Delete noHL"]; conditionRatio(r) != 9.0 {
		t.Errorf("newest snapshot ratio = %v, want the user's 9", conditionRatio(r))
	}
}

func TestAutoBackupRetention(t *testing.T) {
	cfg := newBackupTestCfg(t)
	now := time.Now()
	scheduled := backupFixture(t, cfg, 1, now, 1)

	var made []string
	for i := 0; i < AutoBackupKeep+2; i++ {
		raw := json.RawMessage(fmt.Sprintf(`{"id":1,"name":"Rule","sortOrder":%d}`, i))
		name, err := BackupBeforeWrite(context.Background(), cfg, 1, []Automation{{ID: 1, Name: "Rule", Raw: raw}}, BackupKindBeforeSync)
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, name)
	}
	// One restore snapshot, which sync snapshots must not push out.
	restoreName, err := BackupBeforeWrite(context.Background(), cfg, 1, nil, BackupKindBeforeRestore)
	if err != nil {
		t.Fatal(err)
	}

	got := autoBackups(t, cfg, 1, BackupKindBeforeSync)
	if len(got) != AutoBackupKeep {
		t.Fatalf("kept %d before-sync snapshots, want %d: %v", len(got), AutoBackupKeep, got)
	}
	if got[0] != made[len(made)-1] {
		t.Errorf("newest kept = %s, want %s", got[0], made[len(made)-1])
	}
	for _, gone := range made[:2] {
		for _, n := range got {
			if n == gone {
				t.Errorf("oldest snapshot %s survived", gone)
			}
		}
	}
	if r := autoBackups(t, cfg, 1, BackupKindBeforeRestore); len(r) != 1 || r[0] != restoreName {
		t.Errorf("before-restore snapshots = %v", r)
	}

	// Scheduled retention keeps one scheduled snapshot and touches no
	// automatic ones, which also may not count towards its floor.
	backupFixture(t, cfg, 1, now, 400)
	deleted, err := PruneInstanceBackups(cfg, 1, 365, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] == scheduled[0] {
		t.Errorf("scheduled prune deleted %v, want only the 400-day-old one", deleted)
	}
	if n := len(autoBackups(t, cfg, 1, BackupKindBeforeSync)); n != AutoBackupKeep {
		t.Errorf("scheduled prune removed automatic snapshots: %d left", n)
	}
}

func TestBackupKindOf(t *testing.T) {
	cases := map[string]string{
		"2026-12-09_10-00-00":                BackupKindScheduled,
		"2026-12-09_10-00-00_before-sync":    BackupKindBeforeSync,
		"2026-12-09_10-00-00-3_before-sync":  BackupKindBeforeSync,
		"2026-12-09_10-00-00_before-restore": BackupKindBeforeRestore,
		"copied-in-by-hand":                  BackupKindScheduled,
	}
	for name, want := range cases {
		if got := BackupKindOf(name); got != want {
			t.Errorf("BackupKindOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// restoreFixture: a fake Qui with one rule, backed up the normal way.
func restoreFixture(t *testing.T) (*Config, *fakeQui, int, string) {
	t.Helper()
	cfg := newBackupTestCfg(t)
	fq := newFakeQui(t)
	id := fq.addRule(1, liveRule("Delete noHL", 1))
	dir, _, err := CreateBackup(context.Background(), cfg, fq.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, fq, id, filepath.Base(dir)
}

func TestRestoreBacksUpTargetAndCanBeUndone(t *testing.T) {
	cfg, fq, id, snap := restoreFixture(t)
	fq.editRule(1, id, map[string]any{"conditions": map[string]any{"schemaVersion": "1", "ratio": 5.0}})

	res, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, snap, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || res.Created != 0 || res.Failed != 0 || res.Backup == "" {
		t.Fatalf("result = %+v", res)
	}
	if conditionRatio(fq.rule(1, id)) != 1.0 {
		t.Fatalf("ratio = %v after restore, want 1", conditionRatio(fq.rule(1, id)))
	}
	if r := snapshotRules(t, cfg, 1, res.Backup)["Delete noHL"]; conditionRatio(r) != 5.0 {
		t.Fatalf("before-restore snapshot ratio = %v, want 5", conditionRatio(r))
	}

	// Restoring the before-restore snapshot puts the edit back.
	if _, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, res.Backup, 1); err != nil {
		t.Fatal(err)
	}
	if conditionRatio(fq.rule(1, id)) != 5.0 {
		t.Errorf("undo left ratio %v, want 5", conditionRatio(fq.rule(1, id)))
	}
}

func TestRestoreCreatesRulesMissingFromTarget(t *testing.T) {
	cfg, fq, id, snap := restoreFixture(t)
	fq.deleteRule(1, id)

	res, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, snap, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || res.Updated != 0 {
		t.Fatalf("result = %+v", res)
	}
	_, rule := fq.ruleByName(1, "Delete noHL")
	if rule == nil || rule["trackerPattern"] != "real-tracker" || rule["enabled"] != true {
		t.Errorf("restored rule = %v, want every field from the backup", rule)
	}
}

func TestRestoreRefusesBadOrMissingBackup(t *testing.T) {
	cfg, fq, _, _ := restoreFixture(t)
	fq.resetRequests()
	listsBefore := fq.listCount()

	for _, name := range []string{"../1", "x.tmp", "", ".."} {
		if _, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, name, 1); !errors.Is(err, ErrInvalidBackupName) {
			t.Errorf("name %q: err = %v, want ErrInvalidBackupName", name, err)
		}
	}
	if _, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, "2000-01-01_00-00-00", 1); !errors.Is(err, ErrBackupNotFound) {
		t.Errorf("missing backup: err = %v, want ErrBackupNotFound", err)
	}
	if fq.listCount() != listsBefore || len(fq.writes()) != 0 {
		t.Error("a refused restore still talked to Qui")
	}
}

func TestRestoreWritesNothingWhenBackupFails(t *testing.T) {
	cfg, fq, _, snap := restoreFixture(t)
	fq.mu.Lock()
	fq.instances[2] = "other"
	fq.rules[2] = map[int]map[string]any{}
	fq.mu.Unlock()
	blockBackupDir(t, cfg, 2)
	fq.resetRequests()

	_, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, snap, 2)
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err = %v, want a backup error", err)
	}
	if w := fq.writes(); len(w) != 0 {
		t.Errorf("restore wrote without a backup: %s", describeWrites(w))
	}
}

// Restoring the oldest before-restore snapshot when retention is full:
// the backup taken first prunes exactly that snapshot. The restore must
// still put every rule back.
func TestRestoreOfSnapshotPrunedByItsOwnBackup(t *testing.T) {
	cfg, fq, id, _ := restoreFixture(t)
	var oldest string
	for i := 0; i < AutoBackupKeep; i++ {
		fq.editRule(1, id, map[string]any{"sortOrder": i})
		_, rule := fq.ruleByName(1, "Delete noHL")
		raw, _ := json.Marshal(rule)
		name, err := BackupBeforeWrite(context.Background(), cfg, 1, []Automation{{ID: id, Name: "Delete noHL", Raw: raw}}, BackupKindBeforeRestore)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = name
		}
	}
	fq.editRule(1, id, map[string]any{"sortOrder": 99})

	res, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, oldest, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || res.Failed != 0 {
		t.Fatalf("result = %+v, want the rule restored", res)
	}
	if got := fq.rule(1, id)["sortOrder"]; got != 0.0 {
		t.Errorf("sortOrder = %v, want 0 from the restored snapshot", got)
	}
}
