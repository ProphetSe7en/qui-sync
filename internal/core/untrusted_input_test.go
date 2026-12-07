package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A subscribed repo is third-party content. A symlinked .json inside it
// must not be read, or the repo could pull any container file (such as
// the config directory) into a rule payload.
func TestRepoWalkersSkipSymlinkedRuleFiles(t *testing.T) {
	repo := t.TempDir()
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "secret.json")
	if err := os.WriteFile(secret, []byte(`{"name":"Leaked secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cat := filepath.Join(repo, "movies")
	if err := os.MkdirAll(cat, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cat, "Real rule.json"), []byte(`{"name":"Real rule"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(cat, "Linked rule.json")); err != nil {
		t.Skipf("symlinks not supported here: %v", err)
	}

	rules, err := listRepoRules(repo)
	if err != nil {
		t.Fatalf("listRepoRules: %v", err)
	}
	if len(rules) != 1 || rules[0].Name != "Real rule" {
		t.Fatalf("listRepoRules returned %+v, want only the regular file", rules)
	}

	local, err := walkLocalRules(repo)
	if err != nil {
		t.Fatalf("walkLocalRules: %v", err)
	}
	if len(local) != 1 || !strings.HasSuffix(local[0].relPath, "Real rule.json") {
		t.Fatalf("walkLocalRules returned %+v, want only the regular file", local)
	}
}

// Go keeps X-API-Key on redirects, including to another host, so the
// Qui client must refuse to follow one off its own host.
func TestQuiClientRefusesCrossHostRedirect(t *testing.T) {
	var leakedKey string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedKey = r.Header.Get("X-API-Key")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer other.Close()
	qui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer qui.Close()

	_, err := NewQuiClient(qui.URL, "test-key").ListInstances(context.Background())
	if err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("want cross-host redirect error, got %v", err)
	}
	if leakedKey != "" {
		t.Fatalf("API key reached the other host: %q", leakedKey)
	}
}

func TestQuiClientFollowsSameHostRedirect(t *testing.T) {
	var gotKey string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/moved") {
			http.Redirect(w, r, srv.URL+"/moved"+r.URL.Path, http.StatusMovedPermanently)
			return
		}
		gotKey = r.Header.Get("X-API-Key")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	if _, err := NewQuiClient(srv.URL, "test-key").ListInstances(context.Background()); err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
	if gotKey != "test-key" {
		t.Fatalf("API key not sent after same-host redirect: %q", gotKey)
	}
}
