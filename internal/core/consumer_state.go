package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ConsumerState lives in the state directory (Paths().State) as
// consumer.state.json, next to maintainer.state.json.
// Holds everything the Sync tab needs to know across restarts: which
// repos are subscribed, which local rule maps to which Qui rule, and
// per-rule user overrides.
type ConsumerState struct {
	mu            sync.RWMutex                      `json:"-"`
	Version       int                               `json:"version"`
	Subscriptions map[string]*SubscriptionStateData `json:"subscriptions"`
}

// SubscriptionStateData is one tracked git repo.
// Skip status lives per-rule in Rules[path].LinkedAction == "skip" —
// no separate Skipped list to keep in sync.
type SubscriptionStateData struct {
	URL         string                       `json:"url"`
	Branch      string                       `json:"branch"`
	Auth        SubscriptionAuth             `json:"auth"`
	AddedAt     time.Time                    `json:"added_at"`
	LastPullSHA string                       `json:"last_pull_sha,omitempty"`
	LastPullAt  time.Time                    `json:"last_pull_at,omitempty"`
	Rules       map[string]*SubRuleStateData `json:"rules,omitempty"`
	// TargetInstanceID is the Qui instance auto-sync applies to.
	// Set when user first runs Plan and picks an instance; persisted
	// so auto-sync knows where to write without user interaction.
	TargetInstanceID int `json:"target_instance_id,omitempty"`
	// TargetCategory filters which repo rules auto-sync considers.
	// Empty string = all categories.
	TargetCategory string `json:"target_category,omitempty"`
}

// SubscriptionAuth mirrors GitAuth but is the persisted, on-disk form.
// Token is never stored here — only the path to the key/token file.
type SubscriptionAuth struct {
	Mode      GitAuthMode `json:"mode"`
	KeyFile   string      `json:"key_file,omitempty"`   // ssh_deploy_key
	TokenFile string      `json:"token_file,omitempty"` // token mode — read at apply time
}

// SubRuleStateData is one rule's mapping, remembered across applies so
// the user's linking decisions persist.
type SubRuleStateData struct {
	// QuiInstanceID the rule is applied to, or GlobalID for a Global
	// rule. 0 until first plan+apply.
	QuiInstanceID int `json:"qui_instance_id,omitempty"`
	// QuiRuleID is Qui's server-assigned id. 0 for create_new before first apply.
	QuiRuleID int `json:"qui_rule_id,omitempty"`
	// LinkedAction: "create_new", "update_existing", or "skip".
	LinkedAction string `json:"linked_action,omitempty"`
	// AppliedSHA is the SHA of the upstream file at the last successful
	// apply. Used for the rule status only when AppliedInputHash is
	// empty (state written before v0.7.0).
	AppliedSHA string    `json:"applied_sha,omitempty"`
	AppliedAt  time.Time `json:"applied_at,omitempty"`
	// AppliedInputHash covers everything qui-sync applied from its own
	// side at the last apply: the repo rule with the user's
	// customization merged in, and the sort-order override. A different
	// hash now means there is something new to apply.
	AppliedInputHash string `json:"applied_input_hash,omitempty"`
	// QuiHash is the hash of the rule as Qui stored it right after
	// qui-sync last wrote it, without preserved and server fields
	// (ManagedRuleHash). A live rule with another hash was changed in
	// Qui since. Empty means unknown: nothing is reported as changed.
	QuiHash string `json:"qui_hash,omitempty"`
	// QuiSortOrder is the sortOrder Qui held right after qui-sync last
	// wrote the rule. sortOrder is left out of QuiHash: Qui renumbers
	// every rule when the user reorders them, so a new value here is
	// taken over as SortOrderOverride instead of reported as a change.
	QuiSortOrder *int `json:"qui_sort_order,omitempty"`
	// SortOrderOverride: user-picked priority. Nil means "use repo's value".
	SortOrderOverride *int `json:"sort_order_override,omitempty"`
	// PreservedFields: which Qui-rule fields never get overwritten on update.
	// Defaults to DefaultPreservedFields() when the entry is first written.
	PreservedFields []string `json:"preserved_fields,omitempty"`
	// AutoSync: when true, the background worker applies this rule
	// automatically on each pull that detects changes. When false
	// (default), the rule requires manual Plan + Apply.
	AutoSync bool `json:"auto_sync,omitempty"`
	// DeactivatedBecauseRemoved: set true when auto-sync (or a manual
	// Deactivate-now click) flipped the Qui rule's `enabled` field to
	// false because the maintainer removed the file from the repo. We
	// remember this for two reasons:
	//
	//   1. Idempotency — without it, every subsequent auto-sync tick
	//      would try to deactivate the rule again (already-false → noop
	//      from Qui's side, but pointless network traffic and notifs).
	//   2. Re-add policy — if the maintainer re-adds the rule later
	//      (mistake recovery or intentional restore), Plan can surface
	//      it as "Deactivated by qui-sync — manually re-enable if you
	//      want it active again", mirroring the conservative "new rules
	//      are never auto-applied" rule. User stays in control.
	DeactivatedBecauseRemoved bool `json:"deactivated_because_removed,omitempty"`
	// Customizing: user has turned on the per-rule Customize toggle.
	// When true, the UI shows the Detect-changes button + Open-in-Qui
	// deep-link, and pauses overwriting auto-sync of structural fields
	// for the rule (auto-preserved scalars still merge normally).
	// Toggling OFF cascades to deleting any stored customization file
	// for this rule.
	Customizing bool `json:"customizing,omitempty"`
	// FromCategory is the repo folder the rule was in before the
	// maintainer moved it to or from the Global folder. A subscription to
	// one folder keeps following a rule that left it this way.
	FromCategory string `json:"from_category,omitempty"`
}

// DefaultPreservedFields lists the user-owned rule fields that survive
// an update-existing apply. This list is the default baked into every
// new rule entry.
func DefaultPreservedFields() []string {
	return []string{
		"trackerPattern",
		"trackerDomains",
		"intervalSeconds",
		"freeSpaceSource",
		"enabled",
		"dryRun",
		"notify",
	}
}

func consumerStatePath(stateDir string) string {
	return filepath.Join(stateDir, "consumer.state.json")
}

// LoadConsumerState reads consumer.state.json. Returns an empty state
// if the file doesn't exist yet (fresh install).
func LoadConsumerState(repoDir string) (*ConsumerState, error) {
	path := consumerStatePath(repoDir)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &ConsumerState{Version: StateVersion, Subscriptions: map[string]*SubscriptionStateData{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read consumer state: %w", err)
	}
	var s ConsumerState
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse consumer state: %w", err)
	}
	if err := checkStateVersion(path, s.Version); err != nil {
		return nil, err
	}
	if s.Subscriptions == nil {
		s.Subscriptions = map[string]*SubscriptionStateData{}
	}
	if s.Version == 0 {
		s.Version = 1
	}
	return &s, nil
}

// Save writes state atomically (tmp + rename).
func (s *ConsumerState) Save(repoDir string) error {
	path := consumerStatePath(repoDir)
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

// Subscription returns the data for a given slug, creating an empty entry
// on first access. Caller must hold the write lock if using the result
// for mutation; for reads, prefer SubscriptionSnapshot.
func (s *ConsumerState) Subscription(slug string) *SubscriptionStateData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.subscriptionLocked(slug)
}

func (s *ConsumerState) subscriptionLocked(slug string) *SubscriptionStateData {
	sub := s.Subscriptions[slug]
	if sub == nil {
		sub = &SubscriptionStateData{
			AddedAt: time.Now().UTC(),
			Rules:   map[string]*SubRuleStateData{},
		}
		s.Subscriptions[slug] = sub
	}
	if sub.Rules == nil {
		sub.Rules = map[string]*SubRuleStateData{}
	}
	return sub
}

// SubscriptionSnapshot returns a deep-enough copy of one subscription's
// state so callers can read without holding the lock during iteration.
func (s *ConsumerState) SubscriptionSnapshot(slug string) *SubscriptionStateData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.Subscriptions[slug]
	if src == nil {
		return nil
	}
	cp := *src
	cp.Rules = make(map[string]*SubRuleStateData, len(src.Rules))
	for k, v := range src.Rules {
		if v == nil {
			continue
		}
		rc := *v
		cp.Rules[k] = &rc
	}
	return &cp
}

// ListSubscriptionSlugs returns configured slugs in deterministic order.
func (s *ConsumerState) ListSubscriptionSlugs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.Subscriptions))
	for k := range s.Subscriptions {
		out = append(out, k)
	}
	// Caller can sort if needed — json map iteration is random, but
	// the Save path uses json.MarshalIndent which sorts by key.
	return out
}

// AddSubscription registers a new subscription. Returns an error if
// slug already exists. The rest of the fields (LastPull*, Rules) start
// empty. targetCategory empty = "all categories"; targetInstanceID 0
// = "no default" (user has to pick on first Plan).
func (s *ConsumerState) AddSubscription(slug, url, branch string, auth SubscriptionAuth, targetCategory string, targetInstanceID int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.Subscriptions[slug]; exists {
		return fmt.Errorf("subscription %q already exists", slug)
	}
	s.Subscriptions[slug] = &SubscriptionStateData{
		URL:              url,
		Branch:           branch,
		Auth:             auth,
		AddedAt:          time.Now().UTC(),
		TargetCategory:   targetCategory,
		TargetInstanceID: targetInstanceID,
		Rules:            map[string]*SubRuleStateData{},
	}
	return nil
}

// UpdateSubscription updates the editable fields of an existing
// subscription in place. Slug is immutable (it's the clone-dir name).
// URL change is allowed but the caller is responsible for invalidating
// the on-disk clone if the new URL points elsewhere.
func (s *ConsumerState) UpdateSubscription(slug, url, branch string, auth SubscriptionAuth, targetCategory string, targetInstanceID int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, exists := s.Subscriptions[slug]
	if !exists {
		return fmt.Errorf("subscription %q not found", slug)
	}
	sub.URL = url
	sub.Branch = branch
	sub.Auth = auth
	sub.TargetCategory = targetCategory
	sub.TargetInstanceID = targetInstanceID
	return nil
}

// RemoveSubscription deletes a subscription from state. Callers are
// responsible for cleaning up the clone directory + auth key files.
func (s *ConsumerState) RemoveSubscription(slug string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.Subscriptions[slug]; !exists {
		return false
	}
	delete(s.Subscriptions, slug)
	return true
}

// SetRuleDecision records the user's per-rule plan decision. Creates the
// rule entry if missing. action must be one of: create_new, update_existing,
// skip. qui_rule_id is required for update_existing, ignored otherwise.
func (s *ConsumerState) SetRuleDecision(slug, repoPath string, instanceID, quiRuleID int, action string, sortOverride *int) error {
	switch action {
	case "create_new", "update_existing", "skip":
	default:
		return fmt.Errorf("invalid action %q", action)
	}
	if action == "update_existing" && quiRuleID == 0 {
		return fmt.Errorf("update_existing requires qui_rule_id")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	r := sub.Rules[repoPath]
	if r == nil {
		r = &SubRuleStateData{PreservedFields: DefaultPreservedFields()}
		sub.Rules[repoPath] = r
	}
	// Skip keeps the link and its hashes. Including the rule again
	// then returns to the same Qui rule with its baseline intact, so an
	// edit made in Qui still shows as one instead of being overwritten.
	if action == "skip" && r.QuiRuleID != 0 && (r.QuiInstanceID == instanceID || r.QuiInstanceID == 0) {
		r.QuiInstanceID = instanceID
		r.LinkedAction = action
		return nil
	}
	// The stored hashes describe the rule this entry was linked to.
	// Linked somewhere else now, they mean nothing: clear them, so the
	// rule shows as an update for its new Qui rule.
	if r.QuiInstanceID != instanceID || r.QuiRuleID != quiRuleID {
		r.AppliedSHA = ""
		r.AppliedInputHash = ""
		r.QuiHash = ""
		r.QuiSortOrder = nil
	}
	r.QuiInstanceID = instanceID
	r.QuiRuleID = quiRuleID
	r.LinkedAction = action
	r.SortOrderOverride = sortOverride
	return nil
}

// SkipWithoutLink skips a rule and forgets the Qui rule it was linked to.
// Including it again starts over, with a match by name.
func (s *ConsumerState) SkipWithoutLink(slug, repoPath string, target int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.ruleLocked(slug, repoPath)
	if r == nil {
		return
	}
	r.QuiInstanceID = target
	r.QuiRuleID = 0
	r.LinkedAction = "skip"
	r.AppliedSHA = ""
	r.AppliedInputHash = ""
	r.QuiHash = ""
	r.QuiSortOrder = nil
	r.SortOrderOverride = nil
}

// RelinkRule points a rule entry at a new Qui rule id when the rule it
// was linked to is gone and the same rule exists under newID. Unlike
// SetRuleDecision it keeps the content hashes: they still describe this
// rule. The Qui sort-order baseline is dropped (see below). It does nothing (and returns false) unless the entry still links
// to oldID, so a decision the user made meanwhile is not overwritten.
func (s *ConsumerState) RelinkRule(slug, repoPath string, oldID, newID int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.ruleLocked(slug, repoPath)
	if r == nil || r.LinkedAction != "update_existing" || r.QuiRuleID != oldID || newID == 0 {
		return false
	}
	r.QuiRuleID = newID
	// The restored rule's sortOrder is whatever the backup held, not a
	// reorder the user made in Qui; don't adopt it as an override.
	r.QuiSortOrder = nil
	return true
}

// FollowToGlobal records that a linked rule was moved to Global in Qui,
// where it keeps its id. The hashes still describe the rule. The
// sort-order baseline is kept on purpose: the rule has a new place among
// the Global rules, and the next plan takes that over like any other
// reorder made in Qui. Returns false unless the entry still links to id
// on an instance.
func (s *ConsumerState) FollowToGlobal(slug, repoPath string, id int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.ruleLocked(slug, repoPath)
	if r == nil || r.LinkedAction != "update_existing" || r.QuiRuleID != id || r.QuiInstanceID == GlobalID {
		return false
	}
	r.QuiInstanceID = GlobalID
	return true
}

// MoveRuleEntry gives a rule's entry a new repo path, after the
// maintainer moved the file to another folder. Everything the entry
// remembers (link, hashes, Auto, Customize) follows the rule. Returns
// false when there is no entry to move or the new path already has a
// decision for instanceID or the Global rules.
func (s *ConsumerState) MoveRuleEntry(slug, from, to string, instanceID int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.ruleLocked(slug, from)
	if r == nil || from == to {
		return false
	}
	if taken := s.ruleLocked(slug, to); entryInPlan(taken, instanceID) && taken.LinkedAction != "" {
		return false
	}
	if r.FromCategory == "" {
		r.FromCategory, _, _ = strings.Cut(from, "/")
	}
	r.DeactivatedBecauseRemoved = false
	sub := s.Subscriptions[slug]
	sub.Rules[to] = r
	delete(sub.Rules, from)
	return true
}

// SetRuleTarget records that a rule now lives somewhere else in Qui
// under the same id, without the priority it had where it was. The
// content hashes are kept.
func (s *ConsumerState) SetRuleTarget(slug, repoPath string, target int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.ruleLocked(slug, repoPath); r != nil && r.QuiInstanceID != target {
		r.QuiInstanceID = target
		r.SortOrderOverride = nil
		r.QuiSortOrder = nil
	}
}

// SetTargetInstanceID atomically sets the apply-target instance for a
// subscription. Replaces the old pattern of `state.Subscription(slug)`
// (snapshot copy with inner-lock release) followed by direct field
// mutation, which leaked into a real data race against any concurrent
// writer holding the state lock. Holding the write lock end-to-end
// keeps reads + writes on Subscription pointers consistent.
//
// Silent no-op when the slug doesn't exist — callers that need a
// specific error should check Subscription presence first.
func (s *ConsumerState) SetTargetInstanceID(slug string, instanceID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.Subscriptions[slug]
	if !ok || sub == nil {
		return
	}
	sub.TargetInstanceID = instanceID
}

// SetRuleAutoSync sets the auto-sync flag on an existing rule. Used by
// ApplySync to record the user's "stage Auto on Apply" choice from the
// Plan view, and by the inline auto-sync toggle endpoint for rules
// that are already in state. Returns false when the rule isn't in
// state so callers can map that to a 404 — auto-sync only makes sense
// for rules with a recorded link.
func (s *ConsumerState) SetRuleAutoSync(slug, repoPath string, autoSync bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	if sub == nil {
		return false
	}
	r := sub.Rules[repoPath]
	if r == nil {
		return false
	}
	r.AutoSync = autoSync
	return true
}

// SetRuleCustomizing flips the per-rule Customize toggle. Returns
// false when the rule isn't yet in state — Customize only makes
// sense for rules with a recorded subscription mapping. The handler
// is responsible for the storage-side cascade (delete customization
// file on toggle-off).
func (s *ConsumerState) SetRuleCustomizing(slug, repoPath string, customizing bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	if sub == nil {
		return false
	}
	r := sub.Rules[repoPath]
	if r == nil {
		return false
	}
	r.Customizing = customizing
	return true
}

// MarkDeactivatedBecauseRemoved flips the per-rule flag that prevents
// auto-sync from retrying a deactivate on every tick after the first
// successful run. Returns false when the rule has no state entry — the
// caller should treat that as "nothing to mark, surface no error".
//
// The companion ClearDeactivatedBecauseRemoved is called from the Plan
// flow when the maintainer re-adds a previously-removed rule and the
// user manually re-applies it — restores the rule to "normal" state so
// future removals re-trigger the same flow.
func (s *ConsumerState) MarkDeactivatedBecauseRemoved(slug, repoPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	r := sub.Rules[repoPath]
	if r == nil {
		return false
	}
	r.DeactivatedBecauseRemoved = true
	return true
}

// ClearDeactivatedBecauseRemoved removes the marker. Called when a
// previously-removed rule re-appears in the repo and the user manually
// re-applies it — from that point on, the rule is "live" again, and a
// future removal should re-trigger the standard Removed flow.
func (s *ConsumerState) ClearDeactivatedBecauseRemoved(slug, repoPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	r := sub.Rules[repoPath]
	if r == nil {
		return false
	}
	r.DeactivatedBecauseRemoved = false
	return true
}

// RecordApply stamps the applied_sha and time on a rule after a successful
// create or update. Called by the sync engine; not exposed via API.
func (s *ConsumerState) RecordApply(slug, repoPath string, quiRuleID int, appliedSHA string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	r := sub.Rules[repoPath]
	if r == nil {
		r = &SubRuleStateData{PreservedFields: DefaultPreservedFields()}
		sub.Rules[repoPath] = r
	}
	if quiRuleID > 0 {
		r.QuiRuleID = quiRuleID
	}
	r.AppliedSHA = appliedSHA
	r.AppliedAt = time.Now().UTC()
}

// RecordApplyInput stores the input hash of a successful apply.
func (s *ConsumerState) RecordApplyInput(slug, repoPath, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.ruleLocked(slug, repoPath); r != nil {
		r.AppliedInputHash = inputHash
	}
}

// SetRuleQuiHash stores the baseline that later "changed in Qui"
// checks compare against: the rule's ManagedRuleHash and its sortOrder
// as Qui holds them now. An empty hash clears the baseline. Returns
// false when the rule has no state entry.
func (s *ConsumerState) SetRuleQuiHash(slug, repoPath, hash string, sortOrder *int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.ruleLocked(slug, repoPath)
	if r == nil {
		return false
	}
	r.QuiHash = hash
	r.QuiSortOrder = nil
	if hash != "" && sortOrder != nil {
		v := *sortOrder
		r.QuiSortOrder = &v
	}
	return true
}

// AdoptQuiSortOrder takes a sortOrder the user set in Qui (by
// reordering rules there) as the rule's sort-order override. When
// inputHash is not empty it becomes the applied input hash, so the
// adopted value does not count as something new to apply.
func (s *ConsumerState) AdoptQuiSortOrder(slug, repoPath string, sortOrder int, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.ruleLocked(slug, repoPath)
	if r == nil {
		return
	}
	v, q := sortOrder, sortOrder
	r.SortOrderOverride = &v
	r.QuiSortOrder = &q
	if inputHash != "" {
		r.AppliedInputHash = inputHash
	}
}

// ruleLocked returns a rule's state entry, or nil. Unlike
// subscriptionLocked it never creates anything. Caller holds s.mu.
func (s *ConsumerState) ruleLocked(slug, repoPath string) *SubRuleStateData {
	sub := s.Subscriptions[slug]
	if sub == nil {
		return nil
	}
	return sub.Rules[repoPath]
}

// RecordPull stamps last-pull metadata after a successful fetch.
func (s *ConsumerState) RecordPull(slug, sha string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subscriptionLocked(slug)
	sub.LastPullSHA = sha
	sub.LastPullAt = time.Now().UTC()
}
