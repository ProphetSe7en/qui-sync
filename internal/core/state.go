package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
)

// MaintainerState maps Qui instance IDs and rule IDs to stable slugs.
// Lives at <state_dir>/maintainer.state.json, which Config.Paths puts
// next to the share repository rather than inside it: with the default
// /data/repo as the repository, the file is /data/state/maintainer.state.json.
//
// All public methods are safe for concurrent use. The CLI is single-threaded
// so the mutex is a no-op cost, but the HTTP server has overlapping requests
// (e.g. GET /api/rules during POST /api/export/run).
type MaintainerState struct {
	mu        sync.RWMutex                  `json:"-"`
	Version   int                           `json:"version"`
	Instances map[string]*InstanceStateData `json:"instances"`
	// ExcludedRules[instanceID][ruleID] = true marks rules the user has
	// opted out of exporting. Excluded rules are skipped entirely — not
	// shown as Added/Updated/Removed, not written to disk, not logged
	// in the changelog. Toggling exclude off resumes normal processing.
	ExcludedRules map[string]map[string]bool `json:"excluded_rules,omitempty"`
	// ExcludedInstances[instanceID] = true skips an entire instance from
	// export, including any new rules that appear in Qui afterwards.
	// Takes precedence over per-rule excludes.
	ExcludedInstances map[string]bool `json:"excluded_instances,omitempty"`
	// SortOrderOverrides[instanceID][ruleID] = intended sort order for
	// the exported file. Used to override Qui's sortOrder at export
	// without touching Qui itself. Maintainer's Qui is never modified.
	SortOrderOverrides map[string]map[string]int `json:"sort_order_overrides,omitempty"`
}

type InstanceStateData struct {
	// Rules keyed by Qui rule ID (as string) → slug + last-known name.
	Rules map[string]*RuleStateEntry `json:"rules"`
}

type RuleStateEntry struct {
	Slug     string `json:"slug"`
	LastName string `json:"last_name"`
	Category string `json:"category"`
	// PublishedHash is the content hash of the rule file as export last
	// wrote it, or found it already matching Qui. Export compares the
	// file in the repository against it to tell a change made in Qui
	// from a change that reached the repository some other way, such as
	// a merged pull request. Empty for state from before it existed.
	PublishedHash string `json:"published_hash,omitempty"`
}

// StateVersion is the newest state file format this build reads. Raise
// it when a change would be lost or misread by an older build; an older
// build then refuses the file instead of rewriting it without the
// fields it does not know.
//
// 2: rules linked to GlobalID. An older build takes such a rule for one
// it has never seen and creates it again on an instance.
const StateVersion = 2

// ErrStateTooNew is returned for a state file written by a newer
// qui-sync. Going back to an older version is only safe with the state
// files from before the upgrade.
var ErrStateTooNew = errors.New("state file is from a newer qui-sync")

func checkStateVersion(path string, v int) error {
	if v > StateVersion {
		return fmt.Errorf("%w: %s is format %d, this version reads up to %d. Update qui-sync, or replace it with the copy the upgrade kept next to it (%s.v%d.bak). The file was not changed", ErrStateTooNew, path, v, StateVersion, filepath.Base(path), StateVersion)
	}
	return nil
}

// writeStateFile writes a state file atomically (tmp + rename). When the
// file on disk is an older format (prevVersion below StateVersion), it
// is first kept as <file>.v<prevVersion>.bak, so a downgrade has the
// file its version can read. An existing .bak is never overwritten.
// stateFileLocks serialise saves of one state file. A save holds it from
// building the JSON to the rename, so two saves cannot interleave their
// writes or land in the wrong order (an older snapshot last).
var (
	stateFileLocksMu sync.Mutex
	stateFileLocks   = map[string]*sync.Mutex{}
)

func lockStateFile(path string) func() {
	stateFileLocksMu.Lock()
	m, ok := stateFileLocks[path]
	if !ok {
		m = &sync.Mutex{}
		stateFileLocks[path] = m
	}
	stateFileLocksMu.Unlock()
	m.Lock()
	return m.Unlock
}

func writeStateFile(path string, data []byte, prevVersion int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if prevVersion < StateVersion {
		bak := fmt.Sprintf("%s.v%d.bak", path, prevVersion)
		if old, err := os.ReadFile(path); err == nil {
			if _, err := os.Stat(bak); os.IsNotExist(err) {
				if err := os.WriteFile(bak, old, 0o644); err != nil {
					return fmt.Errorf("keep %s before upgrading it: %w", filepath.Base(path), err)
				}
			}
		}
	}
	// A temp file of its own, so even a writer outside the lock (an
	// older build sharing the directory) cannot write into this one.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// LoadMaintainerState reads state from repoDir. Returns an empty state if missing.
func LoadMaintainerState(repoDir string) (*MaintainerState, error) {
	path := maintainerStatePath(repoDir)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &MaintainerState{Version: StateVersion, Instances: map[string]*InstanceStateData{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var s MaintainerState
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse state: %w", err)
	}
	if err := checkStateVersion(path, s.Version); err != nil {
		return nil, err
	}
	if s.Instances == nil {
		s.Instances = map[string]*InstanceStateData{}
	}
	if s.Version == 0 {
		s.Version = 1
	}
	return &s, nil
}

// Save writes state atomically (write to tmp, rename).
func (s *MaintainerState) Save(repoDir string) error {
	path := maintainerStatePath(repoDir)
	defer lockStateFile(path)()
	// Written by this build, so it is this build's format.
	s.mu.Lock()
	prev := s.Version
	s.Version = StateVersion
	data, err := json.MarshalIndent(s, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return writeStateFile(path, data, prev)
}

// Instance returns (or creates) the state for a given Qui instance.
// Only use this when you're about to write to the instance. For reads,
// prefer instanceOrEmpty. Caller must hold the write lock.
func (s *MaintainerState) instanceLocked(quiInstanceID int) *InstanceStateData {
	key := strconv.Itoa(quiInstanceID)
	if s.Instances[key] == nil {
		s.Instances[key] = &InstanceStateData{Rules: map[string]*RuleStateEntry{}}
	}
	if s.Instances[key].Rules == nil {
		s.Instances[key].Rules = map[string]*RuleStateEntry{}
	}
	return s.Instances[key]
}

// Instance is the public, lock-acquiring variant for callers that want to
// iterate a specific instance's rules. The returned slice is a snapshot.
func (s *MaintainerState) Instance(quiInstanceID int) *InstanceStateData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instanceLocked(quiInstanceID)
}

// instanceOrEmptyLocked returns the instance state read-only — never creates.
// Caller must hold the read lock.
func (s *MaintainerState) instanceOrEmptyLocked(quiInstanceID int) *InstanceStateData {
	key := strconv.Itoa(quiInstanceID)
	if s.Instances[key] == nil {
		return &InstanceStateData{Rules: map[string]*RuleStateEntry{}}
	}
	if s.Instances[key].Rules == nil {
		return &InstanceStateData{Rules: map[string]*RuleStateEntry{}}
	}
	return s.Instances[key]
}

// AllSlugsInInstance returns the set of slugs currently known for an instance.
// Useful for collision-free slug generation. Read-only.
func (s *MaintainerState) AllSlugsInInstance(quiInstanceID int) map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	taken := map[string]bool{}
	for _, r := range s.instanceOrEmptyLocked(quiInstanceID).Rules {
		taken[r.Slug] = true
	}
	return taken
}

// Lookup finds the slug previously assigned to a Qui rule ID. Read-only.
// Returns a copy so callers can't mutate the stored entry.
func (s *MaintainerState) Lookup(quiInstanceID, quiRuleID int) (*RuleStateEntry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.instanceOrEmptyLocked(quiInstanceID).Rules[strconv.Itoa(quiRuleID)]
	if !ok || r == nil {
		return nil, false
	}
	cp := *r
	return &cp, true
}

// Assign records a slug for a given Qui rule ID.
func (s *MaintainerState) Assign(quiInstanceID, quiRuleID int, slug, name, category string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst := s.instanceLocked(quiInstanceID)
	key := strconv.Itoa(quiRuleID)
	hash := ""
	if old := inst.Rules[key]; old != nil && old.Category == category &&
		RuleFilename(old.LastName) == RuleFilename(name) {
		// Same file as before, so what was published there still holds.
		hash = old.PublishedHash
	}
	inst.Rules[key] = &RuleStateEntry{
		Slug:          slug,
		LastName:      name,
		Category:      category,
		PublishedHash: hash,
	}
}

// SetPublishedHash records what export published for a rule. A no-op
// when the rule has no entry. Reports whether anything changed.
func (s *MaintainerState) SetPublishedHash(quiInstanceID, quiRuleID int, hash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.instanceOrEmptyLocked(quiInstanceID).Rules[strconv.Itoa(quiRuleID)]
	if r == nil || r.PublishedHash == hash {
		return false
	}
	r.PublishedHash = hash
	return true
}

// ClearPublishedHashes forgets every recorded publish. Used after the
// local repository is reset to the remote, when the files no longer
// hold what export wrote and git history is the better reference.
func (s *MaintainerState) ClearPublishedHashes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, inst := range s.Instances {
		if inst == nil {
			continue
		}
		for _, r := range inst.Rules {
			if r != nil && r.PublishedHash != "" {
				r.PublishedHash = ""
				n++
			}
		}
	}
	return n
}

// Forget removes a Qui rule ID from state (used when rule was deleted in Qui).
func (s *MaintainerState) Forget(quiInstanceID, quiRuleID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst := s.instanceLocked(quiInstanceID)
	delete(inst.Rules, strconv.Itoa(quiRuleID))
}

// SortedRuleIDs returns the Qui rule IDs for an instance in deterministic order.
// Read-only.
func (s *MaintainerState) SortedRuleIDs(quiInstanceID int) []int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	inst := s.instanceOrEmptyLocked(quiInstanceID)
	ids := make([]int, 0, len(inst.Rules))
	for k := range inst.Rules {
		if n, err := strconv.Atoi(k); err == nil {
			ids = append(ids, n)
		}
	}
	sort.Ints(ids)
	return ids
}

// RenameCategory updates every rule entry in the given instance whose
// category matches oldCat to newCat. Used when the user renames the
// export folder via the UI. Returns the number of entries updated.
func (s *MaintainerState) RenameCategory(quiInstanceID int, oldCat, newCat string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst := s.Instances[strconv.Itoa(quiInstanceID)]
	if inst == nil {
		return 0
	}
	n := 0
	for _, entry := range inst.Rules {
		if entry != nil && entry.Category == oldCat {
			entry.Category = newCat
			n++
		}
	}
	return n
}

// IsExcluded reports whether the user has opted the (instance, rule) pair
// out of export. Read-only.
func (s *MaintainerState) IsExcluded(quiInstanceID, quiRuleID int) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if quiInstanceID == GlobalID {
		// Moving a rule to Global keeps its id. A rule the user keeps
		// private must not become shared that way, so leaving it out on
		// its old instance counts here too.
		for _, rules := range s.ExcludedRules {
			if rules[strconv.Itoa(quiRuleID)] {
				return true
			}
		}
		return s.onExcludedInstanceLocked(strconv.Itoa(quiRuleID))
	}
	return s.ExcludedRules[strconv.Itoa(quiInstanceID)][strconv.Itoa(quiRuleID)]
}

// onExcludedInstanceLocked reports whether a rule was last known on an
// instance that is left out as a whole.
func (s *MaintainerState) onExcludedInstanceLocked(ruleKey string) bool {
	for key, on := range s.ExcludedInstances {
		if inst := s.Instances[key]; on && inst != nil && key != strconv.Itoa(GlobalID) && inst.Rules[ruleKey] != nil {
			return true
		}
	}
	return false
}

// SetExcluded toggles exclusion. Passing false removes the entry so the
// on-disk state stays minimal.
func (s *MaintainerState) SetExcluded(quiInstanceID, quiRuleID int, excluded bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ExcludedRules == nil {
		s.ExcludedRules = map[string]map[string]bool{}
	}
	instKey := strconv.Itoa(quiInstanceID)
	ruleKey := strconv.Itoa(quiRuleID)
	if excluded {
		if s.ExcludedRules[instKey] == nil {
			s.ExcludedRules[instKey] = map[string]bool{}
		}
		s.ExcludedRules[instKey][ruleKey] = true
		return
	}
	for key, rules := range s.ExcludedRules {
		// A Global rule may be left out under its old instance, see
		// IsExcluded.
		if key != instKey && quiInstanceID != GlobalID {
			continue
		}
		delete(rules, ruleKey)
		if len(rules) == 0 {
			delete(s.ExcludedRules, key)
		}
	}
	if quiInstanceID == GlobalID {
		// Shared on its own from now on, whatever its old instance says.
		for key, on := range s.ExcludedInstances {
			if inst := s.Instances[key]; on && inst != nil && key != instKey {
				delete(inst.Rules, ruleKey)
			}
		}
	}
}

// IsInstanceExcluded reports whether an entire instance is opted out of export.
func (s *MaintainerState) IsInstanceExcluded(quiInstanceID int) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ExcludedInstances[strconv.Itoa(quiInstanceID)]
}

// SetInstanceExcluded toggles instance-level exclusion.
func (s *MaintainerState) SetInstanceExcluded(quiInstanceID int, excluded bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ExcludedInstances == nil {
		s.ExcludedInstances = map[string]bool{}
	}
	key := strconv.Itoa(quiInstanceID)
	if excluded {
		s.ExcludedInstances[key] = true
	} else {
		delete(s.ExcludedInstances, key)
	}
}

// ExcludedSnapshot returns a copy of the excluded-rules map for an instance.
// Useful for UI/API reads without racing on mutations.
func (s *MaintainerState) ExcludedSnapshot(quiInstanceID int) map[int]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[int]bool{}
	for key, rules := range s.ExcludedRules {
		// For the Global rules every instance counts, see IsExcluded.
		if key != strconv.Itoa(quiInstanceID) && quiInstanceID != GlobalID {
			continue
		}
		for k := range rules {
			if n, err := strconv.Atoi(k); err == nil {
				out[n] = true
			}
		}
	}
	if quiInstanceID == GlobalID {
		for key, on := range s.ExcludedInstances {
			inst := s.Instances[key]
			if !on || inst == nil || key == strconv.Itoa(GlobalID) {
				continue
			}
			for k := range inst.Rules {
				if n, err := strconv.Atoi(k); err == nil {
					out[n] = true
				}
			}
		}
	}
	return out
}

// SortOrderOverride returns (value, true) if the user has set a custom
// sortOrder for this rule, or (0, false) if Qui's value should flow through.
func (s *MaintainerState) SortOrderOverride(quiInstanceID, quiRuleID int) (int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	inst := s.SortOrderOverrides[strconv.Itoa(quiInstanceID)]
	if inst == nil {
		return 0, false
	}
	v, ok := inst[strconv.Itoa(quiRuleID)]
	return v, ok
}

// SetSortOrderOverride sets a custom export-time sortOrder.
func (s *MaintainerState) SetSortOrderOverride(quiInstanceID, quiRuleID, value int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.SortOrderOverrides == nil {
		s.SortOrderOverrides = map[string]map[string]int{}
	}
	instKey := strconv.Itoa(quiInstanceID)
	if s.SortOrderOverrides[instKey] == nil {
		s.SortOrderOverrides[instKey] = map[string]int{}
	}
	s.SortOrderOverrides[instKey][strconv.Itoa(quiRuleID)] = value
}

// ClearSortOrderOverride removes a custom sortOrder so Qui's value
// flows through at export time.
// ClearSortOrderOverridesForInstance drops every manual sort order on an
// instance, so its rules follow Qui's order again. Returns how many were
// removed, which is what the caller reports back to the user.
func (s *MaintainerState) ClearSortOrderOverridesForInstance(quiInstanceID int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	instKey := strconv.Itoa(quiInstanceID)
	n := len(s.SortOrderOverrides[instKey])
	if n == 0 {
		return 0
	}
	delete(s.SortOrderOverrides, instKey)
	return n
}

func (s *MaintainerState) ClearSortOrderOverride(quiInstanceID, quiRuleID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	instKey := strconv.Itoa(quiInstanceID)
	if s.SortOrderOverrides[instKey] == nil {
		return
	}
	delete(s.SortOrderOverrides[instKey], strconv.Itoa(quiRuleID))
	if len(s.SortOrderOverrides[instKey]) == 0 {
		delete(s.SortOrderOverrides, instKey)
	}
}

// RulesSnapshot returns a copy of the rules map for an instance.
// Use this instead of Instance().Rules when iterating outside a lock.
func (s *MaintainerState) RulesSnapshot(quiInstanceID int) map[string]RuleStateEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.instanceOrEmptyLocked(quiInstanceID).Rules
	out := make(map[string]RuleStateEntry, len(src))
	for k, v := range src {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

func maintainerStatePath(stateDir string) string {
	return filepath.Join(stateDir, "maintainer.state.json")
}
