package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/prophetse7en/qui-sync/internal/core"
	"github.com/prophetse7en/qui-sync/internal/core/customize"
)

// "Keep my version" runs the capture handler. Afterwards the rule must
// stop showing as changed in Qui: the live rule becomes the baseline,
// whether it differs from the repo (a customization is stored) or
// matches it (any old customization is dropped).

const captureRepoPath = "movies/delete-nohl"

type captureFixture struct {
	s       *Server
	state   *core.ConsumerState
	cfg     *core.Config
	mu      sync.Mutex
	liveObj map[string]any
}

func repoRuleJSON(ratio float64) map[string]any {
	return map[string]any{
		"_slug":          "delete-nohl",
		"name":           "Delete noHL",
		"trackerPattern": "tracker_1",
		"trackerDomains": []any{"tracker.xyz"},
		"conditions":     map[string]any{"schemaVersion": "1", "ratio": ratio},
		"sortOrder":      3,
	}
}

func newCaptureFixture(t *testing.T) *captureFixture {
	t.Helper()
	fx := &captureFixture{}
	qui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/instances/1/automations" {
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
			return
		}
		fx.mu.Lock()
		defer fx.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]any{fx.liveObj})
	}))
	t.Cleanup(qui.Close)

	dir := t.TempDir()
	keyFile := filepath.Join(dir, "api-key")
	if err := os.WriteFile(keyFile, []byte("k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.cfg = &core.Config{
		Mode:    "consumer",
		Qui:     core.QuiConfig{URL: qui.URL, APIKeyFile: keyFile},
		RepoDir: filepath.Join(dir, "data", "repo"),
	}
	st, err := core.LoadConsumerState(fx.cfg.Paths().State)
	if err != nil {
		t.Fatal(err)
	}
	fx.state = st
	fx.s = &Server{cfg: fx.cfg, cfgPath: filepath.Join(dir, "config.yml"), consumerState: st}
	if err := st.AddSubscription("rules", "https://example.invalid/rules", "main", core.SubscriptionAuth{Mode: core.GitAuthPublic}, "", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRuleDecision("rules", captureRepoPath, 1, 7, "update_existing", nil); err != nil {
		t.Fatal(err)
	}
	st.SetRuleQuiHash("rules", captureRepoPath, "stale-baseline", nil)

	clone := core.SubscriptionCloneDir(fx.cfg.Paths().Sources, "rules")
	if err := os.MkdirAll(filepath.Join(clone, "movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(repoRuleJSON(2))
	if err := os.WriteFile(filepath.Join(clone, "movies", "Delete noHL.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *captureFixture) setLive(ratio float64) []byte {
	live := repoRuleJSON(ratio)
	delete(live, "_slug")
	live["id"] = 7
	live["instanceId"] = 1
	live["trackerPattern"] = "real"
	live["enabled"] = true
	fx.mu.Lock()
	fx.liveObj = live
	fx.mu.Unlock()
	raw, _ := json.Marshal(live)
	return raw
}

func (fx *captureFixture) capture(t *testing.T) customizeDiffSummary {
	t.Helper()
	body := `{"subscription":"rules","repo_path":"` + captureRepoPath + `","qui_instance_id":1,"qui_rule_id":7}`
	rec := doJSON(t, fx.s.handleCaptureCustomization, "POST", "/api/subscriptions/rules/rules/delete-nohl/capture", body,
		map[string]string{"sub": "rules", "slug": "delete-nohl"})
	if rec.Code != 200 {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body.String())
	}
	var out customizeDiffSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (fx *captureFixture) entry(t *testing.T) *core.SubRuleStateData {
	t.Helper()
	e := fx.state.SubscriptionSnapshot("rules").Rules[captureRepoPath]
	if e == nil {
		t.Fatal("rule entry gone")
	}
	return e
}

func TestKeepMyVersionStoresCustomizationAndBaseline(t *testing.T) {
	fx := newCaptureFixture(t)
	live := fx.setLive(9)

	if out := fx.capture(t); !out.HasChanges {
		t.Fatal("capture found no changes for ratio 9 against the repo's 2")
	}
	e := fx.entry(t)
	if want := core.ManagedRuleHash(live, core.PreservedFieldsFor(e)); e.QuiHash != want {
		t.Errorf("QuiHash = %q, want the live rule's hash", e.QuiHash)
	}
	if !e.Customizing {
		t.Error("Customizing not turned on")
	}
	if c, err := customize.LoadV2(fx.cfg.Paths().State, "rules", "delete-nohl"); err != nil || c == nil {
		t.Fatalf("customization not stored: %v", err)
	}
}

// The user set the rule in Qui back to the repo's values: keeping it
// means following the repo again, so the old customization goes.
func TestKeepMyVersionEqualToRepoDropsCustomization(t *testing.T) {
	fx := newCaptureFixture(t)
	fx.setLive(9)
	fx.capture(t) // stores a customization for ratio 9
	live := fx.setLive(2)

	if out := fx.capture(t); out.HasChanges {
		t.Fatal("capture reported changes for a rule equal to the repo")
	}
	e := fx.entry(t)
	if want := core.ManagedRuleHash(live, core.PreservedFieldsFor(e)); e.QuiHash != want {
		t.Errorf("QuiHash = %q, want the live rule's hash", e.QuiHash)
	}
	if c, err := customize.LoadV2(fx.cfg.Paths().State, "rules", "delete-nohl"); err != nil || c != nil {
		t.Errorf("old customization still stored (err %v): it would put ratio 9 back", err)
	}
}
