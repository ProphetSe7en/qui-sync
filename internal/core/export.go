package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ExportDiff summarises what an export would change.
type ExportDiff struct {
	Added   []DiffEntry
	Updated []DiffEntry
	Removed []DiffEntry
	Renamed []DiffEntry // same qui_id, different name (rule-level rename)
	Moved   []DiffEntry // same qui_id, different category (config change)
	// Incoming lists rule files that changed in the repository without
	// going through Qui, such as a merged pull request. Export leaves
	// them as they are; see incoming.go. They are not part of Empty.
	Incoming []DiffEntry
	// Notices say what does not carry over when a Global rule is tied to
	// the user's own instances. They are not part of Empty.
	Notices []ExportNotice
}

// ExportNotice is about one Global rule in this run.
type ExportNotice struct {
	QuiID int    `json:"qui_id"`
	Name  string `json:"name"`
	// Kind is NoticeInstanceCondition or NoticeLimited.
	Kind string `json:"kind"`
}

const (
	// The rule has a condition on one of the user's instances. It names
	// that instance and cannot work in another Qui, so it is not written.
	NoticeInstanceCondition = "instance_condition"
	// The rule runs on only some of the user's instances. It is written
	// without that choice, which means nothing in another Qui.
	NoticeLimited = "limited"
)

type DiffEntry struct {
	Slug          string
	Category      string
	Name          string
	OldName       string // for Renamed entries
	OldCategory   string // for Moved entries
	QuiID         int
	InstanceID    int      `json:"instance_id"`              // Qui instance this rule belongs to
	ChangedFields []string `json:"changed_fields,omitempty"` // for Updated: which top-level JSON keys differ
	Comment       string   `json:"comment,omitempty"`        // optional per-change rationale from the user
	// FieldChanges carries the same differences as ChangedFields with the
	// values attached, so a preview can say "sortOrder 3 to 5" instead of
	// only naming the field. Values are present for short, simple fields;
	// a nested block like conditions is named without them.
	FieldChanges []FieldChange `json:"field_changes,omitempty"`
	// For Incoming entries. FieldChanges then run from the Qui version
	// (old) to the repository version (new). QuiChanged means the rule
	// also changed in Qui since it was last published, or qui-sync has
	// no record of publishing it. NotInQui marks a rule file no Qui rule
	// writes. File is the rule file's name inside Category.
	QuiChanged bool `json:"qui_changed,omitempty"`
	NotInQui   bool `json:"not_in_qui,omitempty"`
	// DeletedInRepo: the published file was deleted in the repository.
	DeletedInRepo bool `json:"deleted_in_repo,omitempty"`
	// RenamedInRepo: the published file was renamed in the repository;
	// File is the new name.
	RenamedInRepo bool `json:"renamed_in_repo,omitempty"`
	// MovedToGlobal, on a Removed entry: the rule left this instance
	// because it was made a Global rule in Qui, not because it was
	// deleted. Its file is archived only when ArchiveMoved names it.
	MovedToGlobal bool `json:"moved_to_global,omitempty"`
	// GlobalUnknown, on a Removed entry: why qui-sync could not read the
	// Global rules, so the rule may have been deleted or moved there. It
	// is treated like a moved rule.
	GlobalUnknown string `json:"global_unknown,omitempty"`
	File          string `json:"file,omitempty"`
}

// FieldChange is one differing top-level key of a rule file. Field keeps
// the ChangedFields naming, so a leading "+" means the key is new and "-"
// means it is gone. Old and New are display strings and are empty when
// the value is absent or too large to show inline.
type FieldChange struct {
	Field string `json:"field"`
	Old   string `json:"old,omitempty"`
	New   string `json:"new,omitempty"`
	// Details describes what moved inside a nested field such as
	// conditions, one line per difference, for fields that have no
	// one-line form. Long diffs are capped and the tail summarised.
	Details []string `json:"details,omitempty"`
}

// Empty returns true if nothing changed.
func (d *ExportDiff) Empty() bool {
	return len(d.Added) == 0 && len(d.Updated) == 0 && len(d.Removed) == 0 &&
		len(d.Renamed) == 0 && len(d.Moved) == 0
}

// ExportOptions controls a RunExport invocation. Zero-value is a normal
// full export with no note and no per-rule overrides.
type ExportOptions struct {
	// DryRun: no filesystem changes when true.
	DryRun bool

	// Note: free-form markdown attached to today's CHANGELOG entry.
	Note string

	// Include filters which rules are written this run. Keys are
	// "<instanceID>:<quiID>" — the same shape DiffEntry.RuleKey produces.
	// nil = include everything (default). An explicit empty map means
	// "exclude everything" — a valid request that turns into a no-op export.
	Include map[string]bool

	// Comments carries per-rule rationale text supplied by the user.
	// Keys match Include. Empty / missing keys mean "no comment".
	Comments map[string]string

	// Overwrite lists rules, keyed like Include, whose repository file
	// changed without going through Qui and which the user chose to
	// publish their Qui version over. Without it such a rule is left
	// alone and reported in ExportDiff.Incoming. A key here counts as
	// included.
	Overwrite map[string]bool

	// ArchiveMoved lists rules, keyed like Include, that left their
	// instance for Global, or may have, and whose file the user chose to
	// archive. Include is not enough: the key may be there because the
	// preview showed an update, and the rule was moved after that.
	ArchiveMoved map[string]bool
}

// RuleKey returns the stable identifier for a rule across the
// Include / Comments maps. Centralised so frontend and backend cannot
// drift on the format.
func (e DiffEntry) RuleKey() string {
	return ruleKey(e.InstanceID, e.QuiID)
}

func ruleKey(instanceID, quiID int) string {
	return fmt.Sprintf("%d:%d", instanceID, quiID)
}

// isIncluded reports whether a (instance, rule) pair should be processed
// this run. A nil Include map means "everything included".
func (o ExportOptions) isIncluded(instanceID, quiID int) bool {
	if o.Include == nil {
		return true
	}
	key := ruleKey(instanceID, quiID)
	return o.Include[key] || o.Overwrite[key]
}

// RunExport performs an end-to-end export:
//  1. Fetch all automations from configured Qui instances
//  2. For each, assign/reuse a slug
//  3. Transform payload (strip user-specific fields, apply reverse mappings)
//  4. Compare against on-disk rules → compute diff
//  5. Backup removed/changed files
//  6. Write new/updated files
//  7. Update state + changelog
//
// When dryRun is true, no filesystem changes are made.
//
// Atomicity: state is saved after each instance completes, so a mid-export
// crash leaves the already-processed instances in a consistent state. The
// changelog is appended only at the very end, so a partial run does not
// produce a half-written changelog entry.
//
// opts.Include filters which rules are processed; rules NOT in the
// include set are left untouched (no file write, no state update, no
// changelog entry). They will appear again on the next Preview so the
// user can park changes mid-batch without losing them.
func RunExport(ctx context.Context, cfg *Config, client *QuiClient, opts ExportOptions) (*ExportDiff, error) {
	dryRun := opts.DryRun
	paths := cfg.Paths()

	// Serialize concurrent exports on the same repo. Different repos run parallel.
	lock := lockForRepo(paths.Repo)
	lock.Lock()
	defer lock.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A pull that stopped halfway leaves conflict markers in the files
	// and HEAD off the branch. Reading or committing on top of that
	// would publish the markers.
	if err := abortInterruptedRebase(ctx, paths.Repo); err != nil {
		return nil, err
	}

	state, err := LoadMaintainerState(paths.State)
	if err != nil {
		return nil, err
	}

	// Read the Global rules before anything is written: an error halfway
	// would leave rule files behind that no commit covers.
	var globals map[int]Automation
	var globalsErr error
	globalsChecked := false
	var globalRules []Automation
	if cfg.ShareGlobalRules && !state.IsInstanceExcluded(GlobalID) {
		if err := cfg.CheckGlobalFolder(); err != nil {
			return nil, err
		}
		if err := CheckGlobalFolderFree(paths.Repo); err != nil {
			return nil, err
		}
		if globalRules, err = client.ListGlobalAutomations(ctx); err != nil {
			return nil, fmt.Errorf("Global rules are set to be shared, but could not be read: %w", err)
		}
		globals, globalsChecked = map[int]Automation{}, true
		for _, g := range globalRules {
			globals[g.ID] = g
		}
	}

	diff := &ExportDiff{}
	// Rule files state points at before this run changes anything. The
	// scan for rule files nobody tracks skips these.
	known := knownRulePaths(cfg, state)
	// Track which (instance, ruleID) we saw this run so we can detect removals.
	seen := map[int]map[int]bool{}
	// Files a live rule writes (or keeps) this run, and the slug it writes
	// there. The removal scan must never archive one of these: a file is
	// named after the rule, so a rule recreated in Qui under an old rule's
	// name resolves to the same path, and archiving it would move the
	// active rule out of the repo. The slug is kept so the scan can tell
	// "the same rule under a new id" (nothing to report) from "a different
	// rule now owns this file" (a removal the user has to be told about).
	claimed := map[string]string{}

	for _, inst := range cfg.PublishSources() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Whole-instance exclude: skip entirely. Leaves existing exported
		// files as orphans (same semantics as per-rule exclude).
		if state.IsInstanceExcluded(inst.QuiInstanceID) {
			continue
		}
		seen[inst.QuiInstanceID] = map[int]bool{}
		stateDirty := false

		rules := globalRules
		if inst.QuiInstanceID != GlobalID {
			if rules, err = client.ListAutomations(ctx, inst.QuiInstanceID); err != nil {
				return nil, fmt.Errorf("list automations (instance %d): %w", inst.QuiInstanceID, err)
			}
		}

		// State entries whose rule is gone from Qui, keyed by name. A rule
		// deleted and created again in Qui comes back with a new id, and
		// without this it would look like one rule removed plus one added.
		recreatable := orphanEntriesByName(state, inst, rules)

		for _, r := range rules {
			// Excluded rules are invisible to qui-sync: skip entirely, don't
			// add to seen (so removal detection also skips them).
			if state.IsExcluded(inst.QuiInstanceID, r.ID) {
				known[filepath.Join(paths.Repo, inst.Category, RuleFilename(r.Name)+".json")] = true
				continue
			}
			// Per-rule include filter (user deselected this row in the
			// Publish preview). Mark as seen so the removal scan doesn't
			// archive the file — the rule is still in Qui, the user just
			// chose not to push the change this round. Claim the path as
			// well: the include list is built from the previous preview, so
			// a rule recreated since then can be filtered out while a dead
			// entry still points at the file it owns.
			unshareable := inst.QuiInstanceID == GlobalID && hasInstanceCondition(r.Raw)
			if unshareable {
				diff.Notices = append(diff.Notices, ExportNotice{QuiID: r.ID, Name: r.Name, Kind: NoticeInstanceCondition})
			}
			if unshareable || !opts.isIncluded(inst.QuiInstanceID, r.ID) {
				seen[inst.QuiInstanceID][r.ID] = true
				known[filepath.Join(paths.Repo, inst.Category, RuleFilename(r.Name)+".json")] = true
				if skipped, found := state.Lookup(inst.QuiInstanceID, r.ID); found {
					claimed[filepath.Join(paths.Repo, inst.Category, RuleFilename(r.Name)+".json")] = skipped.Slug
				} else {
					claimed[filepath.Join(paths.Repo, inst.Category, RuleFilename(r.Name)+".json")] = ""
				}
				continue
			}
			seen[inst.QuiInstanceID][r.ID] = true

			ruleComment := opts.Comments[ruleKey(inst.QuiInstanceID, r.ID)]

			// Resolve slug: reuse from state, else assign a new unique one.
			if inst.QuiInstanceID == GlobalID && adoptMovedToGlobal(cfg, state, r, claimed) {
				stateDirty = true
			}
			entry, ok := state.Lookup(inst.QuiInstanceID, r.ID)
			var slug string
			var oldCategory string
			if ok {
				slug = entry.Slug
				oldCategory = entry.Category
				if entry.LastName != r.Name {
					diff.Renamed = append(diff.Renamed, DiffEntry{
						Slug: slug, Category: inst.Category,
						Name: r.Name, OldName: entry.LastName, QuiID: r.ID,
						InstanceID: inst.QuiInstanceID, Comment: ruleComment,
					})
				}
				// Category-move: state says category X, config now says Y.
				// Treat as a move: remove old file, write new, log in diff.
				if oldCategory != "" && oldCategory != inst.Category {
					diff.Moved = append(diff.Moved, DiffEntry{
						Slug: slug, Category: inst.Category, OldCategory: oldCategory,
						Name: r.Name, QuiID: r.ID,
						InstanceID: inst.QuiInstanceID, Comment: ruleComment,
					})
				}
			} else if old, oldID := recreatedFrom(state, inst, recreatable, r); old != nil {
				// Same file, same category, and the rule that used to own
				// that file is no longer in Qui: this is the old rule made
				// again, so it inherits the slug instead of becoming
				// "<slug>-2" while the original is archived. Forgetting the
				// dead id here also keeps the removal scan away from the
				// file, which both rules resolve to.
				slug = old.Slug
				entry = old
				delete(recreatable, RuleFilename(r.Name))
				if old.LastName != r.Name {
					// Same file on disk, different text in the name, e.g.
					// a colon typed back differently. Report it rather than
					// letting the name change through unannounced.
					diff.Renamed = append(diff.Renamed, DiffEntry{
						Slug: slug, Category: inst.Category,
						Name: r.Name, OldName: old.LastName, QuiID: r.ID,
						InstanceID: inst.QuiInstanceID, Comment: ruleComment,
					})
				}
				// Re-key in one step. Writing the new id immediately matters
				// because a recreated rule whose content is unchanged takes
				// an early exit below, and dropping the old id without
				// recording the new one would leave the rule untracked.
				// The sort-order override belongs to the rule, not to the id
				// Qui happened to give it, so it moves across too.
				if override, hasOverride := state.SortOrderOverride(inst.QuiInstanceID, oldID); hasOverride {
					state.SetSortOrderOverride(inst.QuiInstanceID, r.ID, override)
					state.ClearSortOrderOverride(inst.QuiInstanceID, oldID)
				}
				state.Forget(inst.QuiInstanceID, oldID)
				state.Assign(inst.QuiInstanceID, r.ID, slug, r.Name, inst.Category)
				stateDirty = true
			} else {
				taken := state.AllSlugsInInstance(inst.QuiInstanceID)
				slug = UniqueSlug(r.Name, taken)
			}

			// Effective sortOrder = user override (if any) else Qui's own value.
			effectiveSortOrder := r.SortOrder
			if override, ok := state.SortOrderOverride(inst.QuiInstanceID, r.ID); ok {
				effectiveSortOrder = override
			}

			// Transform the raw payload into the upstream file shape.
			fileJSON, err := buildRuleFile(r, slug, cfg, effectiveSortOrder)
			if err != nil {
				return nil, fmt.Errorf("build rule file (id=%d): %w", r.ID, err)
			}

			path := filepath.Join(paths.Repo, inst.Category, RuleFilename(r.Name)+".json")
			claimed[path] = slug
			known[path] = true
			renamed := entry != nil && entry.LastName != r.Name
			oldPath := ""
			if oldCategory != "" && oldCategory != inst.Category {
				// The old file has the name the rule was published under.
				oldName := entry.LastName
				if oldName == "" {
					oldName = r.Name
				}
				oldPath = filepath.Join(paths.Repo, oldCategory, RuleFilename(oldName)+".json")
			} else if renamed && RuleFilename(entry.LastName) != RuleFilename(r.Name) {
				// Pure rename within the same category — the old filename
				// is now orphaned on disk. Track it so the backup+remove
				// flow below cleans it up the same way it cleans up the
				// old-category file on a move. Without this, both the old
				// and new filenames end up committed to the share-repo and
				// pushed to GitHub on the next push.
				//
				// Filename equality check avoids a self-destructive remove
				// when the rename only touches characters that RuleFilename
				// strips (e.g. "Foo: Bar" → "Foo / Bar" both yield
				// "Foo Bar.json"); in that case there is no orphan.
				oldPath = filepath.Join(paths.Repo, inst.Category, RuleFilename(entry.LastName)+".json")
			}

			if oldPath != "" {
				known[oldPath] = true
			}
			existing, existsErr := os.ReadFile(path)
			exists := existsErr == nil
			var oldData []byte
			if oldPath != "" {
				oldData, _ = os.ReadFile(oldPath)
			}
			if exists {
				fileJSON = withRepoDescription(fileJSON, existing)
			} else if oldData != nil {
				fileJSON = withRepoDescription(fileJSON, oldData)
			}
			// A file that was published and has since been deleted,
			// renamed, or edited in place of a rename in Qui: the
			// repository moved on, and writing Qui's version would undo
			// it. Edits to a file that is still in place are checked
			// further down, once it is clear the two differ.
			if entry != nil && !opts.Overwrite[ruleKey(inst.QuiInstanceID, r.ID)] {
				if in := movedOnInRepo(ctx, paths.Repo, inst, r, entry, slug, path, exists, oldPath, oldData, fileJSON); in != nil {
					known[filepath.Join(paths.Repo, in.Category, in.File)] = true
					diff.Incoming = append(diff.Incoming, *in)
					diff.Renamed = dropRuleEntry(diff.Renamed, inst.QuiInstanceID, r.ID)
					diff.Moved = dropRuleEntry(diff.Moved, inst.QuiInstanceID, r.ID)
					continue
				}
			}
			// "Publish mine" on a rule renamed in the repository: the
			// renamed file is the change being replaced, so it goes.
			// Left in place, the rule would be published twice under one
			// _slug, and the stray file would show as a new rule.
			if entry != nil && opts.Overwrite[ruleKey(inst.QuiInstanceID, r.ID)] && oldPath == "" && !exists {
				dir := filepath.Dir(path)
				if file, data := fileWithSlug(dir, slug); file != "" && file != filepath.Base(path) {
					oldPath = filepath.Join(dir, file)
					oldData = data
					known[oldPath] = true
					fileJSON = withRepoDescription(fileJSON, data)
					diff.Updated = append(diff.Updated, DiffEntry{
						Slug: slug, Category: inst.Category, Name: r.Name, QuiID: r.ID,
						InstanceID:    inst.QuiInstanceID,
						Comment:       ruleComment,
						ChangedFields: computeChangedFields(data, fileJSON),
						FieldChanges:  computeFieldChanges(data, fileJSON),
					})
				}
			}
			if exists && oldPath == "" {
				// Compare semantic JSON (ignore whitespace).
				if jsonEqual(existing, fileJSON) {
					// No functional changes. Still backfill state in case it was missing.
					if entry == nil || entry.LastName != r.Name || entry.Category != inst.Category {
						state.Assign(inst.QuiInstanceID, r.ID, slug, r.Name, inst.Category)
						stateDirty = true
					}
					if state.SetPublishedHash(inst.QuiInstanceID, r.ID, ruleContentHash(existing)) {
						stateDirty = true
					}
					continue
				}
				// The file differs from Qui. If the repository moved on
				// since the last publish, the change did not come from
				// Qui, and writing Qui's version would undo it.
				if !opts.Overwrite[ruleKey(inst.QuiInstanceID, r.ID)] {
					baseline := ""
					if entry != nil {
						baseline = entry.PublishedHash
					}
					rel := filepath.Join(inst.Category, RuleFilename(r.Name)+".json")
					if kind := classifyDifference(ctx, paths.Repo, rel, baseline, existing, fileJSON); kind != changedInQui {
						diff.Incoming = append(diff.Incoming, DiffEntry{
							Slug: slug, Category: inst.Category, Name: r.Name, QuiID: r.ID,
							InstanceID:   inst.QuiInstanceID,
							File:         filepath.Base(rel),
							QuiChanged:   kind == changedInBoth,
							FieldChanges: computeFieldChanges(fileJSON, existing),
						})
						diff.Renamed = dropRuleEntry(diff.Renamed, inst.QuiInstanceID, r.ID)
						continue
					}
				}
				// If only the `name` field differs and the rule was renamed,
				// treat it as a pure rename — already logged above, skip Updated.
				// Otherwise it's a real content change.
				if !(renamed && jsonEqualExceptName(existing, fileJSON)) {
					diff.Updated = append(diff.Updated, DiffEntry{
						Slug: slug, Category: inst.Category, Name: r.Name, QuiID: r.ID,
						InstanceID:    inst.QuiInstanceID,
						Comment:       ruleComment,
						ChangedFields: computeChangedFields(existing, fileJSON),
						FieldChanges:  computeFieldChanges(existing, fileJSON),
					})
				}
			} else if !exists && oldPath == "" {
				diff.Added = append(diff.Added, DiffEntry{
					Slug: slug, Category: inst.Category, Name: r.Name, QuiID: r.ID,
					InstanceID: inst.QuiInstanceID, Comment: ruleComment,
				})
			}
			// If oldPath != "", the move entry is already logged above; we skip
			// the Updated/Added classification since it's a move.

			if !dryRun {
				// Backup old file if we're about to overwrite or move it.
				if exists {
					if err := backupFile(path, paths.Backups); err != nil {
						return nil, err
					}
				}
				if oldPath != "" {
					if _, err := os.Stat(oldPath); err == nil {
						if err := backupFile(oldPath, paths.Backups); err != nil {
							return nil, err
						}
						if err := os.Remove(oldPath); err != nil {
							return nil, fmt.Errorf("remove stale rule file %s: %w", oldPath, err)
						}
					}
				}
				// If the rule was previously archived (excluded → un-excluded,
				// or removed-from-Qui → returned), clean up the archive copy.
				// Without this, the rule would appear in BOTH movies/ (active)
				// AND archive/movies/ (orphan from the prior exclude). The
				// archive lookup uses entry.LastName + entry.Category so a
				// rule renamed-while-archived still gets its old archive
				// entry cleaned up correctly.
				staleArchives := []string{
					// The file this rule writes now. Covers the plain case
					// of a rule archived by an earlier export and created
					// again later, where state no longer has the old entry
					// at all, so the repo would otherwise keep the rule in
					// both its category folder and archive/.
					filepath.Join(paths.Repo, "archive", inst.Category, RuleFilename(r.Name)+".json"),
				}
				if entry != nil && entry.LastName != "" {
					archiveCategory := inst.Category
					if entry.Category != "" {
						archiveCategory = entry.Category
					}
					staleArchives = append(staleArchives,
						filepath.Join(paths.Repo, "archive", archiveCategory, RuleFilename(entry.LastName)+".json"))
				}
				for _, archivePath := range staleArchives {
					if _, err := os.Stat(archivePath); err != nil {
						continue
					}
					if err := os.Remove(archivePath); err != nil {
						return nil, fmt.Errorf("remove stale archive on re-activation: %w", err)
					}
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return nil, err
				}
				// Marked before the first file, so a run that stops early
				// never leaves Global rules in an unmarked folder.
				if inst.QuiInstanceID == GlobalID {
					if err := writeGlobalMarker(paths.Repo); err != nil {
						return nil, err
					}
				}
				if err := os.WriteFile(path, fileJSON, 0o644); err != nil {
					return nil, fmt.Errorf("write %s: %w", path, err)
				}
			}
			state.Assign(inst.QuiInstanceID, r.ID, slug, r.Name, inst.Category)
			state.SetPublishedHash(inst.QuiInstanceID, r.ID, ruleContentHash(fileJSON))
			stateDirty = true
		}

		// Per-instance state save: limits blast radius if a later instance fails.
		if !dryRun && stateDirty {
			if err := state.Save(paths.State); err != nil {
				return nil, fmt.Errorf("save state after instance %d: %w", inst.QuiInstanceID, err)
			}
		}
	}

	// Detect removals: anything in state for a scanned instance that wasn't seen.
	for _, inst := range cfg.PublishSources() {
		// Instance-level excludes skip the removal scan too.
		if state.IsInstanceExcluded(inst.QuiInstanceID) {
			continue
		}
		seenInstance, ok := seen[inst.QuiInstanceID]
		if !ok {
			continue
		}
		removalsDirty := false
		for _, quiID := range state.SortedRuleIDs(inst.QuiInstanceID) {
			if seenInstance[quiID] {
				continue
			}
			entry, _ := state.Lookup(inst.QuiInstanceID, quiID)
			if entry == nil {
				continue
			}
			// Only mark removals for rules whose recorded category matches the
			// instance we just scanned, to avoid clashes across categories.
			if entry.Category != "" && entry.Category != inst.Category {
				continue
			}
			// Per-rule include filter: if the user deselected this archive
			// in the preview, skip the archive flow this round. State stays,
			// file stays, removal will show up again on the next Preview.
			if !opts.isIncluded(inst.QuiInstanceID, quiID) {
				continue
			}
			// Two reasons for a state entry not to be in `seen` this run:
			//   1. The rule was deleted from Qui itself (gone forever)
			//   2. The user excluded it via qui-sync's checkbox UI
			// Both paths must archive the file from the active repo — otherwise
			// previously-pushed excluded rules stay on GitHub forever and the
			// user's exclusion has no public-facing effect. Difference is in
			// state handling: deleted-from-Qui forgets the state entry; excluded
			// keeps it so the slug + last-known-name survive an un-exclude.
			excluded := state.IsExcluded(inst.QuiInstanceID, quiID)
			path := filepath.Join(paths.Repo, entry.Category, RuleFilename(entry.LastName)+".json")
			// A live rule writes this exact file. The file belongs to the
			// rule that is still in Qui, so it stays where it is and is
			// never archived. Whether anything is reported depends on who
			// took it over: the same slug means the rule simply came back
			// under a new id, while a different slug means this rule's
			// published file is gone and the user has to hear about it.
			if liveSlug, taken := claimed[path]; taken {
				// An empty slug means the live rule was filtered out of this
				// run before one was resolved, so the file is untouched and
				// there is nothing to announce.
				if liveSlug != "" && liveSlug != entry.Slug {
					diff.Removed = append(diff.Removed, DiffEntry{
						Slug: entry.Slug, Category: entry.Category, Name: entry.LastName, QuiID: quiID,
						InstanceID: inst.QuiInstanceID,
						Comment:    opts.Comments[ruleKey(inst.QuiInstanceID, quiID)],
					})
				}
				if !excluded && !dryRun {
					state.Forget(inst.QuiInstanceID, quiID)
					removalsDirty = true
				}
				continue
			}
			fileExists := false
			if _, err := os.Stat(path); err == nil {
				fileExists = true
			}
			// Only flag as Removed (and run the archive flow) when there's
			// actually a file to remove. After a Reset to Remote the local
			// repo can be wiped while state still has entries — without this
			// guard, Preview would report "N archived" with no real change.
			// For deleted-from-Qui rules with no local file, we still need
			// to forget state so it doesn't accumulate stale entries.
			if !fileExists {
				if !excluded && !dryRun {
					state.Forget(inst.QuiInstanceID, quiID)
					removalsDirty = true
				}
				continue
			}
			moved, unknown := false, ""
			if !excluded && inst.QuiInstanceID != GlobalID {
				// Fetched when the first missing rule turns up, unless
				// they are shared and already read.
				if !globalsChecked {
					globals, globalsErr = globalRulesByID(ctx, client)
					globalsChecked = true
				}
				// Not a reason to stop: rule files are already written at
				// this point, and stopping would leave them uncommitted.
				if globalsErr != nil {
					unknown = globalsErr.Error()
				}
				_, moved = globals[quiID]
			}
			// Archiving the file takes the rule away from everyone who
			// subscribes, so a move is not enough: the preview lists it,
			// and a real run needs it ticked.
			if (moved || unknown != "") && !dryRun && !opts.ArchiveMoved[ruleKey(inst.QuiInstanceID, quiID)] {
				continue
			}
			diff.Removed = append(diff.Removed, DiffEntry{
				Slug: entry.Slug, Category: entry.Category, Name: entry.LastName, QuiID: quiID,
				InstanceID:    inst.QuiInstanceID,
				Comment:       opts.Comments[ruleKey(inst.QuiInstanceID, quiID)],
				MovedToGlobal: moved,
				GlobalUnknown: unknown,
			})
			if !dryRun {
				// path + fileExists already computed above. Re-confirm the
				// stat — race-safe in case the file disappeared between
				// the check and now (rare, but cheap).
				if _, err := os.Stat(path); err == nil {
					// Local timestamped backup in /data/backups — not
					// pushed to GitHub, safety net against UI mistakes.
					if err := backupFile(path, paths.Backups); err != nil {
						return nil, err
					}
					// Archive to /data/repo/archive/<category>/<name>.json —
					// kept under version control so the rule's history
					// stays visible on GitHub.
					//
					// If a rule with the same name has already been
					// archived before, which is rare, rename the
					// existing archive with a timestamp suffix so
					// the previous version is not silently destroyed.
					// git history on the remote still holds earlier
					// committed versions, but this protects the case
					// where the first archive was never pushed.
					archivePath := filepath.Join(paths.Repo, "archive", entry.Category, RuleFilename(entry.LastName)+".json")
					if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
						return nil, fmt.Errorf("mkdir archive dir: %w", err)
					}
					if _, err := os.Stat(archivePath); err == nil {
						stamped := archivePath[:len(archivePath)-len(".json")] + "_" + time.Now().Format("2006-01-02") + ".json"
						if err := os.Rename(archivePath, stamped); err != nil {
							return nil, fmt.Errorf("preserve prior archive %s: %w", archivePath, err)
						}
					}
					if err := os.Rename(path, archivePath); err != nil {
						return nil, fmt.Errorf("archive %s: %w", path, err)
					}
				}
				// Only drop the state entry when the rule is gone from Qui.
				// For excluded rules, keep the entry so slug + last-known-
				// name are preserved for a potential un-exclude later.
				if !excluded {
					state.Forget(inst.QuiInstanceID, quiID)
				}
				removalsDirty = true
			}
		}
		if !dryRun && removalsDirty {
			if err := state.Save(paths.State); err != nil {
				return nil, fmt.Errorf("save state after removals (instance %d): %w", inst.QuiInstanceID, err)
			}
		}
	}

	newFiles, err := newRepoRuleFiles(cfg, state, known)
	if err != nil {
		return nil, fmt.Errorf("scan repository for new rule files: %w", err)
	}
	diff.Incoming = append(diff.Incoming, newFiles...)

	if !dryRun && !diff.Empty() {
		if err := AppendChangelog(paths.Repo, diff, time.Now(), opts.Note); err != nil {
			return nil, err
		}
	}

	// The rules are written already, so a problem here does not stop them
	// from being committed.
	if cfg.RuleFile && !dryRun && !diff.Empty() {
		if err := writeRuleFile(paths.Repo, ruleFileSkips(cfg, state)); err != nil {
			log.Printf("[export] update %s: %v", RuleFileName, err)
		}
	}

	// Deterministic order in reports.
	sortDiffSlices(diff)

	diff.Notices = append(diff.Notices, limitedNotices(diff, globalRules)...)
	return diff, nil
}

// ruleFileOut is the on-disk shape of an exported rule. Fields are laid
// out in a struct (not a map) so Go's JSON encoder emits them in the
// order declared here.
//
// Layout choice: Qui's own export endpoint produces
//
//	name, trackerPattern, trackerDomains, conditions, intervalSeconds
//
// (no sortOrder in that payload). We preserve that exact sequence for
// the Qui-native fields, then bookend with qui-sync metadata:
//
//	_slug, _description                                  ← qui-sync prefix
//	name, trackerPattern, trackerDomains,
//	conditions, intervalSeconds                          ← Qui's order, verbatim
//	sortOrder                                            ← qui-sync suffix
//
// sortOrder lands at the end because it is a qui-sync-managed value
// (either Qui's own value or a maintainer override from state.json) —
// keeping it after intervalSeconds means Qui's slice of the file is
// byte-identical to its native export format.
//
// "conditions" stays as json.RawMessage so Qui's internal ordering
// inside that block (schemaVersion first, action sub-blocks with
// enabled/mode before the condition predicate, operator before the
// conditions array) survives the round-trip verbatim.
type ruleFileOut struct {
	Slug            string          `json:"_slug,omitempty"`
	Description     string          `json:"_description,omitempty"`
	Name            string          `json:"name"`
	TrackerPattern  string          `json:"trackerPattern"`
	TrackerDomains  []string        `json:"trackerDomains"`
	Conditions      json.RawMessage `json:"conditions,omitempty"`
	IntervalSeconds int             `json:"intervalSeconds,omitempty"`
	SortOrder       int             `json:"sortOrder"`
}

// buildRuleFile converts a Qui Automation into the upstream file
// representation. Fields are emitted in the community-convention
// reading order (identity → trackers → conditions → interval); the
// conditions block is passed through byte-for-byte from Qui so the
// semantic ordering Qui uses inside it (schemaVersion first, action
// enabled/mode before the condition predicate, etc.) is preserved.
//
// Strips identity + user-owned fields (id, enabled, dryRun, ...) from
// the input before emission. Replaces personal tracker values with
// placeholders so trackers are never published. Wildcard patterns ("*")
// are preserved as-is since they are not personal data.
//
// TODO(v0.2): apply cfg.ReverseMappings to tags/categories/paths inside
// conditions. Not implemented yet — conditions pass through untouched.
func buildRuleFile(r Automation, slug string, cfg *Config, sortOrder int) ([]byte, error) {
	// Decode only the fields we ship to disk. Stripped fields (id,
	// enabled, notify, ...) are never read — they cannot leak even if
	// Qui starts returning new fields we are not aware of.
	var src struct {
		Name            string          `json:"name"`
		TrackerPattern  string          `json:"trackerPattern"`
		TrackerDomains  []string        `json:"trackerDomains"`
		Conditions      json.RawMessage `json:"conditions"`
		IntervalSeconds int             `json:"intervalSeconds"`
		Description     string          `json:"_description"`
	}
	if err := json.Unmarshal(r.Raw, &src); err != nil {
		return nil, err
	}

	// Replace real tracker values with placeholders for sharing.
	// Trackers with "*" (all) are kept as-is — they're not personal.
	if src.TrackerPattern != "" && src.TrackerPattern != "*" {
		src.TrackerPattern = "tracker_1"
	}
	if len(src.TrackerDomains) > 0 {
		isWildcard := len(src.TrackerDomains) == 1 && src.TrackerDomains[0] == "*"
		if !isWildcard {
			src.TrackerDomains = []string{"tracker.xyz"}
		}
	}

	out := ruleFileOut{
		Slug:            slug,
		Description:     src.Description,
		Name:            src.Name,
		TrackerPattern:  src.TrackerPattern,
		TrackerDomains:  src.TrackerDomains,
		Conditions:      src.Conditions,
		IntervalSeconds: src.IntervalSeconds,
		SortOrder:       sortOrder,
	}

	// cfg.ReverseMappings is accepted but unused in v0.1 — see TODO above.
	_ = cfg.ReverseMappings

	return encodeRuleFile(out)
}

// encodeRuleFile writes a rule file in its published layout.
func encodeRuleFile(out ruleFileOut) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// jsonEqualExceptName compares two JSON byte slices for semantic equality after
// removing the top-level "name" field from both. Used to detect pure renames
// (where only the name changed) so they're not double-reported as Updated.
func jsonEqualExceptName(a, b []byte) bool {
	stripName := func(in []byte) []byte {
		var obj map[string]any
		if err := json.Unmarshal(in, &obj); err != nil {
			return in
		}
		delete(obj, "name")
		out, _ := json.Marshal(obj)
		return out
	}
	return jsonEqual(stripName(a), stripName(b))
}

// jsonEqual compares two JSON byte slices for semantic equality (ignores whitespace).
func jsonEqual(a, b []byte) bool {
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		return false
	}
	return deepEqualJSON(av, bv)
}

func deepEqualJSON(a, b any) bool {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, v := range av {
			if !deepEqualJSON(v, bv[k]) {
				return false
			}
		}
		return true
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !deepEqualJSON(av[i], bv[i]) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}

// backupFile moves a file into <repo>/backup/ with a date suffix.
// If multiple runs on the same day, appends -1, -2, etc.
func backupFile(src, backupsDir string) error {
	backupDir := backupsDir
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return err
	}
	base := filepath.Base(src)
	slug := strings.TrimSuffix(base, filepath.Ext(base))
	ext := filepath.Ext(base)
	date := time.Now().Format("2006-01-02")
	dst := filepath.Join(backupDir, fmt.Sprintf("%s-%s%s", slug, date, ext))
	for i := 1; ; i++ {
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			break
		}
		dst = filepath.Join(backupDir, fmt.Sprintf("%s-%s-%d%s", slug, date, i, ext))
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	// #nosec G703 -- dst is <backups_dir>/<file>, where the file name came through RuleFilename, which strips path separators.
	return os.WriteFile(dst, data, 0o644)
}

// orphanEntriesByName returns, per rule file, the state entry for this
// instance whose rule id Qui no longer serves. Used to recognise a rule
// that was deleted and created again, so it keeps its slug and its file
// instead of being archived and re-added under a "-2" slug.
//
// The key is the file name a rule resolves to rather than the rule name,
// because the file is what the two halves of an export collide on. Names
// that differ only in characters RuleFilename strips therefore still match.
//
// Deliberately conservative: rules the user excluded keep their state and
// their reserved slug, entries recorded under a different category (or
// under none, which legacy state has) belong to another path, and a file
// that matches more than one dead entry is dropped rather than guessed at.
func orphanEntriesByName(state *MaintainerState, inst ExportInstance, rules []Automation) map[string]int {
	live := make(map[int]bool, len(rules))
	for _, r := range rules {
		live[r.ID] = true
	}
	found := map[string][]int{}
	for _, quiID := range state.SortedRuleIDs(inst.QuiInstanceID) {
		if live[quiID] || state.IsExcluded(inst.QuiInstanceID, quiID) {
			continue
		}
		entry, _ := state.Lookup(inst.QuiInstanceID, quiID)
		if entry == nil || entry.LastName == "" || entry.Slug == "" {
			continue
		}
		if entry.Category != inst.Category {
			continue
		}
		key := RuleFilename(entry.LastName)
		found[key] = append(found[key], quiID)
	}
	out := make(map[string]int, len(found))
	for key, ids := range found {
		if len(ids) == 1 {
			out[key] = ids[0]
		}
	}
	return out
}

// recreatedFrom resolves the dead state entry a rule is the recreation of,
// or nil when there is none.
func recreatedFrom(state *MaintainerState, inst ExportInstance, recreatable map[string]int, r Automation) (*RuleStateEntry, int) {
	oldID, ok := recreatable[RuleFilename(r.Name)]
	if !ok {
		return nil, 0
	}
	old, found := state.Lookup(inst.QuiInstanceID, oldID)
	if !found || old == nil {
		return nil, 0
	}
	return old, oldID
}

// CleanBackups deletes backup files older than retentionDays.
func CleanBackups(backupsDir string, retentionDays int) (int, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	backupDir := backupsDir
	entries, err := os.ReadDir(backupDir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	count := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			if err := os.Remove(filepath.Join(backupDir, e.Name())); err == nil {
				count++
			}
		}
	}
	return count, nil
}

// computeChangedFields returns which top-level JSON keys differ between
// two rule files. Used to give the user context on what changed.
func computeChangedFields(oldJSON, newJSON []byte) []string {
	changes := computeFieldChanges(oldJSON, newJSON)
	if len(changes) == 0 {
		return nil
	}
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.Field)
	}
	return out
}

// computeFieldChanges returns the differing top-level keys with their
// values rendered for display. Ordering is alphabetical by field so a
// preview reads the same way twice.
func computeFieldChanges(oldJSON, newJSON []byte) []FieldChange {
	var oldMap, newMap map[string]any
	if json.Unmarshal(oldJSON, &oldMap) != nil || json.Unmarshal(newJSON, &newMap) != nil {
		return nil
	}
	// Check all keys in both maps.
	allKeys := map[string]bool{}
	for k := range oldMap {
		allKeys[k] = true
	}
	for k := range newMap {
		allKeys[k] = true
	}
	var changed []FieldChange
	for k := range allKeys {
		if k == "_slug" || k == "_description" {
			continue // internal fields, not interesting to user
		}
		oldVal, oldOk := oldMap[k]
		newVal, newOk := newMap[k]
		switch {
		case !oldOk && newOk:
			changed = append(changed, FieldChange{Field: "+" + k, New: displayValue(newVal)})
		case oldOk && !newOk:
			changed = append(changed, FieldChange{Field: "-" + k, Old: displayValue(oldVal)})
		case !deepEqualJSON(oldVal, newVal):
			c := FieldChange{Field: k, Old: displayValue(oldVal), New: displayValue(newVal)}
			if c.Old == "" && c.New == "" {
				// A nested block. Naming it is all the one-line form can
				// honestly do, so the reader gets the detail instead.
				c.Details = diffValueLines(oldVal, newVal)
			}
			changed = append(changed, c)
		}
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].Field < changed[j].Field })
	return changed
}

// displayValueMaxLen keeps a preview line readable. Anything longer is
// shown as the field name alone rather than a wall of JSON.
const displayValueMaxLen = 40

// displayValue renders a JSON value for a one-line preview, or returns
// an empty string when it has no short form. Nested objects and long
// lists deliberately have none: naming the field is honest, inventing a
// summary of a condition tree is not.
func displayValue(v any) string {
	switch t := v.(type) {
	case nil:
		return "none"
	case bool:
		return strconv.FormatBool(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case string:
		if t == "" {
			return "empty"
		}
		if len(t) > displayValueMaxLen {
			return ""
		}
		return t
	case []any:
		parts := make([]string, 0, len(t))
		total := 0
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return ""
			}
			total += len(s) + 2
			if total > displayValueMaxLen {
				return ""
			}
			parts = append(parts, s)
		}
		if len(parts) == 0 {
			return "empty"
		}
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

func sortDiffSlices(d *ExportDiff) {
	sortByCategorySlug := func(s []DiffEntry) {
		sort.Slice(s, func(i, j int) bool {
			if s[i].Category != s[j].Category {
				return s[i].Category < s[j].Category
			}
			return s[i].Slug < s[j].Slug
		})
	}
	sortByCategorySlug(d.Added)
	sortByCategorySlug(d.Updated)
	sortByCategorySlug(d.Removed)
	sortByCategorySlug(d.Renamed)
	sortByCategorySlug(d.Moved)
	sort.Slice(d.Incoming, func(i, j int) bool {
		a, b := d.Incoming[i], d.Incoming[j]
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		return a.File < b.File
	})
}
