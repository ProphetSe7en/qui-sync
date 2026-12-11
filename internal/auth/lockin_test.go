package auth

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// Docker's HEALTHCHECK curls /api/health without credentials. If that path
// ever needs a login, every install turns unhealthy, so it must stay public
// in every auth mode, even with "every request needs auth" and a client
// from outside the trusted networks.
func TestHealthEndpointStaysPublic(t *testing.T) {
	for _, mode := range []AuthMode{ModeForms, ModeBasic} {
		cfg := testConfig(t)
		cfg.Mode = mode
		cfg.Requirement = RequireAll
		s := NewStore(cfg)
		if err := s.Setup("admin", "Password12"); err != nil {
			t.Fatal(err)
		}
		h := s.Middleware(okHandler())
		req := httptest.NewRequest("GET", "/api/health", nil)
		req.RemoteAddr = "203.0.113.40:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("mode %s: /api/health code %d, want 200 without credentials", mode, w.Code)
		}
	}
}

// A browser session must survive a container restart: a new Store reading
// the same files accepts the old session id.
func TestSessionSurvivesRestart(t *testing.T) {
	cfg := testConfig(t)
	cfg.SessionsFilePath = filepath.Join(t.TempDir(), "sessions.json")
	s := NewStore(cfg)
	if err := s.Setup("admin", "Password12"); err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	// The write to disk happens in the background; wait for it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		restarted := NewStore(cfg)
		if _, err := restarted.Load(); err != nil {
			t.Fatal(err)
		}
		if restarted.ValidateSession(id) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("session not valid after restart")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
