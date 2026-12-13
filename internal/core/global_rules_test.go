package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func latestGlobalBackup(t *testing.T, cfg *Config) string {
	t.Helper()
	names, err := ListInstanceBackups(cfg, GlobalBackupID)
	if err != nil || len(names) == 0 {
		t.Fatalf("no Global backup: %v %v", names, err)
	}
	return names[0]
}

// A Global backup holds every Global rule and restores them: a changed
// rule is put back under its id, a deleted one is created, and nothing
// is written to an instance.
func TestGlobalBackupAndRestore(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	ctx := context.Background()
	kept := q.addGlobal(liveRule("Tag seeded", 1))
	gone := q.addGlobal(liveRule("Delete old", 2))

	dir, n, err := CreateBackup(ctx, cfg, q.client(), GlobalBackupID)
	if err != nil || n != 2 {
		t.Fatalf("backup: %d rules, %v", n, err)
	}
	if want := filepath.Join(cfg.Paths().FullBackups, "global"); filepath.Dir(dir) != want {
		t.Errorf("backup written to %s, want it under %s", dir, want)
	}
	q.mu.Lock()
	want := conditionRatio(q.global[kept])
	q.global[kept]["conditions"] = map[string]any{"changed": true}
	delete(q.global, gone)
	q.mu.Unlock()
	q.resetRequests()

	res, err := RestoreBackup(ctx, cfg, q.client(), GlobalBackupID, filepath.Base(dir), GlobalBackupID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || res.Created != 1 || res.Failed != 0 || res.Backup == "" {
		t.Errorf("restore result: %+v", res)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if got := conditionRatio(q.global[kept]); got != want {
		t.Errorf("changed rule not put back: %v, want %v", got, want)
	}
	if len(q.global) != 2 || len(q.rules[1]) != 0 {
		t.Errorf("after restore: %d Global rules, %d on the instance", len(q.global), len(q.rules[1]))
	}
}

func TestGlobalBackupWithoutGlobalRules(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		global map[int]map[string]any
		status int
		want   error
		quiet  bool
	}{
		{"older Qui", nil, 0, ErrGlobalRulesUnsupported, true},
		{"none set up", map[int]map[string]any{}, 0, ErrNoGlobalRules, true},
		{"limited API key", nil, 403, ErrGlobalRulesForbidden, false},
		{"Qui error", nil, 500, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, cfg := newMaintainerFixture(t)
			q.global, q.globalStatus = tc.global, tc.status
			_, _, err := CreateBackup(ctx, cfg, q.client(), GlobalBackupID)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
			if _, err := BackupGlobalForSchedule(ctx, cfg, q.client()); (err == nil) != tc.quiet {
				t.Errorf("schedule run: error = %v, want none: %v", err, tc.quiet)
			}
			if _, err := os.Stat(InstanceBackupDir(cfg, GlobalBackupID)); err == nil {
				t.Error("an empty backup directory was left behind")
			}
		})
	}
}

// Schedules set to the same time can cover the same instance, and all of
// them cover the Global rules.
func TestBackupsFromSchedulesAtTheSameTime(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addGlobal(liveRule("Tag seeded", 1))
	q.addRule(1, liveRule("Delete noHL", 1))
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := BackupGlobalForSchedule(context.Background(), cfg, q.client()); err != nil || res.Rules != 1 {
				t.Errorf("%+v, %v", res, err)
			}
			if _, n, err := CreateBackup(context.Background(), cfg, q.client(), 1); err != nil || n != 1 {
				t.Errorf("instance: %d rules, %v", n, err)
			}
		}()
	}
	wg.Wait()
}

func TestScheduleRunBacksUpGlobalRules(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addRule(1, liveRule("Delete noHL", 1))
	q.addGlobal(liveRule("Tag seeded", 1))
	cfg.BackupSchedules = []BackupSchedule{{ID: "n", Name: "Nightly", Cron: "@daily", Enabled: true, Instances: []int{1}, RetentionDays: 30, KeepLastN: 3}}
	b := NewBackupScheduler(func() *Config { return cfg }, func() (*QuiClient, error) { return q.client(), nil })
	b.runOnce(context.Background(), "n")
	latestGlobalBackup(t, cfg)
	if names, _ := ListInstanceBackups(cfg, 1); len(names) != 1 {
		t.Errorf("instance backups: %v", names)
	}
	if days, keep := EffectiveRetentionForInstance(cfg, GlobalBackupID); days != 30 || keep != 3 {
		t.Errorf("Global retention = %d days, keep %d", days, keep)
	}
}

// No new Global snapshot, no pruning of the old ones. A schedule that
// never deletes wins over one that does.
func TestGlobalSnapshotsAreNotPrunedAway(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addRule(1, liveRule("Delete noHL", 1))
	old := filepath.Join(InstanceBackupDir(cfg, GlobalBackupID), "2020-01-01_00-00-00")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	kept := func() bool { _, err := os.Stat(old); return err == nil }
	short := BackupSchedule{ID: "n", Name: "Nightly", Cron: "@daily", Enabled: true, Instances: []int{1}, RetentionDays: 7}
	cfg.BackupSchedules = []BackupSchedule{short}
	b := NewBackupScheduler(func() *Config { return cfg }, func() (*QuiClient, error) { return q.client(), nil })
	if b.runOnce(context.Background(), "n"); !kept() {
		t.Fatal("pruned although there were no Global rules to back up")
	}
	cfg.BackupSchedules = []BackupSchedule{short, {ID: "k", Name: "Keep", Cron: "@daily", Enabled: true, Instances: []int{2}, KeepLastN: 5}}
	if days, keep := EffectiveRetentionForInstance(cfg, GlobalBackupID); days != 0 || keep != 0 {
		t.Errorf("retention = %d days, keep %d", days, keep)
	}
	q.addGlobal(liveRule("Tag seeded", 1))
	cfg.BackupSchedules = []BackupSchedule{short}
	if b.runOnce(context.Background(), "n"); kept() {
		t.Error("old snapshot not pruned after a new one was made")
	}
}

// With a key that may not read Global rules, a deleted rule can still be
// restored, and the result says what could not be checked.
func TestRestoreWarnsWhenKeyCannotReadGlobalRules(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	dir, _, err := CreateBackup(context.Background(), cfg, q.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	q.deleteRule(1, id)
	q.globalStatus = 403
	res, err := RestoreBackup(context.Background(), cfg, q.client(), 1, filepath.Base(dir), 1)
	if err != nil || res.Created != 1 || res.Warning == "" {
		t.Errorf("%+v, %v", res, err)
	}
}

func TestWithInstanceSelection(t *testing.T) {
	limited := `{"instanceSelection":{"mode":"only","instances":[{"key":"a"}]}}`
	for _, tc := range []struct{ payload, live, want string }{
		{`{"name":"x"}`, `{}`, `{"name":"x"}`},
		{limited, limited, limited},
		{`{"name":"x"}`, limited, `{"instanceSelection":{"mode":"all","instances":[]},"name":"x"}`},
	} {
		if got, err := withInstanceSelection([]byte(tc.payload), []byte(tc.live)); err != nil || string(got) != tc.want {
			t.Errorf("%s over %s: %s, %v", tc.payload, tc.live, got, err)
		}
	}
}

// When the clocks go back, a snapshot from an hour ago has this second's
// name. It is not a new backup.
func TestOldSnapshotWithTheSameNameIsNotANewBackup(t *testing.T) {
	dir := t.TempDir()
	if !takenJustNow(dir) {
		t.Error("a new snapshot is not recognised")
	}
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	if takenJustNow(dir) {
		t.Error("an hour-old snapshot counts as new")
	}
}

func TestRestoreDoesNotMixGlobalAndInstance(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addGlobal(liveRule("Tag seeded", 1))
	for _, ids := range [][2]int{{GlobalBackupID, 1}, {1, GlobalBackupID}, {0, 0}, {-2, -2}} {
		if _, err := RestoreBackup(context.Background(), cfg, q.client(), ids[0], "x", ids[1]); !errors.Is(err, ErrInvalidBackupName) {
			t.Errorf("restore %v: %v", ids, err)
		}
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("wrote to Qui: %s", describeWrites(ws))
	}
}

// A rule moved to Global since the backup is left out of a restore,
// also when Qui renamed it on the way. A different rule that happens to
// have the id does not count.
func TestRestoreSkipsRuleMovedToGlobal(t *testing.T) {
	for _, tc := range []struct {
		globalName string
		skipped    int
	}{{"Delete noHL", 1}, {"Delete noHL (imported)", 1}, {"Delete noHL (imported 2)", 1}, {"Something else", 0}} {
		t.Run(tc.globalName, func(t *testing.T) {
			q, cfg := newMaintainerFixture(t)
			ctx := context.Background()
			id := q.addRule(1, liveRule("Delete noHL", 1))
			dir, _, err := CreateBackup(ctx, cfg, q.client(), 1)
			if err != nil {
				t.Fatal(err)
			}
			q.moveToGlobal(1, id, tc.globalName)
			res, err := RestoreBackup(ctx, cfg, q.client(), 1, filepath.Base(dir), 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Skipped) != tc.skipped || res.Created != 1-tc.skipped || res.Failed != 0 {
				t.Errorf("result: %+v", res)
			}
		})
	}
}

func TestRestoreStopsWhenGlobalRulesCannotBeChecked(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	dir, _, err := CreateBackup(context.Background(), cfg, q.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	q.deleteRule(1, id)
	q.globalStatus = 500
	if _, err := RestoreBackup(context.Background(), cfg, q.client(), 1, filepath.Base(dir), 1); err == nil {
		t.Error("restore went on without knowing whether the rule was moved")
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("wrote to Qui: %s", describeWrites(ws))
	}
}

// A shared rule moved to Global is listed as moved. Its file is only
// archived when the user ticks it; a deleted rule is archived as before.
func TestExportKeepsFileOfRuleMovedToGlobal(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	ctx := context.Background()
	moved := q.addRule(1, liveRule("Delete noHL", 1))
	deleted := q.addRule(1, liveRule("Tag seeded", 2))
	run := func(o ExportOptions) *ExportDiff {
		t.Helper()
		d, err := RunExport(ctx, cfg, q.client(), o)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	run(ExportOptions{})
	q.moveToGlobal(1, moved, "Delete noHL")
	q.deleteRule(1, deleted)
	file := filepath.Join(cfg.RepoDir, "movies", "Delete noHL.json")
	exists := func() bool { _, err := os.Stat(file); return err == nil }

	p := run(ExportOptions{DryRun: true})
	flags := map[int]bool{}
	for _, e := range p.Removed {
		flags[e.QuiID] = e.MovedToGlobal
	}
	if len(flags) != 2 || !flags[moved] || flags[deleted] {
		t.Fatalf("preview: %+v", p.Removed)
	}
	if len(p.Incoming) != 0 {
		t.Errorf("the moved rule's file is offered as a new rule: %+v", p.Incoming)
	}

	d := run(ExportOptions{})
	if len(d.Removed) != 1 || d.Removed[0].QuiID != deleted || !exists() {
		t.Fatalf("export without a choice: removed %+v, file kept: %v", d.Removed, exists())
	}
	if p := run(ExportOptions{DryRun: true}); len(p.Removed) != 1 || len(p.Incoming) != 0 {
		t.Errorf("next preview: removed %+v, incoming %+v", p.Removed, p.Incoming)
	}

	// Include alone is what an older preview of an update would send.
	if d = run(ExportOptions{Include: map[string]bool{ruleKey(1, moved): true}}); len(d.Removed) != 0 || !exists() {
		t.Fatalf("archived without being ticked: %+v", d.Removed)
	}
	for _, status := range []int{403, 500} {
		q.globalStatus = status
		if p := run(ExportOptions{DryRun: true}); len(p.Removed) != 1 || p.Removed[0].GlobalUnknown == "" || p.Removed[0].MovedToGlobal {
			t.Errorf("preview with status %d: %+v", status, p.Removed)
		}
		if d = run(ExportOptions{}); len(d.Removed) != 0 || !exists() {
			t.Fatalf("archived without knowing whether it was moved (%d): %+v", status, d.Removed)
		}
	}
	q.globalStatus = 0

	ticked := map[string]bool{ruleKey(1, moved): true}
	d = run(ExportOptions{Include: ticked, ArchiveMoved: ticked})
	if len(d.Removed) != 1 || exists() {
		t.Errorf("ticked rule not archived: %+v, file kept: %v", d.Removed, exists())
	}
}

func TestGlobalBackupFileCanBeSentBack(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addGlobal(liveRule("Tag seeded", 1))
	dir, _, err := CreateBackup(context.Background(), cfg, q.client(), GlobalBackupID)
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var rule map[string]any
	if err := json.Unmarshal(data, &rule); err != nil {
		t.Fatal(err)
	}
	if _, ok := rule["willNotRunOn"]; ok {
		t.Error("backup holds willNotRunOn, which Qui refuses on save")
	}
	if rule["name"] != "Tag seeded" || rule["conditions"] == nil {
		t.Errorf("backup file: %s", data)
	}
}
