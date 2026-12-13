package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// adoptMovedToGlobal finds the state a Global rule had on the instance it
// was moved from, and carries it over. Qui keeps a rule's id when it
// moves it, so the same id in an instance's state is the same rule.
// Keeping the slug is what lets subscribers see a move instead of one
// rule gone and another one added. Returns true when it changed state.
//
// The priority set in qui-sync is left behind: it was a place among the
// instance's rules, and the Global rules have an order of their own.
//
// claimed holds files that live rules write this run. When the old file
// now belongs to another rule, or is gone, there is nothing to move: the
// rule is published as a new file under its old slug.
func adoptMovedToGlobal(cfg *Config, state *MaintainerState, r Automation, claimed map[string]string) bool {
	if _, ok := state.Lookup(GlobalID, r.ID); ok {
		return false
	}
	for _, inst := range cfg.ExportInstances {
		if state.IsInstanceExcluded(inst.QuiInstanceID) {
			continue
		}
		old, ok := state.Lookup(inst.QuiInstanceID, r.ID)
		if !ok {
			continue
		}
		slug := old.Slug
		if taken := state.AllSlugsInInstance(GlobalID); slug == "" || taken[slug] {
			slug = UniqueSlug(r.Name, taken)
		}
		cat := old.Category
		if cat == "" {
			cat = inst.Category
		}
		file := filepath.Join(cfg.Paths().Repo, cat, RuleFilename(old.LastName)+".json")
		_, owned := claimed[file]
		if _, err := os.Stat(file); err != nil || owned {
			cat = GlobalCategory
		}
		state.Assign(GlobalID, r.ID, slug, old.LastName, cat)
		if cat != GlobalCategory {
			state.SetPublishedHash(GlobalID, r.ID, old.PublishedHash)
		}
		state.ClearSortOrderOverride(inst.QuiInstanceID, r.ID)
		state.Forget(inst.QuiInstanceID, r.ID)
		return true
	}
	return false
}

// CheckGlobalFolderFree reports rule files in the Global folder that are
// not shared as Global rules, left from an instance that once used it.
// Marking that folder would turn them into Global rules for everyone who
// subscribes.
func CheckGlobalFolderFree(repoDir string) error {
	dir := filepath.Join(repoDir, GlobalCategory)
	if isGlobalFolder(dir) {
		return nil
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(files) > 0 {
		return fmt.Errorf("the repository already has a folder %q with %d rule file(s) that are not Global rules. Move or delete them first", GlobalCategory, len(files))
	}
	return nil
}

// writeGlobalMarker marks the Global folder for subscribers. Without
// rules there is no folder and nothing to mark.
func writeGlobalMarker(repoDir string) error {
	dir := filepath.Join(repoDir, GlobalCategory)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil
	}
	if isGlobalFolder(dir) {
		return nil
	}
	if err := os.WriteFile(filepath.Join(dir, GlobalMarkerFile), []byte(globalMarkerText), 0o644); err != nil {
		return fmt.Errorf("mark the Global folder: %w", err)
	}
	return nil
}

// hasInstanceCondition reports whether a Global rule has a condition on
// which instance it runs on, anywhere in it.
func hasInstanceCondition(raw json.RawMessage) bool {
	var rule map[string]any
	if err := json.Unmarshal(raw, &rule); err != nil {
		return false
	}
	delete(rule, "instanceSelection")
	var find func(v any) bool
	find = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			if v["field"] == "INSTANCE" {
				return true
			}
			for _, child := range v {
				if find(child) {
					return true
				}
			}
		case []any:
			for _, child := range v {
				if find(child) {
					return true
				}
			}
		}
		return false
	}
	return find(rule)
}

// limitedNotices lists the Global rules this run publishes that run on
// only some of the user's instances.
func limitedNotices(diff *ExportDiff, rules []Automation) []ExportNotice {
	written := map[int]bool{}
	for _, list := range [][]DiffEntry{diff.Added, diff.Updated, diff.Renamed, diff.Moved} {
		for _, e := range list {
			if e.InstanceID == GlobalID {
				written[e.QuiID] = true
			}
		}
	}
	var out []ExportNotice
	for _, r := range rules {
		var rule struct {
			Selection struct {
				Mode string `json:"mode"`
			} `json:"instanceSelection"`
		}
		if !written[r.ID] || json.Unmarshal(r.Raw, &rule) != nil {
			continue
		}
		if m := rule.Selection.Mode; m != "" && m != "all" {
			out = append(out, ExportNotice{QuiID: r.ID, Name: r.Name, Kind: NoticeLimited})
		}
	}
	return out
}
