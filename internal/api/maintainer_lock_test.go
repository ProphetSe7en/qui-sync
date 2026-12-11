package api

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prophetse7en/qui-sync/internal/core"
)

func newMaintainerServer(t *testing.T) (*Server, *core.Config) {
	t.Helper()
	cfg := &core.Config{
		Mode:            "maintainer",
		RepoDir:         filepath.Join(t.TempDir(), "data", "repo"),
		ExportInstances: []core.ExportInstance{{QuiInstanceID: 1, Category: "movies"}},
	}
	s, err := NewServer(filepath.Join(t.TempDir(), "config.yml"), cfg, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	return s, cfg
}

// A setting saved while an export or Take holds the repository waits
// for it, so the export's own save cannot wipe it out.
func TestMaintainerSettingsWaitForRepoLock(t *testing.T) {
	s, cfg := newMaintainerServer(t)
	unlock := core.LockRepo(cfg)
	done := make(chan int)
	go func() {
		w := httptest.NewRecorder()
		s.handleSetExclude(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"instance_id":1,"rule_id":7,"excluded":true}`)))
		done <- w.Code
	}()
	select {
	case <-done:
		t.Fatal("setting saved while the repository was locked")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if code := <-done; code != 200 {
		t.Fatalf("status %d", code)
	}
	state, err := core.LoadMaintainerState(cfg.Paths().State)
	if err != nil || !state.IsExcluded(1, 7) {
		t.Fatalf("exclude not saved: %v", err)
	}
}

// Renaming a category moves the folder export writes the rules into.
func TestRenameCategoryMovesRuleFolder(t *testing.T) {
	s, cfg := newMaintainerServer(t)
	old := filepath.Join(cfg.RepoDir, "movies")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "A.json"), []byte(`{"name":"A"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"category":"films"}`))
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	s.handleRenameCategory(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoDir, "films", "A.json")); err != nil {
		t.Fatalf("rule not in the new folder: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old folder still there")
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@local", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@local")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The category move is committed, with its archive folder, so it
// reaches the remote on the next push.
func TestRenameCategoryCommitsMove(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	s, cfg := newMaintainerServer(t)
	for _, p := range []string{"movies/A.json", "archive/movies/B.json"} {
		full := filepath.Join(cfg.RepoDir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, cfg.RepoDir, "init", "-q", "-b", "main")
	gitIn(t, cfg.RepoDir, "add", "-A")
	gitIn(t, cfg.RepoDir, "commit", "-q", "-m", "base")

	req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"category":"films"}`))
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	s.handleRenameCategory(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if st := gitIn(t, cfg.RepoDir, "status", "--porcelain"); st != "" {
		t.Fatalf("move not committed:\n%s", st)
	}
	if files := gitIn(t, cfg.RepoDir, "ls-files"); files != "archive/films/B.json\nfilms/A.json" {
		t.Fatalf("tracked files:\n%s", files)
	}
}
