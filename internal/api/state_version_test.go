package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/prophetse7en/qui-sync/internal/core"
)

// A maintainer state file from a newer qui-sync stops the server at
// startup; a damaged one does not (Publish reports that one).
func TestNewServer_RefusesNewerMaintainerState(t *testing.T) {
	for _, tc := range []struct {
		body    string
		wantErr bool
	}{
		{`{"version": 99}`, true},
		{`{not json`, false},
		{`{"version": 1}`, false},
	} {
		cfg := &core.Config{Mode: "maintainer", RepoDir: filepath.Join(t.TempDir(), "data", "repo")}
		dir := cfg.Paths().State
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "maintainer.state.json"), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := NewServer(filepath.Join(t.TempDir(), "config.yml"), cfg, nil, "test")
		if got := errors.Is(err, core.ErrStateTooNew); got != tc.wantErr {
			t.Errorf("%s: err = %v, want ErrStateTooNew = %v", tc.body, err, tc.wantErr)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "maintainer.state.json")); string(got) != tc.body {
			t.Errorf("%s: file changed to %s", tc.body, got)
		}
	}
}

func TestNewServer_RefusesNewerConsumerState(t *testing.T) {
	cfg := &core.Config{Mode: "consumer", RepoDir: filepath.Join(t.TempDir(), "data", "repo")}
	dir := cfg.Paths().State
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"version": 99, "subscriptions": {}}`
	if err := os.WriteFile(filepath.Join(dir, "consumer.state.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewServer(filepath.Join(t.TempDir(), "config.yml"), cfg, nil, "test"); !errors.Is(err, core.ErrStateTooNew) {
		t.Fatalf("err = %v, want ErrStateTooNew", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "consumer.state.json")); string(got) != body {
		t.Fatalf("file changed to %s", got)
	}
}
