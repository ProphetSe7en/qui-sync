package core

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// renameRepoFile moves the published rule to another file in the
// repository, optionally with another name inside.
func renameRepoFile(t *testing.T, cfg *Config, file, name string) {
	t.Helper()
	data := readRepoFile(t, cfg, incomingRulePath)
	if name != "" {
		data = strings.Replace(data, `"name": "Delete noHL"`, `"name": "`+name+`"`, 1)
	}
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, "movies", file), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.RepoDir, incomingRulePath)); err != nil {
		t.Fatal(err)
	}
}

// "Publish mine" on a rule renamed in the repository replaces the rename:
// the rule is published once, under the name it has in Qui.
func TestPublishMineReplacesRenameInRepo(t *testing.T) {
	for _, tc := range []struct{ file, name string }{
		{"Delete unlinked.json", "Delete unlinked"}, // renamed, name too
		{"delete-nohl.json", ""},                    // only the file name
	} {
		q, cfg := newMaintainerFixture(t)
		id := q.addRule(1, liveRule("Delete noHL", 1))
		mustExport(t, cfg, q, ExportOptions{})
		renameRepoFile(t, cfg, tc.file, tc.name)

		d := mustExport(t, cfg, q, ExportOptions{Overwrite: map[string]bool{ruleKey(1, id): true}})
		if len(d.Incoming) != 0 || len(d.Updated) != 1 {
			t.Fatalf("%s: diff = %+v, want one update replacing the rename", tc.file, d)
		}
		if _, err := os.Stat(filepath.Join(cfg.RepoDir, "movies", tc.file)); !os.IsNotExist(err) {
			t.Fatalf("%s: renamed file left in the repository", tc.file)
		}
		if _, err := os.Stat(filepath.Join(cfg.RepoDir, incomingRulePath)); err != nil {
			t.Fatalf("%s: rule not written back: %v", tc.file, err)
		}
		if d := mustExport(t, cfg, q, ExportOptions{DryRun: true}); !d.Empty() || len(d.Incoming) != 0 {
			t.Fatalf("%s: next preview = %+v, want nothing", tc.file, d)
		}
	}
}

// Take leaves the maintainer's own settings (on/off, dry run, notify)
// as they are in Qui, whatever the file says.
func TestTakeKeepsMaintainerSettings(t *testing.T) {
	q, cfg := newMaintainerFixture(t)
	id := q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	var obj map[string]any
	if err := json.Unmarshal([]byte(readRepoFile(t, cfg, incomingRulePath)), &obj); err != nil {
		t.Fatal(err)
	}
	obj["enabled"], obj["dryRun"], obj["notify"] = false, true, false
	data, _ := json.MarshalIndent(obj, "", "  ")
	if err := os.WriteFile(filepath.Join(cfg.RepoDir, incomingRulePath), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := TakeIncoming(context.Background(), cfg, q.client(),
		[]TakeItem{{InstanceID: 1, QuiID: id, File: "Delete noHL.json"}}); err != nil {
		t.Fatal(err)
	}
	live := q.rule(1, id)
	if live["enabled"] != true || live["notify"] != true || live["dryRun"] == true {
		t.Fatalf("maintainer settings changed by Take: enabled=%v notify=%v dryRun=%v",
			live["enabled"], live["notify"], live["dryRun"])
	}
}

func gitDated(t *testing.T, dir, author, authorDate, commitDate string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME="+author, "GIT_AUTHOR_EMAIL="+author+"@local",
		"GIT_COMMITTER_NAME="+author, "GIT_COMMITTER_EMAIL="+author+"@local",
		"GIT_AUTHOR_DATE="+authorDate, "GIT_COMMITTER_DATE="+commitDate,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// After a reset to the remote, a qui-sync commit that a push rebased
// over someone else's change to the same file is not taken as what
// qui-sync published: that file holds both changes.
func TestGitBaselineSkipsRebasedCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "r.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitDated(t, dir, "qui-sync", "@1000 +0000", "@1000 +0000", "init", "-q", "-b", "main")
	write(`{"a":1,"b":1}`)
	gitDated(t, dir, "qui-sync", "@1000 +0000", "@1000 +0000", "add", "-A")
	gitDated(t, dir, "qui-sync", "@1000 +0000", "@1000 +0000", "commit", "-q", "-m", "base")
	// Merged on GitHub before qui-sync's commit, which was made on the
	// old base and rebased onto the pull request when its push failed.
	write(`{"a":1,"b":2}`)
	gitDated(t, dir, "contributor", "@1500 +0000", "@1500 +0000", "commit", "-q", "-am", "pr")
	write(`{"a":5,"b":2}`)
	gitDated(t, dir, "qui-sync", "@2000 +0000", "@2060 +0000", "commit", "-q", "-am", "rebased export")
	if h, err := gitPublishedHash(context.Background(), dir, "r.json"); err != nil || h != rebasedBaseline {
		t.Fatalf("hash = %q, %v; want the rebased marker", h, err)
	}

	// Rebased over changes to other files only: the file is qui-sync's.
	if err := os.WriteFile(filepath.Join(dir, "other.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	gitDated(t, dir, "contributor", "@2500 +0000", "@2500 +0000", "add", "-A")
	gitDated(t, dir, "contributor", "@2500 +0000", "@2500 +0000", "commit", "-q", "-m", "other pr")
	write(`{"a":7,"b":2}`)
	gitDated(t, dir, "qui-sync", "@2600 +0000", "@2700 +0000", "commit", "-q", "-am", "rebased, no overlap")
	if h, err := gitPublishedHash(context.Background(), dir, "r.json"); err != nil || h != ruleContentHash([]byte(`{"a":7,"b":2}`)) {
		t.Fatalf("hash = %q, %v; want the rebased file when nobody else touched it", h, err)
	}

	// A later qui-sync commit made on top is a fine baseline again.
	write(`{"a":6,"b":2}`)
	gitDated(t, dir, "qui-sync", "@4000 +0000", "@4000 +0000", "commit", "-q", "-am", "export")
	if h, err := gitPublishedHash(context.Background(), dir, "r.json"); err != nil || h != ruleContentHash([]byte(`{"a":6,"b":2}`)) {
		t.Fatalf("hash = %q, %v; want the newest commit's file", h, err)
	}
}

// A file deleted on GitHub whose last qui-sync commit was rebased is
// still reported as deleted there, not published again as a new rule.
func TestRebasedThenDeletedInRepoIsReported(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	q, cfg := newMaintainerFixture(t)
	q.addRule(1, liveRule("Delete noHL", 1))
	mustExport(t, cfg, q, ExportOptions{})
	repo := cfg.RepoDir
	gitDated(t, repo, "qui-sync", "@1000 +0000", "@1000 +0000", "init", "-q", "-b", "main")
	gitDated(t, repo, "qui-sync", "@1000 +0000", "@1000 +0000", "add", "-A")
	gitDated(t, repo, "qui-sync", "@1000 +0000", "@1000 +0000", "commit", "-q", "-m", "export")
	editRepoFile(t, cfg, incomingRulePath, `"ratio": 1`, `"ratio": 5`)
	gitDated(t, repo, "contributor", "@1500 +0000", "@1500 +0000", "commit", "-q", "-am", "pr")
	editRepoFile(t, cfg, incomingRulePath, `"sortOrder": 5`, `"sortOrder": 6`)
	gitDated(t, repo, "qui-sync", "@2000 +0000", "@2100 +0000", "commit", "-q", "-am", "rebased export")
	if err := os.Remove(filepath.Join(repo, incomingRulePath)); err != nil {
		t.Fatal(err)
	}
	gitDated(t, repo, "contributor", "@3000 +0000", "@3000 +0000", "commit", "-q", "-am", "delete")
	dropPublishedHashes(t, cfg)

	d := mustExport(t, cfg, q, ExportOptions{DryRun: true})
	if len(d.Added) != 0 || len(d.Incoming) != 1 || !d.Incoming[0].DeletedInRepo {
		t.Fatalf("diff = %+v, want the deletion reported", d)
	}
}
