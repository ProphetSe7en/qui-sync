package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prophetse7en/qui-sync/internal/core"
)

// A restore reaches the Global rules only when the request says so. An
// instance id can never stand in for them.
func TestRestoreRequestForGlobalRules(t *testing.T) {
	s, _ := newMaintainerServer(t)
	for _, body := range []string{
		`{"instance_id":-1,"timestamp":"x","target_instance_id":-1}`,
		`{"timestamp":"x"}`,
		`{"global":true,"timestamp":"x","target_instance_id":1}`,
		`{"global":true,"timestamp":"x","instance_id":1}`,
		`{"global":true}`,
	} {
		w := httptest.NewRecorder()
		s.handleRestoreBackup(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "are required") {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", "-1")
	if s.handleCreateBackup(w, r); w.Code != http.StatusBadRequest {
		t.Errorf("backup of id -1: %d", w.Code)
	}
}

func TestListBackupsIncludesGlobal(t *testing.T) {
	s, cfg := newMaintainerServer(t)
	for _, id := range []int{1, core.GlobalBackupID} {
		if err := os.MkdirAll(filepath.Join(core.InstanceBackupDir(cfg, id), "2026-01-02_03-04-05"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	s.handleListBackups(w, httptest.NewRequest("GET", "/", nil))
	var got map[string][]backupSummary
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got["1"]) != 1 || len(got["global"]) != 1 || got["global"][0].ID != "global/2026-01-02_03-04-05" {
		t.Errorf("backups: %s", w.Body)
	}
}
