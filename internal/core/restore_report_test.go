package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A restore says which rules it could not write and why, not only
// how many.
func TestRestore_ReportsEachFailedRule(t *testing.T) {
	cfg := newBackupTestCfg(t)
	fq := newFakeQui(t)
	id := fq.addRule(1, liveRule("Delete noHL", 1))
	fq.addRule(1, liveRule("Second rule", 2))
	dir, _, err := CreateBackup(context.Background(), cfg, fq.client(), 1)
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Base(dir)
	// A damaged file in the snapshot, and an update Qui refuses.
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.json"), []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	fq.setFailPUT(id)

	res, err := RestoreBackup(context.Background(), cfg, fq.client(), 1, snap, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 3 || len(res.Errors) != 3 || res.Updated != 1 {
		t.Fatalf("result = %+v, want 3 failures listed and 1 updated", res)
	}
	got := map[string]string{}
	for _, e := range res.Errors {
		got[e.Rule] = e.Error
	}
	if msg, ok := got["Delete noHL"]; !ok || msg == "" {
		t.Errorf("refused update not named: %+v", res.Errors)
	}
	if msg, ok := got["broken.json"]; !ok || !strings.Contains(msg, "not a rule") {
		t.Errorf("damaged file not named: %+v", res.Errors)
	}
	if msg, ok := got["empty.json"]; !ok || strings.Contains(msg, "<nil>") {
		t.Errorf("empty file: %+v", res.Errors)
	}
}
