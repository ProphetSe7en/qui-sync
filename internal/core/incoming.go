package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Changes that reach the share repository without going through the
// maintainer's Qui, typically a merged pull request pulled into the
// working copy. Export must not write the Qui version over them, since
// that would quietly undo the contribution on the next publish. They are
// reported as incoming instead, and the maintainer either takes them
// into Qui or publishes their own version over them on purpose.

// ruleContentHash hashes a rule file by content, so whitespace and key
// order do not count as a change. _description is left out: it lives
// only in the repository and export carries it over, so a description
// edited there is never a change Qui could take or undo. Unparseable
// input is hashed as bytes.
func ruleContentHash(data []byte) string {
	var v any
	if err := json.Unmarshal(data, &v); err == nil {
		if obj, ok := v.(map[string]any); ok {
			delete(obj, "_description")
		}
		if canon, err := json.Marshal(v); err == nil {
			data = canon
		}
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// qui-sync commits as this identity (GitCommitExport), so the newest
// commit by it that touched a file holds what qui-sync last published
// there.
const quiSyncCommitAuthor = "qui-sync@local"

// errNoGitBaseline means git could not be asked at all: the repository
// is not a git repository, or git failed. Callers fall back to treating
// the difference as a change in Qui, which is how export behaved before
// incoming changes were detected.
var errNoGitBaseline = errors.New("no git history to compare with")

// gitPublishedHash returns the content hash of relPath as of the newest
// commit qui-sync made that touched it, or "" when qui-sync never
// committed that file, or rebasedBaseline when that commit's file holds
// someone else's change too. Used for rules whose state predates
// PublishedHash, and after a reset to the remote.
func gitPublishedHash(ctx context.Context, repoDir, relPath string) (string, error) {
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		return "", errNoGitBaseline
	}
	relPath = filepath.ToSlash(relPath)
	out, err := runGit(ctx, repoDir, nil, "log", "-1", "--format=%H",
		"--author="+quiSyncCommitAuthor, "--", relPath)
	if err != nil {
		return "", errNoGitBaseline
	}
	commit := strings.TrimSpace(out)
	if commit == "" {
		return "", nil
	}
	if rebasedOverOthers(ctx, repoDir, commit, relPath) {
		return rebasedBaseline, nil
	}
	data, err := runGit(ctx, repoDir, nil, "show", commit+":"+relPath)
	if err != nil {
		// qui-sync's newest commit touching the path deleted it.
		return "", nil
	}
	return ruleContentHash([]byte(data)), nil
}

// rebasedBaseline stands in for the hash of a file qui-sync published
// but whose published content is not known, because its commit was
// rebased onto another change. It matches no content hash, so the file
// counts as published and changed on both sides: the maintainer picks.
const rebasedBaseline = "rebased"

// rebasedOverOthers reports whether qui-sync's commit was rebased onto
// someone else's change to relPath: a push that was rejected and pulled
// with a rebase. The file in that commit then holds both changes, so it
// is not what qui-sync published. A rebase keeps the author time and
// sets a new commit time, which qui-sync's own commits never differ in;
// after it, the change just below qui-sync's commit is the other one.
func rebasedOverOthers(ctx context.Context, repoDir, commit, relPath string) bool {
	times, err := runGit(ctx, repoDir, nil, "log", "-1", "--format=%at %ct", commit)
	if f := strings.Fields(times); err != nil || len(f) != 2 || f[0] == f[1] {
		return false
	}
	below, err := runGit(ctx, repoDir, nil, "log", "-1", "--format=%ae", commit+"^", "--", relPath)
	if err != nil {
		return false // no parent: nothing below it
	}
	email := strings.TrimSpace(below)
	return email != "" && email != quiSyncCommitAuthor
}

// incomingKind classifies a rule file that differs from what export
// would write.
type incomingKind int

const (
	// changedInQui: the repository still holds what was published, so
	// the difference is a change in Qui. Export writes it.
	changedInQui incomingKind = iota
	// changedInRepo: the repository moved on and Qui did not. Taking it
	// into Qui is the usual answer.
	changedInRepo
	// changedInBoth: the repository and Qui both moved on, or there is
	// no record of what was published and the file was not written by
	// qui-sync. The maintainer has to pick.
	changedInBoth
)

// classifyDifference decides where a difference between the repository
// file and the rendered Qui rule came from. baseline is the recorded
// PublishedHash, which may be empty.
func classifyDifference(ctx context.Context, repoDir, relPath, baseline string, existing, rendered []byte) incomingKind {
	if baseline == "" {
		h, err := gitPublishedHash(ctx, repoDir, relPath)
		if err != nil {
			return changedInQui
		}
		if h == "" {
			// A file qui-sync never committed now sits where this rule
			// writes. Nothing says which side is newer.
			return changedInBoth
		}
		baseline = h
	}
	if ruleContentHash(existing) == baseline {
		return changedInQui
	}
	if ruleContentHash(rendered) == baseline {
		return changedInRepo
	}
	return changedInBoth
}

// movedOnInRepo reports a published rule whose file is no longer what
// was published, in the cases the in-place comparison cannot see: the
// file is gone (deleted or renamed in the repository), or the rule was
// renamed in Qui while its old file was edited in the repository. It
// returns nil when the repository still holds what was published, or
// when nothing is known about what was published.
func movedOnInRepo(ctx context.Context, repo string, inst ExportInstance, r Automation, entry *RuleStateEntry,
	slug, path string, exists bool, oldPath string, oldData, rendered []byte) *DiffEntry {
	published := func(p string) string {
		if entry.PublishedHash != "" {
			return entry.PublishedHash
		}
		rel, err := filepath.Rel(repo, p)
		if err != nil {
			return ""
		}
		h, err := gitPublishedHash(ctx, repo, rel)
		if err != nil {
			return ""
		}
		return h
	}
	base := DiffEntry{Slug: slug, Category: inst.Category, Name: r.Name, QuiID: r.ID, InstanceID: inst.QuiInstanceID}

	switch {
	case oldPath == "" && !exists:
		baseline := published(path)
		if baseline == "" {
			return nil // never published here: an ordinary new file
		}
		base.QuiChanged = ruleContentHash(rendered) != baseline
		// Renamed in the repository: the same rule, by _slug, in
		// another file of the category.
		if file, data := fileWithSlug(filepath.Dir(path), slug); file != "" {
			base.File = file
			base.RenamedInRepo = true
			base.FieldChanges = computeFieldChanges(rendered, data)
			return &base
		}
		base.File = filepath.Base(path)
		base.DeletedInRepo = true
		return &base
	case oldPath != "" && oldData != nil && (filepath.Dir(oldPath) == filepath.Dir(path) || inst.QuiInstanceID == GlobalID):
		// Renamed or moved to Global in Qui. That publishes Qui's version
		// in a new file and removes the old one, so an edit there would go.
		baseline := published(oldPath)
		if baseline == "" || ruleContentHash(oldData) == baseline {
			return nil
		}
		base.QuiChanged = true
		base.File = filepath.Base(oldPath)
		base.Category = filepath.Base(filepath.Dir(oldPath))
		base.FieldChanges = computeFieldChanges(rendered, oldData)
		return &base
	}
	return nil
}

// fileWithSlug finds the rule file in dir whose _slug is slug.
func fileWithSlug(dir, slug string) (string, []byte) {
	if slug == "" {
		return "", nil
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", nil
	}
	for _, f := range files {
		if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			continue
		}
		var parsed struct {
			Slug string `json:"_slug"`
		}
		if json.Unmarshal(data, &parsed) == nil && parsed.Slug == slug {
			return f.Name(), data
		}
	}
	return "", nil
}

// dropRuleEntry removes a rule's entry from a diff list, for a rename
// that is held back because the rule is incoming.
func dropRuleEntry(list []DiffEntry, instanceID, quiID int) []DiffEntry {
	out := list[:0]
	for _, e := range list {
		if e.InstanceID != instanceID || e.QuiID != quiID {
			out = append(out, e)
		}
	}
	return out
}

// withRepoDescription keeps the repository's _description in the
// rendered file. Descriptions live only in the repository, so a Qui rule
// never has one, and without this every export would remove them.
func withRepoDescription(rendered, existing []byte) []byte {
	var old struct {
		Description string `json:"_description"`
	}
	if json.Unmarshal(existing, &old) != nil || old.Description == "" {
		return rendered
	}
	var out ruleFileOut
	if json.Unmarshal(rendered, &out) != nil || out.Description != "" {
		return rendered
	}
	out.Description = old.Description
	data, err := encodeRuleFile(out)
	if err != nil {
		return rendered
	}
	return data
}

// newRepoRuleFiles lists rule files in the export categories that no
// Qui rule writes and that state does not know: rules added to the
// repository by someone else. known holds absolute paths to skip.
func newRepoRuleFiles(cfg *Config, state *MaintainerState, known map[string]bool) ([]DiffEntry, error) {
	repo := cfg.Paths().Repo
	var out []DiffEntry
	doneCategory := map[string]bool{}
	for _, inst := range cfg.PublishSources() {
		if state.IsInstanceExcluded(inst.QuiInstanceID) || inst.Category == "" || doneCategory[inst.Category] {
			continue
		}
		doneCategory[inst.Category] = true
		dir := filepath.Join(repo, inst.Category)
		files, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			full := filepath.Join(dir, f.Name())
			if known[full] {
				continue
			}
			data, err := os.ReadFile(full)
			if err != nil {
				return nil, err
			}
			var parsed struct {
				Slug string `json:"_slug"`
				Name string `json:"name"`
			}
			if json.Unmarshal(data, &parsed) != nil || parsed.Name == "" {
				continue
			}
			out = append(out, DiffEntry{
				Slug: parsed.Slug, Category: inst.Category, Name: parsed.Name,
				InstanceID: inst.QuiInstanceID, File: f.Name(), NotInQui: true,
			})
		}
	}
	return out, nil
}

// knownRulePaths returns every rule file path state points at, so the
// scan for new files skips rules qui-sync already tracks, including
// excluded ones and rules a dry run would archive.
func knownRulePaths(cfg *Config, state *MaintainerState) map[string]bool {
	repo := cfg.Paths().Repo
	out := map[string]bool{}
	for _, inst := range cfg.PublishSources() {
		for _, e := range state.RulesSnapshot(inst.QuiInstanceID) {
			if e.LastName == "" {
				continue
			}
			cat := e.Category
			if cat == "" {
				cat = inst.Category
			}
			out[filepath.Join(repo, cat, RuleFilename(e.LastName)+".json")] = true
		}
	}
	return out
}

// TakeItem names one incoming change to take into the maintainer's Qui.
// QuiID 0 means a rule that is not in Qui yet; it is created.
type TakeItem struct {
	InstanceID int    `json:"instance_id"`
	QuiID      int    `json:"qui_id"`
	File       string `json:"file"`
}

// TakeResult reports what TakeIncoming did.
type TakeResult struct {
	Updated int `json:"updated"`
	Created int `json:"created"`
	// Unshared counts rules whose file was deleted in the repository
	// and which are now excluded from publishing. Qui keeps them.
	Unshared int          `json:"unshared"`
	Failed   []TakeFailed `json:"failed,omitempty"`
	// Backups lists the snapshot taken per instance before writing.
	Backups []string `json:"backups,omitempty"`
}

// TakeFailed is one item that could not be taken.
type TakeFailed struct {
	TakeItem
	Error string `json:"error"`
}

// takePreserved are the fields a taken rule keeps from the maintainer's
// Qui: the repository holds placeholders for trackers, sort order is a
// qui-sync override on the maintainer side, never written to Qui, and
// on/off, dry run, notify and free-space source are the maintainer's
// own settings, which a published file never carries.
var takePreserved = []string{"trackerPattern", "trackerDomains", "sortOrder",
	"enabled", "dryRun", "notify", "freeSpaceSource"}

// takeCreateDropped are user-owned fields a contributed file should not
// carry; a rule Take creates gets Qui's defaults for them instead.
var takeCreateDropped = []string{"sortOrder", "dryRun", "notify", "freeSpaceSource"}

// TakeIncoming writes repository versions of rules into the maintainer's
// Qui: the explicit answer to an incoming change. Each instance is backed
// up first, and nothing is written to an instance whose backup fails.
// Real trackers stay as they are in Qui; the repository's sort order
// becomes the qui-sync override, so Qui's own order is not changed.
// The published hash is set to the repository file, so the next export
// sees the repository as up to date and publishes only what Qui itself
// changes on top.
func TakeIncoming(ctx context.Context, cfg *Config, client *QuiClient, items []TakeItem) (*TakeResult, error) {
	paths := cfg.Paths()
	lock := lockForRepo(paths.Repo)
	lock.Lock()
	defer lock.Unlock()
	// The files must be GitHub's or the last publish, not a pull that
	// stopped halfway with conflict markers in them.
	if err := abortInterruptedRebase(ctx, paths.Repo); err != nil {
		return nil, err
	}

	state, err := LoadMaintainerState(paths.State)
	if err != nil {
		return nil, err
	}
	category := map[int]string{}
	for _, inst := range cfg.PublishSources() {
		category[inst.QuiInstanceID] = inst.Category
	}

	byInstance := map[int][]TakeItem{}
	var order []int
	for _, it := range items {
		if _, seen := byInstance[it.InstanceID]; !seen {
			order = append(order, it.InstanceID)
		}
		byInstance[it.InstanceID] = append(byInstance[it.InstanceID], it)
	}
	sort.Ints(order)

	result := &TakeResult{}
	fail := func(it TakeItem, err error) {
		result.Failed = append(result.Failed, TakeFailed{TakeItem: it, Error: err.Error()})
	}
	for _, instID := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		group := byInstance[instID]
		cat, ok := category[instID]
		if !ok || state.IsInstanceExcluded(instID) {
			for _, it := range group {
				if instID == GlobalID {
					fail(it, errors.New("Global rules are not shared"))
					continue
				}
				fail(it, fmt.Errorf("instance %d is not exported", instID))
			}
			continue
		}
		live, err := client.ListRules(ctx, instID)
		if err != nil {
			for _, it := range group {
				fail(it, fmt.Errorf("list rules in Qui: %w", err))
			}
			continue
		}
		liveByID := make(map[int]Automation, len(live))
		liveByFile := map[string]bool{}
		for _, r := range live {
			liveByID[r.ID] = r
			liveByFile[RuleFilename(r.Name)+".json"] = true
		}

		type planned struct {
			it      TakeItem
			data    []byte
			rule    *Automation
			cat     string // folder the file is in
			deleted bool
		}
		var todo []planned
		for _, it := range group {
			cat := cat
			if r, ok := liveByID[it.QuiID]; ok && instID == GlobalID {
				// A rule moved to Global since the last publish still has
				// its file in its old folder. The next publish moves it.
				adoptMovedToGlobal(cfg, state, r, nil)
				if e, ok := state.Lookup(instID, it.QuiID); ok && e.Category != "" {
					cat = e.Category
				}
			}
			data, rule, err := checkTakeItem(paths.Repo, cat, state, it, liveByID, liveByFile)
			if err != nil {
				fail(it, err)
				continue
			}
			if data == nil {
				// Deleted in the repository. Agreeing with that means no
				// longer sharing the rule; Qui keeps it, untouched.
				state.SetExcluded(instID, rule.ID, true)
				result.Unshared++
				continue
			}
			todo = append(todo, planned{it: it, data: data, rule: rule, cat: cat})
		}
		if len(todo) == 0 {
			if err := state.Save(paths.State); err != nil {
				return nil, fmt.Errorf("save state (instance %d): %w", instID, err)
			}
			continue
		}
		// With no Global rules yet there is nothing to lose.
		var backup string
		if instID != GlobalID || len(live) > 0 {
			backup, err = BackupBeforeWrite(ctx, cfg, instID, live, BackupKindBeforeSync)
		}
		if err != nil {
			for _, p := range todo {
				fail(p.it, fmt.Errorf("backup before writing failed, nothing was changed in Qui: %w", err))
			}
			if err := state.Save(paths.State); err != nil {
				return nil, fmt.Errorf("save state (instance %d): %w", instID, err)
			}
			continue
		}
		if backup != "" {
			result.Backups = append(result.Backups, backup)
		}

		for _, p := range todo {
			if err := ctx.Err(); err != nil {
				// Keep what was already written in step with state.
				_ = state.Save(paths.State)
				return nil, err
			}
			rr := repoRule{Raw: p.data}
			var parsed struct {
				Slug      string `json:"_slug"`
				Name      string `json:"name"`
				SortOrder *int   `json:"sortOrder"`
			}
			_ = json.Unmarshal(p.data, &parsed)

			ruleID := 0
			if p.rule != nil {
				payload, err := buildUpdatePayload(rr, p.rule.Raw, takePreserved, nil)
				if err != nil {
					fail(p.it, err)
					continue
				}
				if err := client.UpdateRule(ctx, instID, p.rule.ID, payload); err != nil {
					fail(p.it, err)
					continue
				}
				ruleID = p.rule.ID
				slug := parsed.Slug
				if entry, ok := state.Lookup(instID, ruleID); ok {
					slug = entry.Slug
				} else if taken := state.AllSlugsInInstance(instID); slug == "" || taken[slug] {
					slug = UniqueSlug(parsed.Name, taken)
				}
				state.Assign(instID, ruleID, slug, parsed.Name, p.cat)
				result.Updated++
			} else {
				payload, err := buildCreatePayload(rr, nil)
				if err != nil {
					fail(p.it, err)
					continue
				}
				// Qui puts a rule without a sort order last. The file's
				// order becomes the override below instead.
				var obj map[string]any
				if err := json.Unmarshal(payload, &obj); err == nil {
					for _, k := range takeCreateDropped {
						delete(obj, k)
					}
					payload, _ = json.Marshal(obj)
				}
				id, err := client.CreateRule(ctx, instID, payload)
				if err != nil {
					fail(p.it, err)
					continue
				}
				ruleID = id
				slug := parsed.Slug
				if taken := state.AllSlugsInInstance(instID); slug == "" || taken[slug] {
					slug = UniqueSlug(parsed.Name, taken)
				}
				state.Assign(instID, ruleID, slug, parsed.Name, p.cat)
				result.Created++
			}
			if parsed.SortOrder != nil {
				if p.rule != nil && p.rule.SortOrder == *parsed.SortOrder {
					state.ClearSortOrderOverride(instID, ruleID)
				} else {
					state.SetSortOrderOverride(instID, ruleID, *parsed.SortOrder)
				}
			}
			state.SetPublishedHash(instID, ruleID, ruleContentHash(p.data))
			// A new rule exists in Qui now: remember it at once, so
			// stopping before the save below cannot leave it unknown
			// (a second Take would create it again).
			if p.rule == nil {
				if err := state.Save(paths.State); err != nil {
					log.Printf("take: save state after creating Qui rule #%d: %v", ruleID, err)
				}
			}
		}
		if err := state.Save(paths.State); err != nil {
			return nil, fmt.Errorf("save state after taking changes (instance %d): %w", instID, err)
		}
	}
	return result, nil
}

// checkTakeItem validates one item against the repository, state and
// the live rules. It returns the file content and the live rule it
// updates (nil for a rule to create). Content nil with a rule means the
// rule's published file was deleted in the repository.
func checkTakeItem(repo, cat string, state *MaintainerState, it TakeItem, liveByID map[int]Automation, liveByFile map[string]bool) ([]byte, *Automation, error) {
	if it.File == "" || filepath.Base(it.File) != it.File || !strings.HasSuffix(it.File, ".json") ||
		strings.HasPrefix(it.File, ".") {
		return nil, nil, fmt.Errorf("invalid file name %q", it.File)
	}
	var rule *Automation
	var entry *RuleStateEntry
	if it.QuiID != 0 {
		r, ok := liveByID[it.QuiID]
		if !ok {
			return nil, nil, fmt.Errorf("rule %d is no longer in Qui", it.QuiID)
		}
		if state.IsExcluded(it.InstanceID, it.QuiID) {
			return nil, nil, fmt.Errorf("rule %d is not exported", it.QuiID)
		}
		rule = &r
		entry, _ = state.Lookup(it.InstanceID, it.QuiID)
	}
	ownFile := rule != nil && RuleFilename(rule.Name)+".json" == it.File

	full := filepath.Join(repo, cat, it.File)
	info, err := os.Lstat(full)
	if os.IsNotExist(err) && ownFile && entry != nil {
		return nil, rule, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s/%s is not in the repository", cat, it.File)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s/%s is not a regular file", cat, it.File)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, nil, err
	}
	var parsed struct {
		Slug string `json:"_slug"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || parsed.Name == "" {
		return nil, nil, fmt.Errorf("%s/%s is not a rule file", cat, it.File)
	}
	if RuleFilename(parsed.Name)+".json" != it.File {
		return nil, nil, fmt.Errorf("%s/%s names the rule %q, so qui-sync would publish it as %s.json; tick \"Publish mine\" to keep that file name, or rename the file in the repository", cat, it.File, parsed.Name, RuleFilename(parsed.Name))
	}
	if rule == nil {
		if liveByFile[it.File] {
			return nil, nil, fmt.Errorf("a rule in Qui already writes %s/%s", cat, it.File)
		}
		for _, e := range state.RulesSnapshot(it.InstanceID) {
			if (e.Category == cat || e.Category == "") && RuleFilename(e.LastName)+".json" == it.File {
				return nil, nil, fmt.Errorf("qui-sync already tracks a rule for %s/%s", cat, it.File)
			}
		}
		return data, nil, nil
	}
	// The rule's own file, or the same rule (by _slug) under another
	// name: renamed in the repository, or the old file of a rename
	// made in Qui. Taking it gives the rule the file's name.
	sameRule := entry != nil && parsed.Slug != "" && parsed.Slug == entry.Slug
	if !ownFile && !sameRule {
		return nil, nil, fmt.Errorf("rule %d writes another file than %s", it.QuiID, it.File)
	}
	if !ownFile && liveByFile[it.File] {
		return nil, nil, fmt.Errorf("a rule in Qui already writes %s/%s", cat, it.File)
	}
	return data, rule, nil
}

// ForgetPublishedState clears every recorded publish, for use after the
// working copy was reset to the remote. Export then compares against
// git history instead.
func ForgetPublishedState(cfg *Config) error {
	paths := cfg.Paths()
	lock := lockForRepo(paths.Repo)
	lock.Lock()
	defer lock.Unlock()
	state, err := LoadMaintainerState(paths.State)
	if err != nil {
		return err
	}
	if state.ClearPublishedHashes() == 0 {
		return nil
	}
	return state.Save(paths.State)
}

// legacyLocalSlug named a hidden subscription that older builds created
// for "Apply to Qui" on the Publish page, with its clone directory a
// symlink to the maintainer's own working copy. Pulling it would fetch
// and hard-reset that working copy, so it is removed at startup.
const legacyLocalSlug = "__local__"

// RemoveLegacyLocalSubscription drops the subscription and the symlink.
// Only a symlink is removed from the sources directory, never a real
// directory. Reports whether anything was removed.
func RemoveLegacyLocalSubscription(cfg *Config, state *ConsumerState) (bool, error) {
	link := SubscriptionCloneDir(cfg.Paths().Sources, legacyLocalSlug)
	removed := false
	if info, err := os.Lstat(link); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(link); err != nil {
			return false, err
		}
		removed = true
	}
	if state.RemoveSubscription(legacyLocalSlug) {
		if err := state.Save(cfg.Paths().State); err != nil {
			return removed, err
		}
		removed = true
	}
	return removed, nil
}
