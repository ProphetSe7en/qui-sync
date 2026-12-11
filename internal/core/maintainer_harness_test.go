package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Maintainer-side tests against the fake Qui: export and backup.

func newMaintainerFixture(t *testing.T) (*fakeQui, *Config) {
	t.Helper()
	q := newFakeQui(t)
	cfg := &Config{
		Mode:            "maintainer",
		RepoDir:         filepath.Join(t.TempDir(), "data", "repo"),
		ExportInstances: []ExportInstance{{QuiInstanceID: 1, Category: "movies"}},
	}
	return q, cfg
}

func TestExportNeverWritesToQui(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	q.addRule(1, liveRule("Delete noHL", 1))
	if _, err := RunExport(context.Background(), cfg, q.client(), ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("export wrote to the maintainer's Qui: %s", describeWrites(ws))
	}
	data, err := os.ReadFile(filepath.Join(cfg.RepoDir, "movies", "Delete noHL.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "real-tracker") {
		t.Errorf("published file names the real tracker:\n%s", data)
	}
	var top map[string]any
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "instanceId", "enabled", "notify", "dryRun", "freeSpaceSource", "createdAt"} {
		if _, ok := top[k]; ok {
			t.Errorf("published file has the subscriber-owned or server field %s", k)
		}
	}
}

func TestBackupKeepsEveryField(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	rule := liveRule("Delete noHL", 1)
	rule["fieldFromNewerQui"] = map[string]any{"nested": true}
	id := q.addRule(1, rule)

	dir, n, err := CreateBackup(context.Background(), cfg, q.client(), 1)
	if err != nil || n != 1 {
		t.Fatalf("backup: n=%d err=%v", n, err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	data, _ := os.ReadFile(files[0])
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := q.rule(1, id)
	for k, v := range want {
		gb, _ := json.Marshal(got[k])
		wb, _ := json.Marshal(v)
		if string(gb) != string(wb) {
			t.Errorf("%s = %s in backup, want %s", k, gb, wb)
		}
	}
	if ws := q.writes(); len(ws) != 0 {
		t.Errorf("backup wrote to Qui: %s", describeWrites(ws))
	}
}
