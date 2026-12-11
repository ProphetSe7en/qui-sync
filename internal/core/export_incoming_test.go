package core

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Incoming changes: rule files that changed in the share repository
// without going through the maintainer's Qui.

const incomingRulePath = "movies/Delete noHL.json"

func readRepoFile(t *testing.T, cfg *Config, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RepoDir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func editRepoFile(t *testing.T, cfg *Config, rel, from, to string) {
	t.Helper()
	data := readRepoFile(t, cfg, rel)
	edited := strings.Replace(data, from, to, 1)
	if edited == data {
		t.Fatalf("fixture: %q not in %s", from, data)
	}
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, rel), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustExport(t *testing.T, cfg *Config, q *fakeQui, opts ExportOptions) *ExportDiff {
	t.Helper()
	d, err := RunExport(context.Background(), cfg, q.client(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExportLeavesRepoChangeNotInQui(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)

	preview := mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(preview.Updated) != 0 || !preview.Empty() {
		t.Fatalf("preview = %+v, want nothing to publish", preview)
	}
	if len(preview.Incoming) != 1 {
		t.Fatalf("incoming = %+v, want the edited rule", preview.Incoming)
	}
	in := preview.Incoming[0]
	if in.QuiID != id || in.QuiChanged || in.NotInQui || in.File != "Delete noHL.json" {
		t.Errorf("incoming entry = %+v", in)
	}
	if got := strings.Join(changeDetailsOf(in), "; "); !strings.Contains(got, "1") || !strings.Contains(got, "5") {
		t.Errorf("incoming diff = %q, want ratio 1 to 5", got)
	}

	run := mustExport(t, cfg, q, ExportOptions{})
	if !run.Empty() || len(run.Incoming) != 1 {
		t.Fatalf("run = %+v", run)
	}
	if !strings.Contains(readRepoFile(t, cfg, incomingRulePath), `"ratio": 5`) {
		t.Fatal("export wrote the Qui version over the repository change")
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("export wrote to Qui: %s", describeWrites(ws))
	}
}

func changeDetailsOf(e DiffEntry) []string {
	var out []string
	for _, c := range e.FieldChanges {
		out = append(out, c.Field+" "+c.Old+" "+c.New+" "+strings.Join(c.Details, ","))
	}
	return out
}

func TestExportStillPublishesChangeInQui(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	q.editRule(1, id, map[string]any{"conditions": liveRule("x", 3)["conditions"]})

	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Updated) != 1 || len(d.Incoming) != 0 {
		t.Fatalf("diff = %+v, want one update", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, incomingRulePath), `"ratio": 3`) {
		t.Fatal("change in Qui not published")
	}
	// And again after that: the new publish is the baseline.
	q.editRule(1, id, map[string]any{"conditions": liveRule("x", 4)["conditions"]})
	if d := mustExport(t, cfg, q, ExportOptions{}); len(d.Updated) != 1 || len(d.Incoming) != 0 {
		t.Fatalf("second change: diff = %+v", d)
	}
}

func TestExportChangedOnBothSides(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	q.editRule(1, id, map[string]any{"conditions": liveRule("x", 3)["conditions"]})

	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Incoming) != 1 || !d.Incoming[0].QuiChanged || len(d.Updated) != 0 {
		t.Fatalf("diff = %+v, want one incoming change marked changed in Qui too", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, incomingRulePath), `"ratio": 5`) {
		t.Fatal("repository change overwritten without a choice")
	}

	// Publishing over it on purpose writes the Qui version, even with
	// an include list that does not name the rule.
	key := ruleKey(1, id)
	d = mustExport(t, cfg, q, ExportOptions{Include: map[string]bool{}, Overwrite: map[string]bool{key: true}})
	if len(d.Updated) != 1 || len(d.Incoming) != 0 {
		t.Fatalf("overwrite: diff = %+v", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, incomingRulePath), `"ratio": 3`) {
		t.Fatal("overwrite did not publish the Qui version")
	}
	if d := mustExport(t, cfg, q, ExportOptions{DryRun: true}); !d.Empty() || len(d.Incoming) != 0 {
		t.Fatalf("after overwrite: %+v, want nothing", d)
	}
}

func TestTakeIncomingUpdatesQui(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	editRepoFile(t, cfg, incomingRulePath, `"sortOrder": 5`, `"sortOrder": 9`)
	q.resetRequests()

	res, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, QuiID: id, File: "Delete noHL.json"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || len(res.Failed) != 0 || len(res.Backups) != 1 {
		t.Fatalf("result = %+v", res)
	}
	live := q.rule(1, id)
	if conditionRatio(live) != float64(5) {
		t.Errorf("ratio in Qui = %v, want 5", conditionRatio(live))
	}
	if live["trackerPattern"] != "real-tracker" || live["enabled"] != true || live["notify"] != true {
		t.Errorf("maintainer-owned fields changed: %+v", live)
	}
	if live["sortOrder"] != float64(5) {
		t.Errorf("sortOrder in Qui = %v, want it left at 5", live["sortOrder"])
	}
	state, _ := LoadMaintainerState(cfg.Paths().State)
	if v, ok := state.SortOrderOverride(1, id); !ok || v != 9 {
		t.Errorf("sort override = %d,%v, want 9 from the repository", v, ok)
	}
	if ws := q.writes(); len(ws) != 1 || ws[0].Method != "PUT" {
		t.Errorf("writes = %s, want one PUT", describeWrites(ws))
	}

	before := readRepoFile(t, cfg, incomingRulePath)
	if d := mustExport(t, cfg, q, ExportOptions{}); !d.Empty() || len(d.Incoming) != 0 {
		t.Fatalf("export after take = %+v, want nothing", d)
	}
	if after := readRepoFile(t, cfg, incomingRulePath); after != before {
		t.Errorf("export after take rewrote the file:\n%s\nwas\n%s", after, before)
	}
}

func TestTakeIncomingCreatesNewRule(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	contrib := map[string]any{
		"_slug": "tag-hdr", "_description": "Tags HDR releases",
		"name": "Tag HDR", "trackerPattern": "tracker_1", "trackerDomains": []any{"tracker.xyz"},
		"conditions": map[string]any{"schemaVersion": "1", "ratio": 2},
		"sortOrder":  3,
	}
	data, _ := json.MarshalIndent(contrib, "", "  ")
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, "movies", "Tag HDR.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Incoming) != 1 || !d.Incoming[0].NotInQui || d.Incoming[0].File != "Tag HDR.json" {
		t.Fatalf("incoming = %+v, want the new file", d.Incoming)
	}
	if !d.Empty() {
		t.Fatalf("diff = %+v, want nothing to publish", d)
	}

	res, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, File: "Tag HDR.json"}})
	if err != nil || res.Created != 1 || len(res.Failed) != 0 {
		t.Fatalf("take: %+v %v", res, err)
	}
	id, rule := q.ruleByName(1, "Tag HDR")
	if rule == nil {
		t.Fatal("rule not created")
	}
	if rule["enabled"] != false {
		t.Errorf("created rule enabled = %v, want false", rule["enabled"])
	}
	if _, has := rule["_description"]; has {
		t.Error("_description sent to Qui")
	}
	state, _ := LoadMaintainerState(cfg.Paths().State)
	if e, ok := state.Lookup(1, id); !ok || e.Slug != "tag-hdr" {
		t.Errorf("state entry = %+v", e)
	}
	if v, ok := state.SortOrderOverride(1, id); !ok || v != 3 {
		t.Errorf("sort override = %d,%v, want 3", v, ok)
	}

	d = mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(d.Incoming) != 0 || len(d.Added) != 0 || len(d.Removed) != 0 {
		t.Fatalf("export after take = %+v", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, "movies/Tag HDR.json"), "Tags HDR releases") {
		t.Error("description lost")
	}
}

func TestExportKeepsRepoDescription(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"name"`, `"_description": "Deletes what is not hardlinked",
  "name"`)
	// A description added in the repository is not something Qui can
	// hold, so it is neither incoming nor removed by the next publish.
	q.editRule(1, id, map[string]any{"conditions": liveRule("x", 3)["conditions"]})
	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Updated) != 1 || len(d.Incoming) != 0 {
		t.Fatalf("diff = %+v", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, incomingRulePath), "Deletes what is not hardlinked") {
		t.Fatal("export dropped the repository description")
	}
}

func TestTakeIncomingRejectsBadItems(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	other := q.addRule(1, liveRule("Other", 1))
	mustExport(t, cfg, q, ExportOptions{})
	// In Qui but not exported yet, with a file of the same name in the
	// repository: creating it again would make a duplicate.
	q.addRule(1, liveRule("Fresh", 1))
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, "movies", "Fresh.json"), []byte(`{"name": "Fresh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	q.resetRequests()
	items := []TakeItem{
		{InstanceID: 1, QuiID: 0, File: "Fresh.json"},
		{InstanceID: 1, QuiID: id, File: "../movies/Delete noHL.json"},
		{InstanceID: 1, QuiID: other, File: "Delete noHL.json"},
		{InstanceID: 1, QuiID: 0, File: "Delete noHL.json"},
		{InstanceID: 2, QuiID: id, File: "Delete noHL.json"},
		{InstanceID: 1, QuiID: 999, File: "Delete noHL.json"},
	}
	res, err := TakeIncoming(context.Background(), cfg, q.client(), items)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != len(items) || res.Updated+res.Created != 0 {
		t.Fatalf("result = %+v, want every item refused", res)
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("writes = %s", describeWrites(ws))
	}
	if len(res.Backups) != 0 {
		t.Errorf("backup taken with nothing to write: %v", res.Backups)
	}
}

func TestTakeIncomingWritesNothingWhenBackupFails(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	blockBackupDir(t, cfg, 1)
	q.resetRequests()
	res, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, QuiID: id, File: "Delete noHL.json"}})
	if err != nil || len(res.Failed) != 1 || res.Updated != 0 || !strings.Contains(res.Failed[0].Error, "backup") {
		t.Fatalf("result = %+v %v, want the item failed on the backup", res, err)
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("wrote to Qui without a backup: %s", describeWrites(ws))
	}
}

// State from before published hashes existed: git history tells what
// qui-sync last committed.
func gitInRepo(t *testing.T, dir, author string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME="+author, "GIT_AUTHOR_EMAIL="+author+"@local",
		"GIT_COMMITTER_NAME="+author, "GIT_COMMITTER_EMAIL="+author+"@local",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=gc.auto", "GIT_CONFIG_VALUE_0=0",
		"GIT_CONFIG_KEY_1=maintenance.auto", "GIT_CONFIG_VALUE_1=false")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func dropPublishedHashes(t *testing.T, cfg *Config) {
	t.Helper()
	if err := ForgetPublishedState(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestExportLegacyStateUsesGitHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	gitInRepo(t, cfg.RepoDir, "qui-sync", "init", "-q", "-b", "main")
	gitInRepo(t, cfg.RepoDir, "qui-sync", "add", "-A")
	gitInRepo(t, cfg.RepoDir, "qui-sync", "commit", "-q", "-m", "export")

	// A merged pull request by someone else.
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	gitInRepo(t, cfg.RepoDir, "contributor", "commit", "-q", "-am", "raise ratio")
	dropPublishedHashes(t, cfg)

	d := mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(d.Incoming) != 1 || d.Incoming[0].QuiChanged || len(d.Updated) != 0 {
		t.Fatalf("diff = %+v, want the pull request as incoming", d)
	}

	// The other way round: Qui changed, the file is still qui-sync's.
	gitInRepo(t, cfg.RepoDir, "qui-sync", "revert", "--no-edit", "HEAD")
	q.editRule(1, id, map[string]any{"conditions": liveRule("x", 3)["conditions"]})
	d = mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(d.Updated) != 1 || len(d.Incoming) != 0 {
		t.Fatalf("diff = %+v, want an ordinary update", d)
	}

	// A file qui-sync never committed where the rule writes.
	if err := os.Remove(filepath.Join(cfg.RepoDir, incomingRulePath)); err != nil {
		t.Fatal(err)
	}
	gitInRepo(t, cfg.RepoDir, "qui-sync", "commit", "-q", "-am", "drop")
	data, _ := json.Marshal(map[string]any{"name": "Delete noHL", "conditions": map[string]any{"ratio": 8}})
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, incomingRulePath), data, 0o644); err != nil {
		t.Fatal(err)
	}
	gitInRepo(t, cfg.RepoDir, "contributor", "add", "-A")
	gitInRepo(t, cfg.RepoDir, "contributor", "commit", "-q", "-m", "hand-made")
	d = mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(d.Incoming) != 1 || !d.Incoming[0].QuiChanged {
		t.Fatalf("diff = %+v, want a both-sides incoming change", d)
	}
}

func TestRemoveLegacyLocalSubscription(t *testing.T) {
	cfg := &Config{RepoDir: filepath.Join(t.TempDir(), "data", "repo")}
	if err := os.MkdirAll(cfg.RepoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(cfg.RepoDir, "keep.txt")
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	state, err := LoadConsumerState(cfg.Paths().State)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.AddSubscription(legacyLocalSlug, cfg.RepoDir, "HEAD", SubscriptionAuth{Mode: GitAuthPublic}, "", 0); err != nil {
		t.Fatal(err)
	}
	link := SubscriptionCloneDir(cfg.Paths().Sources, legacyLocalSlug)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfg.RepoDir, link); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveLegacyLocalSubscription(cfg, state)
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("link still there: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("working copy touched: %v", err)
	}
	if state.SubscriptionSnapshot(legacyLocalSlug) != nil {
		t.Error("subscription still in state")
	}

	// A real directory under that name is left alone.
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if removed, _ := RemoveLegacyLocalSubscription(cfg, state); removed {
		t.Error("removed a real directory")
	}
	if _, err := os.Stat(link); err != nil {
		t.Error("real directory deleted")
	}
}

func TestExportLeavesFileDeletedInRepo(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	if err := os.Remove(filepath.Join(cfg.RepoDir, incomingRulePath)); err != nil {
		t.Fatal(err)
	}

	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Added) != 0 || len(d.Incoming) != 1 || !d.Incoming[0].DeletedInRepo {
		t.Fatalf("diff = %+v, want the deletion as incoming", d)
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoDir, incomingRulePath)); !os.IsNotExist(err) {
		t.Fatal("export put the deleted file back")
	}

	// Taking the deletion stops sharing the rule; Qui keeps it.
	q.resetRequests()
	res, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, QuiID: id, File: "Delete noHL.json"}})
	if err != nil || res.Unshared != 1 || len(res.Failed) != 0 {
		t.Fatalf("take: %+v %v", res, err)
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("writes = %s, want none", describeWrites(ws))
	}
	state, _ := LoadMaintainerState(cfg.Paths().State)
	if !state.IsExcluded(1, id) {
		t.Error("rule not excluded after taking the deletion")
	}
	if d := mustExport(t, cfg, q, ExportOptions{DryRun: true}); !d.Empty() || len(d.Incoming) != 0 {
		t.Fatalf("after take: %+v", d)
	}
}

func TestExportLeavesFileRenamedInRepo(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	data := strings.Replace(readRepoFile(t, cfg, incomingRulePath), `"name": "Delete noHL"`, `"name": "Delete unlinked"`, 1)
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, "movies", "Delete unlinked.json"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.RepoDir, incomingRulePath)); err != nil {
		t.Fatal(err)
	}

	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Added) != 0 || len(d.Incoming) != 1 {
		t.Fatalf("diff = %+v, want one incoming rename", d)
	}
	in := d.Incoming[0]
	if in.QuiID != id || in.File != "Delete unlinked.json" || !in.RenamedInRepo || in.NotInQui || in.DeletedInRepo || in.QuiChanged {
		t.Fatalf("incoming = %+v", in)
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoDir, incomingRulePath)); !os.IsNotExist(err) {
		t.Fatal("export wrote the old file back")
	}

	res, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, QuiID: id, File: in.File}})
	if err != nil || res.Updated != 1 || res.Created != 0 {
		t.Fatalf("take: %+v %v", res, err)
	}
	if name := q.rule(1, id)["name"]; name != "Delete unlinked" {
		t.Errorf("name in Qui = %v", name)
	}
	if d := mustExport(t, cfg, q, ExportOptions{DryRun: true}); !d.Empty() || len(d.Incoming) != 0 {
		t.Fatalf("after take: %+v", d)
	}
}

func TestExportRenameInQuiKeepsEditedOldFile(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	q.editRule(1, id, map[string]any{"name": "Delete unlinked"})

	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Incoming) != 1 || !d.Incoming[0].QuiChanged || d.Incoming[0].File != "Delete noHL.json" {
		t.Fatalf("diff = %+v, want the edited old file as incoming", d)
	}
	if len(d.Renamed) != 0 || !d.Empty() {
		t.Fatalf("diff = %+v, want the rename held back", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, incomingRulePath), `"ratio": 5`) {
		t.Fatal("rename removed the edited file")
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoDir, "movies", "Delete unlinked.json")); !os.IsNotExist(err) {
		t.Fatal("rename written while held back")
	}
}

func TestExportRenameInQuiKeepsDescription(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"name"`, `"_description": "Kept across renames",
  "name"`)
	q.editRule(1, id, map[string]any{"name": "Delete unlinked"})
	d := mustExport(t, cfg, q, ExportOptions{})
	if len(d.Renamed) != 1 || len(d.Incoming) != 0 {
		t.Fatalf("diff = %+v, want a plain rename", d)
	}
	if !strings.Contains(readRepoFile(t, cfg, "movies/Delete unlinked.json"), "Kept across renames") {
		t.Fatal("description lost in the rename")
	}
}

func TestTakeIncomingUntrackedRule(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	mustExport(t, cfg, q, ExportOptions{})
	// A file in the repository, and a rule of the same name in Qui that
	// qui-sync has no state for (state lost, or a repo it did not build).
	data, _ := json.Marshal(map[string]any{"_slug": "delete-nohl", "name": "Delete noHL",
		"conditions": map[string]any{"schemaVersion": "1", "ratio": 7}})
	if err := os.MkdirAll(filepath.Join(cfg.RepoDir, "movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, incomingRulePath), data, 0o644); err != nil {
		t.Fatal(err)
	}
	id := q.addRule(1, liveRule("Delete noHL", 1))
	// Without git there is no record either way, so export treats this
	// as an update. Take must still work on a rule state does not know.
	res, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, QuiID: id, File: "Delete noHL.json"}})
	if err != nil || res.Updated != 1 || len(res.Failed) != 0 {
		t.Fatalf("take: %+v %v", res, err)
	}
	state, _ := LoadMaintainerState(cfg.Paths().State)
	if e, ok := state.Lookup(1, id); !ok || e.Slug != "delete-nohl" {
		t.Errorf("state = %+v", e)
	}
}

func TestTakeIncomingReportsPerInstanceFailure(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	cfg.ExportInstances = append(cfg.ExportInstances, ExportInstance{QuiInstanceID: 2, Category: "series"})
	q.mu.Lock()
	q.instances[2] = "second"
	q.rules[2] = map[int]map[string]any{}
	q.mu.Unlock()
	id := q.addRule(1, liveRule("Delete noHL", 1))
	id2 := q.addRule(2, liveRule("Series rule", 1))
	mustExport(t, cfg, q, ExportOptions{})
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	editRepoFile(t, cfg, "series/Series rule.json", `"ratio": 1`, `"ratio": 5`)
	blockBackupDir(t, cfg, 2)

	res, err := TakeIncoming(context.Background(), cfg, q.client(), []TakeItem{
		{InstanceID: 1, QuiID: id, File: "Delete noHL.json"},
		{InstanceID: 2, QuiID: id2, File: "Series rule.json"},
	})
	if err != nil {
		t.Fatalf("one instance failing failed the whole take: %v", err)
	}
	if res.Updated != 1 || len(res.Failed) != 1 || res.Failed[0].InstanceID != 2 {
		t.Fatalf("result = %+v", res)
	}
	if conditionRatio(q.rule(2, id2)) != float64(1) {
		t.Error("instance 2 written without a backup")
	}
}
