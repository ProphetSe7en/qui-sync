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

// newSecretTestServer builds a Server on temp dirs with a saved Qui URL
// and key file, and one token-auth subscription with a stored token.
func newSecretTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config", "config.yml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "config", "api-key")
	if err := os.WriteFile(keyFile, []byte("saved-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &core.Config{
		Mode:    "consumer",
		Qui:     core.QuiConfig{URL: "http://qui.lan:7476", APIKeyFile: keyFile},
		RepoDir: filepath.Join(dir, "data", "repo"),
	}
	if err := core.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	state, err := core.LoadConsumerState(cfg.Paths().State)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: cfg, cfgPath: cfgPath, consumerState: state}

	tokDir := s.gitKeyDir("rules")
	if err := os.MkdirAll(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokFile := filepath.Join(tokDir, "token")
	if err := os.WriteFile(tokFile, []byte("saved-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := core.SubscriptionAuth{Mode: core.GitAuthToken, TokenFile: tokFile}
	if err := state.AddSubscription("rules", "https://github.com/owner/rules", "main", auth, "", 1); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func doJSON(t *testing.T, h http.HandlerFunc, method, path, body string, pathValues map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range pathValues {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestUpdateQuiConfigKeepsKeyOnlyForSameURL(t *testing.T) {
	s, _ := newSecretTestServer(t)

	rec := doJSON(t, s.handleUpdateQuiConfig, "PUT", "/api/config/qui", `{"url":"http://other.example:7476"}`, nil)
	if rec.Code != 400 {
		t.Fatalf("new URL with blank key: got %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if got := s.getConfig().Qui.URL; got != "http://qui.lan:7476" {
		t.Fatalf("URL changed despite refusal: %q", got)
	}

	rec = doJSON(t, s.handleUpdateQuiConfig, "PUT", "/api/config/qui", `{"url":"http://qui.lan:7476/","browser_url":"https://qui.example"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("same URL with blank key: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, s.handleUpdateQuiConfig, "PUT", "/api/config/qui", `{"url":"http://new.lan:7476","api_key":"new-key"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("new URL with new key: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestTestQuiConfigKeepsKeyOnlyForSameURL(t *testing.T) {
	s, _ := newSecretTestServer(t)
	var gotKey string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-API-Key")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer other.Close()

	rec := doJSON(t, s.handleTestQuiConfig, "POST", "/api/config/qui/test", `{"url":"`+other.URL+`"}`, nil)
	if rec.Code != 400 {
		t.Fatalf("other URL with blank key: got %d, want 400", rec.Code)
	}
	if gotKey != "" {
		t.Fatalf("saved key reached the other URL: %q", gotKey)
	}
}

func TestUpdateSubscriptionKeepsTokenOnlyForSameURL(t *testing.T) {
	s, _ := newSecretTestServer(t)
	pv := map[string]string{"slug": "rules"}

	rec := doJSON(t, s.handleUpdateSubscription, "PUT", "/api/subscriptions/rules",
		`{"url":"https://evil.example/owner/rules","auth_mode":"token"}`, pv)
	if rec.Code != 400 {
		t.Fatalf("new URL with blank token: got %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if got := s.getConsumerState().SubscriptionSnapshot("rules").URL; got != "https://github.com/owner/rules" {
		t.Fatalf("URL changed despite refusal: %q", got)
	}

	rec = doJSON(t, s.handleUpdateSubscription, "PUT", "/api/subscriptions/rules",
		`{"url":"https://github.com/owner/rules","auth_mode":"token","target_category":"movies"}`, pv)
	if rec.Code != 200 {
		t.Fatalf("same URL with blank token: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestProbeSubscriptionKeepsTokenOnlyForSameURL(t *testing.T) {
	s, _ := newSecretTestServer(t)
	rec := doJSON(t, s.handleProbeSubscription, "POST", "/api/subscriptions/probe",
		`{"slug":"rules","url":"https://evil.example/owner/rules","auth_mode":"token"}`, nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "token again") {
		t.Fatalf("probe of other URL with stored token: got %d %s, want 400", rec.Code, rec.Body.String())
	}
}
