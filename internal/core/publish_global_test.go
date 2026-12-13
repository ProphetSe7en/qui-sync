package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newSharingFixture(t *testing.T) (*fakeQui, *Config) {
	t.Helper()
	q, cfg := newMaintainerFixture(t)
	q.withGlobal()
	cfg.ShareGlobalRules = true
	return q, cfg
}

func repoFile(t *testing.T, cfg *Config, rel string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RepoDir, filepath.FromSlash(rel)))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPublishGlobalRules(t *testing.T) {
	q, cfg := newSharingFixture(t)
	rule := liveRule("Delete noHL", 1)
	rule["instanceSelection"] = map[string]any{"mode": "only", "instances": []any{1}}
	id := q.addGlobal(rule)
	q.addRule(1, liveRule("Tag tier1", 1))

	diff := mustExport(t, cfg, q, ExportOptions{})
	if len(diff.Added) != 2 {
		t.Fatalf("diff = %+v", diff)
	}
	got := repoFile(t, cfg, "global/Delete noHL.json")
	if got == nil || got["_slug"] != "delete-nohl" {
		t.Fatalf("global/ file = %v", got)
	}
	for _, k := range []string{"id", "enabled", "instanceSelection", "willNotRunOn"} {
		if _, ok := got[k]; ok {
			t.Errorf("published file has %s", k)
		}
	}
	if got["trackerPattern"] != "tracker_1" {
		t.Errorf("real tracker published: %v", got["trackerPattern"])
	}
	if !isGlobalFolder(filepath.Join(cfg.RepoDir, "global")) || isGlobalFolder(filepath.Join(cfg.RepoDir, "movies")) {
		t.Error("only the global folder should be marked")
	}
	if diff := mustExport(t, cfg, q, ExportOptions{}); !diff.Empty() || len(diff.Incoming) != 0 {
		t.Errorf("second export = %+v, want nothing", diff)
	}

	// Deleted in Qui: archived like any other rule, without the extra
	// tick a moved rule needs.
	q.mu.Lock()
	delete(q.global, id)
	q.mu.Unlock()
	if diff := mustExport(t, cfg, q, ExportOptions{}); len(diff.Removed) != 1 || diff.Removed[0].MovedToGlobal {
		t.Errorf("diff = %+v", diff)
	}
	if repoFile(t, cfg, "archive/global/Delete noHL.json") == nil {
		t.Error("not archived")
	}
}

func TestGlobalRulesNotPublishedUnlessShared(t *testing.T) {
	q, cfg := newSharingFixture(t)
	cfg.ShareGlobalRules = false
	q.addGlobal(liveRule("Delete noHL", 1))
	if diff := mustExport(t, cfg, q, ExportOptions{}); !diff.Empty() {
		t.Errorf("diff = %+v", diff)
	}
}

// Nothing is written when the Global rules should be shared but cannot be
// read: half an export would leave files that no commit covers.
func TestPublishStopsBeforeWritingWithoutGlobalAccess(t *testing.T) {
	q, cfg := newSharingFixture(t)
	q.addRule(1, liveRule("Tag tier1", 1))
	q.setGlobalStatus(403)
	if _, err := RunExport(context.Background(), cfg, q.client(), ExportOptions{}); err == nil {
		t.Fatal("export went through")
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoDir, "movies")); !os.IsNotExist(err) {
		t.Error("rule files were written")
	}
}

func TestPublishRefusesInstanceInGlobalFolder(t *testing.T) {
	q, cfg := newSharingFixture(t)
	cfg.ExportInstances[0].Category = "global"
	if _, err := RunExport(context.Background(), cfg, q.client(), ExportOptions{}); err == nil {
		t.Fatal("export mixed an instance's rules into the Global folder")
	}
}

// A shared rule moved to Global in Qui: its file moves along, with the
// same slug, and nothing is archived.
func TestPublishMovesFileOfRuleMovedToGlobal(t *testing.T) {
	for _, newName := range []string{"Delete noHL", "Delete noHL (imported)"} {
		t.Run(newName, func(t *testing.T) {
			q, cfg := newSharingFixture(t)
			id := q.addRule(1, liveRule("Delete noHL", 1))
			q.addRule(1, liveRule("Tag tier1", 1))
			mustExport(t, cfg, q, ExportOptions{})
			st, _ := LoadMaintainerState(cfg.Paths().State)
			st.SetSortOrderOverride(1, id, 77)
			if err := st.Save(cfg.Paths().State); err != nil {
				t.Fatal(err)
			}
			q.moveToGlobal(1, id, newName)

			preview := mustExport(t, cfg, q, ExportOptions{DryRun: true})
			if len(preview.Moved) != 1 || len(preview.Removed) != 0 || len(preview.Added) != 0 || len(preview.Incoming) != 0 {
				t.Fatalf("preview = %+v", preview)
			}
			m := preview.Moved[0]
			if m.OldCategory != "movies" || m.Category != "global" || m.Slug != "delete-nohl" || m.InstanceID != GlobalID {
				t.Errorf("moved = %+v", m)
			}

			// Unticked: both the file and the preview stay as they are.
			mustExport(t, cfg, q, ExportOptions{Include: map[string]bool{}})
			if repoFile(t, cfg, "movies/Delete noHL.json") == nil || repoFile(t, cfg, "global/"+newName+".json") != nil {
				t.Fatal("an unticked move was carried out")
			}

			mustExport(t, cfg, q, ExportOptions{Include: map[string]bool{m.RuleKey(): true}})
			if repoFile(t, cfg, "movies/Delete noHL.json") != nil {
				t.Error("old file left behind")
			}
			got := repoFile(t, cfg, "global/"+newName+".json")
			if got == nil || got["_slug"] != "delete-nohl" {
				t.Fatalf("new file = %v", got)
			}
			if got["sortOrder"] == 77.0 {
				t.Error("the priority from the instance came along")
			}
			if repoFile(t, cfg, "archive/movies/Delete noHL.json") != nil {
				t.Error("a moved rule was archived")
			}
			log, _ := os.ReadFile(filepath.Join(cfg.RepoDir, "CHANGELOG.md"))
			if !strings.Contains(string(log), "### Moved") || !strings.Contains(string(log), "(from `movies/`)") {
				t.Errorf("changelog does not mention the move:\n%s", log)
			}
			if diff := mustExport(t, cfg, q, ExportOptions{}); !diff.Empty() || len(diff.Incoming) != 0 {
				t.Errorf("next export = %+v, want nothing", diff)
			}
		})
	}
}

// A rule the user keeps private stays private when it becomes Global.
func TestExcludedRuleStaysPrivateAsGlobal(t *testing.T) {
	q, cfg := newSharingFixture(t)
	id := q.addRule(1, liveRule("Private", 1))
	st, _ := LoadMaintainerState(cfg.Paths().State)
	st.SetExcluded(1, id, true)
	if err := st.Save(cfg.Paths().State); err != nil {
		t.Fatal(err)
	}
	q.moveToGlobal(1, id, "Private")
	if diff := mustExport(t, cfg, q, ExportOptions{}); !diff.Empty() {
		t.Fatalf("diff = %+v", diff)
	}
	st, _ = LoadMaintainerState(cfg.Paths().State)
	if !st.ExcludedSnapshot(GlobalID)[id] {
		t.Error("the rule list shows it as shared")
	}
	// Ticking it on the Global list shares it.
	st.SetExcluded(GlobalID, id, false)
	if err := st.Save(cfg.Paths().State); err != nil {
		t.Fatal(err)
	}
	if diff := mustExport(t, cfg, q, ExportOptions{}); len(diff.Added) != 1 {
		t.Errorf("diff = %+v", diff)
	}
}

// A new rule on the instance took over the old name and file. The Global
// rule gets its own file, and the instance keeps its one.
func TestMovedRuleWhoseFileWasTakenOver(t *testing.T) {
	q, cfg := newSharingFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	q.moveToGlobal(1, id, "Delete noHL")
	q.addRule(1, liveRule("Delete noHL", 9))
	mustExport(t, cfg, q, ExportOptions{})
	m, g := repoFile(t, cfg, "movies/Delete noHL.json"), repoFile(t, cfg, "global/Delete noHL.json")
	if m == nil || g == nil || conditionRatio(m) != 9.0 || conditionRatio(g) != 1.0 {
		t.Errorf("movies = %v\nglobal = %v", m, g)
	}
}

// A merged pull request changed the file before the rule was moved. The
// move must not undo it: it is shown as a change from GitHub, and taking
// it brings it into the Global rule.
func TestMovedRuleWithChangeFromGitHub(t *testing.T) {
	q, cfg := newSharingFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	file := filepath.Join(cfg.RepoDir, "movies", "Delete noHL.json")
	changed := repoFile(t, cfg, "movies/Delete noHL.json")
	changed["conditions"].(map[string]any)["ratio"] = 4
	data, _ := json.Marshal(changed)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	q.moveToGlobal(1, id, "Delete noHL")

	diff := mustExport(t, cfg, q, ExportOptions{})
	if len(diff.Incoming) != 1 || len(diff.Moved) != 0 {
		t.Fatalf("diff = %+v", diff)
	}
	in := diff.Incoming[0]
	if in.Category != "movies" || in.InstanceID != GlobalID || in.QuiID != id {
		t.Fatalf("incoming = %+v", in)
	}
	res, err := TakeIncoming(context.Background(), cfg, q.client(), []TakeItem{{InstanceID: GlobalID, QuiID: id, File: in.File}})
	if err != nil || res.Updated != 1 || len(res.Failed) != 0 {
		t.Fatalf("take: %+v %v", res, err)
	}
	got := q.globalRule(id)
	if conditionRatio(got) != 4.0 || got["trackerPattern"] != "real-tracker" {
		t.Errorf("Global rule = %v", got)
	}
	if diff := mustExport(t, cfg, q, ExportOptions{}); len(diff.Moved) != 1 || len(diff.Incoming) != 0 {
		t.Errorf("after taking: %+v", diff)
	}
	if g := repoFile(t, cfg, "global/Delete noHL.json"); g == nil || conditionRatio(g) != 4.0 {
		t.Errorf("global file = %v", g)
	}
}

// A rule someone added to global/ on GitHub becomes a Global rule when
// the maintainer takes it.
func TestTakeNewGlobalRule(t *testing.T) {
	q, cfg := newSharingFixture(t)
	q.addGlobal(liveRule("Mine", 1))
	mustExport(t, cfg, q, ExportOptions{})
	dir := filepath.Join(cfg.RepoDir, "global")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(repoRuleFile("new-one", "New one", 2))
	if err := os.WriteFile(filepath.Join(dir, "New one.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	diff := mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(diff.Incoming) != 1 || !diff.Incoming[0].NotInQui || diff.Incoming[0].InstanceID != GlobalID {
		t.Fatalf("incoming = %+v", diff.Incoming)
	}
	res, err := TakeIncoming(context.Background(), cfg, q.client(), []TakeItem{{InstanceID: GlobalID, File: "New one.json"}})
	if err != nil || res.Created != 1 {
		t.Fatalf("take: %+v %v", res, err)
	}
	if g := q.globalRules(); len(g) != 2 || len(q.allRules(1)) != 0 {
		t.Errorf("Global rules = %v", g)
	}
}

// A condition on one of the maintainer's instances names that instance
// and fails in every other Qui.
func TestInstanceConditionIsNotPublished(t *testing.T) {
	q, cfg := newSharingFixture(t)
	tied := liveRule("Tied", 1)
	tied["conditions"] = map[string]any{"tag": map[string]any{"condition": map[string]any{
		"operator": "AND", "conditions": []any{map[string]any{"field": "INSTANCE", "operator": "EQUAL",
			"instances": []any{map[string]any{"key": "k1", "name": "My TV box"}}}}}}}
	id := q.addGlobal(tied)
	limited := liveRule("TV only", 2)
	limited["instanceSelection"] = map[string]any{"mode": "only", "instances": []any{map[string]any{"key": "k1", "name": "My TV box"}}}
	q.addGlobal(limited)

	diff := mustExport(t, cfg, q, ExportOptions{})
	if len(diff.Added) != 1 || diff.Added[0].Name != "TV only" || repoFile(t, cfg, "global/Tied.json") != nil {
		t.Fatalf("added = %+v", diff.Added)
	}
	want := []ExportNotice{{QuiID: id, Name: "Tied", Kind: NoticeInstanceCondition}, {QuiID: diff.Added[0].QuiID, Name: "TV only", Kind: NoticeLimited}}
	if len(diff.Notices) != 2 || diff.Notices[0] != want[0] || diff.Notices[1] != want[1] {
		t.Errorf("notices = %+v", diff.Notices)
	}
	if strings.Contains(readRepoFile(t, cfg, "global/TV only.json"), "My TV box") {
		t.Error("the instance's name was published")
	}
}

// A published Global rule that gets such a condition keeps its published
// version: it is neither overwritten nor archived.
func TestInstanceConditionAddedLater(t *testing.T) {
	q, cfg := newSharingFixture(t)
	id := q.addGlobal(liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	q.editGlobal(id, map[string]any{"conditions": map[string]any{"field": "INSTANCE"}})
	diff := mustExport(t, cfg, q, ExportOptions{})
	if !diff.Empty() || len(diff.Notices) != 1 || repoFile(t, cfg, "global/Delete noHL.json") == nil {
		t.Errorf("diff = %+v", diff)
	}
}

// The same rule on two instances, made into one Global rule.
func TestSameRuleOnTwoInstancesMadeGlobal(t *testing.T) {
	q, cfg := newSharingFixture(t)
	cfg.ExportInstances = append(cfg.ExportInstances, ExportInstance{QuiInstanceID: 2, Category: "tv"})
	a, b := q.addRule(1, liveRule("Delete noHL", 1)), q.addRule(2, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	q.moveToGlobal(1, a, "Delete noHL")
	q.deleteRule(2, b)
	diff := mustExport(t, cfg, q, ExportOptions{})
	if len(diff.Moved) != 1 || len(diff.Removed) != 1 || diff.Removed[0].MovedToGlobal {
		t.Fatalf("diff = %+v", diff)
	}
	if repoFile(t, cfg, "global/Delete noHL.json") == nil || repoFile(t, cfg, "movies/Delete noHL.json") != nil || repoFile(t, cfg, "tv/Delete noHL.json") != nil {
		t.Error("files")
	}
}

// Leaving out a whole instance covers the rules moved from it to Global.
func TestRuleFromExcludedInstanceStaysPrivateAsGlobal(t *testing.T) {
	q, cfg := newSharingFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	st, _ := LoadMaintainerState(cfg.Paths().State)
	st.SetInstanceExcluded(1, true)
	if err := st.Save(cfg.Paths().State); err != nil {
		t.Fatal(err)
	}
	q.moveToGlobal(1, id, "Delete noHL")
	if diff := mustExport(t, cfg, q, ExportOptions{}); !diff.Empty() {
		t.Fatalf("diff = %+v", diff)
	}
	st, _ = LoadMaintainerState(cfg.Paths().State)
	if !st.ExcludedSnapshot(GlobalID)[id] {
		t.Error("the rule list shows it as shared")
	}
	st.SetExcluded(GlobalID, id, false)
	if err := st.Save(cfg.Paths().State); err != nil {
		t.Fatal(err)
	}
	if diff := mustExport(t, cfg, q, ExportOptions{}); len(diff.Added) != 1 {
		t.Errorf("included again: %+v", diff)
	}
}

// Files that are not Global rules must not become so by being in the way.
func TestExportRefusesUnmarkedGlobalFolder(t *testing.T) {
	q, cfg := newSharingFixture(t)
	dir := filepath.Join(cfg.RepoDir, "global")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Old.json"), []byte(`{"_slug":"old","name":"Old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RunExport(context.Background(), cfg, q.client(), ExportOptions{}); err == nil || isGlobalFolder(dir) {
		t.Errorf("err = %v, marked %v", err, isGlobalFolder(dir))
	}
}
