package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prophetse7en/qui-sync/internal/core"
)

func TestShareGlobalRules(t *testing.T) {
	s, cfg := newMaintainerServer(t)
	status := 0
	qui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			http.Error(w, "no", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer qui.Close()
	cfg.Qui = core.QuiConfig{URL: qui.URL, APIKey: "k"}
	share := func(on string) (int, string) {
		w := httptest.NewRecorder()
		s.handleShareGlobalRules(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"enabled":`+on+`}`)))
		return w.Code, w.Body.String()
	}

	for code, want := range map[int]string{404: "1.38", 403: "not limited to certain instances"} {
		status = code
		if got, body := share("true"); got != 502 || !strings.Contains(body, want) {
			t.Errorf("Qui answers %d: %d %s", code, got, body)
		}
	}
	status = 0

	// Files of an instance that once used the folder must not become
	// Global rules.
	dir := filepath.Join(cfg.Paths().Repo, "global")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Old.json"), []byte(`{"name":"Old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, body := share("true"); got != 409 {
		t.Errorf("folder in use: %d %s", got, body)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	if got, body := share("true"); got != 200 || !s.getConfig().ShareGlobalRules {
		t.Fatalf("turn on: %d %s", got, body)
	}
	saved, err := core.LoadConfig(s.cfgPath)
	if err != nil || !saved.ShareGlobalRules || len(saved.ExportInstances) != 1 {
		t.Errorf("saved config: %+v %v", saved, err)
	}
	if got, _ := share("false"); got != 200 || s.getConfig().ShareGlobalRules {
		t.Error("turn off")
	}
}

// No instance can take the folder name Global rules are shared in.
func TestGlobalFolderNameIsKept(t *testing.T) {
	s, _ := newMaintainerServer(t)
	w := httptest.NewRecorder()
	s.handleAddInstance(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"qui_instance_id":2,"category":"global"}`)))
	if w.Code != 409 {
		t.Errorf("add: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"category":"global"}`))
	r.SetPathValue("id", "1")
	if s.handleRenameCategory(w, r); w.Code != 409 {
		t.Errorf("rename: %d %s", w.Code, w.Body)
	}
}

// A plan and an apply are always for an instance. Which of its rules are
// Global is worked out per rule.
func TestPlanAndApplyNeedAnInstance(t *testing.T) {
	s, _ := newMaintainerServer(t)
	for name, h := range map[string]http.HandlerFunc{"plan": s.handlePlanSubscription, "apply": s.handleApplySubscription} {
		// -1 (Global) is valid for a subscription of Global rules alone.
		for _, body := range []string{`{"qui_instance_id":-2}`, `{}`} {
			w := httptest.NewRecorder()
			if h(w, httptest.NewRequest("POST", "/", strings.NewReader(body))); w.Code != 400 {
				t.Errorf("%s %s: %d", name, body, w.Code)
			}
		}
	}
}
