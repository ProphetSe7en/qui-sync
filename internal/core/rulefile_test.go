package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeRepoFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ruleJSON is a published rule, with the keys Qui does not want.
func ruleJSON(name string, order int, value, extra string) string {
	n, _ := json.Marshal(name)
	o, _ := json.Marshal(order)
	return `{"_slug":"x","name":` + string(n) + `,"trackerPattern":"tracker_1","trackerDomains":null,` +
		`"conditions":{"schemaVersion":"1","tag":{"enabled":true,"tags":["` + value + `"]},"tags":[{"enabled":true,"tags":["` + value + `"]}]` + extra + `},` +
		`"sortOrder":` + string(o) + `}`
}

func TestBuildRuleFile(t *testing.T) {
	dir := t.TempDir()
	toInstance := `,"exportToInstance":{"enabled":true,"targetInstanceId":2}`
	writeRepoFiles(t, dir, map[string]string{
		"movies/B.json":              ruleJSON("B", 2, "b", ""),
		"tv/B.json":                  strings.Replace(ruleJSON("B", 9, "b", ""), `"sortOrder"`, `"intervalSeconds":900,"sortOrder"`, 1),
		"movies/A.json":              ruleJSON("A", 3, "a", ""),
		"tv/A.json":                  ruleJSON("A", 1, "a", ""),
		"movies/Tier.json":           ruleJSON("Tier", 4, "m", ""),
		"tv/Tier.json":               ruleJSON("Tier", 4, "t", ""),
		"movies/Export.json":         ruleJSON("Export", 5, "e", toInstance),
		"tv/Export.json":             ruleJSON("Export", 5, "e", toInstance),
		"movies/noHL.json":           ruleJSON("noHL", 6, "n", ""),
		"tv/noHL.json":               ruleJSON("noHL", 6, "n", ""),
		"tv/Season.json":             ruleJSON("Season", 2, "s", ""),
		"global/noHL.json":           ruleJSON("noHL", 7, "n", ""),
		"global/" + GlobalMarkerFile: "x",
		"archive/movies/Old.json":    ruleJSON("Old", 1, "o", ""),
		RuleFileName:                 `{"quiWorkflows":1}`,
	})
	f, err := BuildRuleFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// noHL is Global already, so the folders' own copies stay theirs.
	if want := []string{"A", "B", "noHL"}; !reflect.DeepEqual(f.Global, want) {
		t.Errorf("global = %v, want %v", f.Global, want)
	}
	want := []RuleFilePart{
		{Name: "movies", Rules: []string{"Tier", "Export", "noHL"}, Differs: []string{"Tier", "Export", "noHL"}},
		{Name: "tv", Rules: []string{"Season", "Tier", "Export", "noHL"}, Differs: []string{"Tier", "Export", "noHL"}},
	}
	if !reflect.DeepEqual(f.Parts, want) {
		t.Errorf("parts = %+v", f.Parts)
	}
	for _, key := range []string{"_slug", "sortOrder", "trackerDomains", `"tag"`, "intervalSeconds", "Old"} {
		if strings.Contains(string(f.Data), key) {
			t.Errorf("the file has %s:\n%s", key, f.Data)
		}
	}
	var got struct {
		Version   int `json:"quiWorkflows"`
		Global    []map[string]any
		Instances []struct {
			Name      string
			Workflows []map[string]any
		}
	}
	if err := json.Unmarshal(f.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || len(got.Global) != 3 || len(got.Instances) != 2 || got.Global[0]["trackerPattern"] != "tracker_1" {
		t.Errorf("file = %+v", got)
	}
}

func TestBuildRuleFileSingleFolder(t *testing.T) {
	dir := t.TempDir()
	if _, err := BuildRuleFile(dir, nil); err == nil {
		t.Error("an empty repository gave a file")
	}
	writeRepoFiles(t, dir, map[string]string{"movies/A.json": ruleJSON("A", 1, "a", "")})
	f, err := BuildRuleFile(dir, nil)
	if err != nil || len(f.Global) != 0 || len(f.Parts) != 1 || f.Parts[0].Differs != nil {
		t.Fatalf("%+v, %v", f, err)
	}
	if !strings.Contains(string(f.Data), `"global": []`) {
		t.Errorf("file = %s", f.Data)
	}
}

func TestWithoutOldTag(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1,"tag":{"x":1},"tags":[{"x":1}],"b":2}`: `{"a":1,"tags":[{"x":1}],"b":2}`,
		`{"tag":{"x":1}}`:                 `{"tags":[{"x":1}]}`,
		`{"tags":[],"tag":{"x":1},"b":2}`: `{"tags":[{"x":1}],"b":2}`,
		`{"tag":null,"b":2}`:              `{"b":2}`,
		`{"b":2}`:                         `{"b":2}`,
	} {
		got, err := withoutOldTag(json.RawMessage(in))
		if err != nil || string(got) != want {
			t.Errorf("%s -> %s, %v, want %s", in, got, err, want)
		}
	}
}

// The Rule file is committed alone, and other changes in the repository
// are left as they are.
func TestSetRuleFile(t *testing.T) {
	ctx := context.Background()
	cfg := &Config{RepoDir: filepath.Join(t.TempDir(), "repo")}
	repo := cfg.Paths().Repo
	writeRepoFiles(t, repo, map[string]string{"movies/A.json": ruleJSON("A", 1, "a", "")})
	git := func(args ...string) string {
		t.Helper()
		out, err := runGit(ctx, repo, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-q")
	if err := GitCommitExport(ctx, repo, "first"); err != nil {
		t.Fatal(err)
	}
	// Someone made the file by hand, and has a note that is not committed.
	writeRepoFiles(t, repo, map[string]string{RuleFileName: "by hand", "notes.txt": "mine"})
	if err := SetRuleFile(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	if got := git("show", "--name-only", "--format=%s", "HEAD"); got != "qui-sync: update "+RuleFileName+"\n\n"+RuleFileName {
		t.Errorf("commit = %q", got)
	}
	if got := git("status", "--porcelain"); got != "?? notes.txt" {
		t.Errorf("status = %q", got)
	}
	if files, _ := filepath.Glob(filepath.Join(cfg.Paths().Backups, "qui-workflows-*.json")); len(files) != 1 {
		t.Errorf("backups = %v", files)
	}
	head := git("rev-parse", "HEAD")
	if err := SetRuleFile(ctx, cfg, true); err != nil || git("rev-parse", "HEAD") != head {
		t.Errorf("an up-to-date file was committed again: %v", err)
	}
	built, _ := BuildRuleFile(repo, nil)
	if exists, current := RuleFileState(repo, built); !exists || !current {
		t.Error("the file is not up to date")
	}
	if err := SetRuleFile(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, RuleFileName)); !os.IsNotExist(err) || git("status", "--porcelain") != "?? notes.txt" {
		t.Errorf("after turning it off: %v, %q", err, git("status", "--porcelain"))
	}
}

// An excluded instance, and a file that is not a valid rule, are left out
// without stopping the rest.
func TestBuildRuleFileLeavesOut(t *testing.T) {
	dir := t.TempDir()
	writeRepoFiles(t, dir, map[string]string{
		"movies/A.json":        ruleJSON("A", 1, "a", ""),
		"tv/A.json":            ruleJSON("A", 1, "a", ""),
		"music/Secret.json":    ruleJSON("Secret", 1, "s", ""),
		"tv/Odd.json":          strings.Replace(ruleJSON("Odd", 2, "o", ""), `"sortOrder"`, `"intervalSeconds":"900","sortOrder"`, 1),
		"scripts/package.json": `{"name":"a script"}`,
	})
	f, err := BuildRuleFile(dir, map[string]bool{"music": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Global) != 1 || len(f.Parts) != 0 || len(f.Skipped) != 1 || strings.Contains(string(f.Data), "Secret") {
		t.Errorf("%+v\n%s", f, f.Data)
	}
}

// With nothing left to share, the old file must not stay behind.
func TestWriteRuleFileRemovesOldFile(t *testing.T) {
	dir := t.TempDir()
	writeRepoFiles(t, dir, map[string]string{RuleFileName: "old rules"})
	if err := writeRuleFile(dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, RuleFileName)); !os.IsNotExist(err) {
		t.Error("the old file is still there")
	}
}

func TestSetRuleFileUndoneWhenCommitFails(t *testing.T) {
	ctx := context.Background()
	cfg := &Config{RepoDir: filepath.Join(t.TempDir(), "repo")}
	repo := cfg.Paths().Repo
	writeRepoFiles(t, repo, map[string]string{"movies/A.json": ruleJSON("A", 1, "a", "")})
	if _, err := runGit(ctx, repo, nil, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := GitCommitExport(ctx, repo, "first"); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(repo, ".git", "index.lock")
	writeRepoFiles(t, repo, map[string]string{".git/index.lock": ""})
	if err := SetRuleFile(ctx, cfg, true); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(filepath.Join(repo, RuleFileName)); !os.IsNotExist(err) {
		t.Error("the file was left in the repository")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := SetRuleFile(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
}
