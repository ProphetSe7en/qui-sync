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
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prophetse7en/qui-sync/internal/core/customize"
)

// firstBlockingConflict returns the first medium-or-high severity
// conflict from the apply pipeline, or nil if all conflicts (if any)
// are low/info severity. Low conflicts (anchor_gone with fallback,
// target_gone on Remove that's already absent) shouldn't block sync —
// apply still produced a usable effective tree. Medium+ conflicts
// (target_gone on Replace/Descend, value_drifted, type_changed,
// path_gone) require user review before we PUT to Qui.
//
// This is the v2 equivalent of the v0.5 "applied.Conflict
// is non-nil" check, which was binary. v2 has graded severity so we
// surface only the operator-blocking ones to NeedsReview.
func firstBlockingConflict(cs []customize.OpConflict) *customize.OpConflict {
	for i := range cs {
		s := cs[i].Severity
		if s == customize.SeverityMedium || s == customize.SeverityHigh {
			return &cs[i]
		}
	}
	return nil
}

// ---- Plan types (server → client) ----

// SyncPlan is the preview returned by PlanSync. UI renders the Rules
// table, the Removed list, and the Orphans list from this.
type SyncPlan struct {
	SubscriptionSlug string            `json:"subscription_slug"`
	QuiInstanceID    int               `json:"qui_instance_id"`
	SourceSHA        string            `json:"source_sha"` // HEAD SHA of the subscription clone
	Rules            []SyncPlanRule    `json:"rules"`
	Removed          []SyncPlanRemoved `json:"removed"`
	Orphans          []SyncPlanOrphan  `json:"orphans"`
	// GlobalUnavailable says why this Qui's Global rules cannot be used
	// (an older Qui, or an API key limited to certain instances). Empty
	// when they can, or when nothing in the plan needs them.
	GlobalUnavailable string `json:"global_unavailable,omitempty"`
}

// SyncPlanRule describes what Apply would do with one repo rule.
type SyncPlanRule struct {
	// RepoPath: "<category>/<slug>" as stored on disk, relative to rules/.
	RepoPath string `json:"repo_path"`
	Category string `json:"category"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	// Action: "create_new" | "update_existing" | "skip".
	// Derived from state (user's previous decision) or auto-suggested.
	Action string `json:"action"`
	// QuiRuleID is set when Action == update_existing.
	QuiRuleID int `json:"qui_rule_id,omitempty"`
	// QuiInstanceID is where the rule lives, or would be created: the
	// plan's instance, or GlobalID.
	QuiInstanceID int `json:"qui_instance_id"`
	// SharedAsGlobal: the maintainer shares it as a Global rule.
	SharedAsGlobal bool `json:"shared_as_global,omitempty"`
	// MovedFrom is the rule's previous repo path, for the moved
	// statuses.
	MovedFrom string `json:"moved_from,omitempty"`
	// SameGlobalID, with moved_to_global, is a Global rule the user
	// already has under the same name. Moving theirs would make two.
	SameGlobalID int `json:"same_global_id,omitempty"`
	// SameGlobalSkips is true when that Global rule is set not to run on
	// the plan's instance, so it cannot replace the rule there yet.
	SameGlobalSkips bool `json:"same_global_skips,omitempty"`
	// MaybeGlobal, with missing_in_qui: the Global rules cannot be read,
	// so the user may have moved the rule there instead of deleting it.
	MaybeGlobal bool `json:"maybe_global,omitempty"`
	// LinkSuggestion explains how the auto-match arrived at the action.
	LinkSuggestion SyncPlanSuggestion `json:"link_suggestion"`
	// SortOrder and its source (repo vs user override).
	SortOrder     int    `json:"sort_order"`
	SortOrderFrom string `json:"sort_order_from"` // "repo" | "override"
	// FromState is true if this action was remembered from a previous plan.
	FromState bool `json:"from_state"`
	// Relinked is true when the linked Qui rule was gone and this plan
	// linked the rule to the same rule under its new id.
	Relinked bool `json:"relinked,omitempty"`
	// AutoSync: true if the rule will be auto-applied on background pulls.
	// Only meaningful when FromState is true (must Apply manually first).
	AutoSync bool `json:"auto_sync"`
	// Customizing: true if the per-rule Customize toggle is ON. UI
	// uses this to show Detect-changes + Open-in-Qui affordances.
	Customizing bool `json:"customizing,omitempty"`
	// HasCustomization: true if a stored customization file exists for
	// this rule under <state>/customizations/<sub>/<slug>.json. Reflects
	// the OUTCOME of past Detect-changes captures, separate from the
	// toggle state — a rule can have Customizing=true but
	// HasCustomization=false (toggle ON, no Detect run yet) or
	// Customizing=false but HasCustomization=true (orphaned file —
	// extremely rare, would happen if state was hand-edited).
	HasCustomization bool `json:"has_customization,omitempty"`
	// Status is set for rules linked from state: one of the
	// RuleStatus* values. Empty for new and name-matched rules.
	Status string `json:"status,omitempty"`
	// Conflict explains a needs_review status.
	Conflict *CustomizeConflict `json:"conflict,omitempty"`
}

// Rule statuses, worked out by PlanSync for rules linked from state.
//
// "Our side" is the repo rule with the user's customization merged in,
// plus the sort-order override. "Qui" is the live rule without
// preserved and server fields.
const (
	// Nothing changed on either side since the last apply.
	RuleStatusUpToDate = "up_to_date"
	// Our side changed, Qui did not: safe to apply.
	RuleStatusUpdateAvailable = "update_available"
	// Qui changed, our side did not. Auto-sync leaves the rule alone.
	RuleStatusChangedInQui = "changed_in_qui"
	// Both changed. Auto-sync leaves the rule alone.
	RuleStatusUpdateAndChanged = "update_and_changed"
	// The linked rule is gone from Qui.
	RuleStatusMissingInQui = "missing_in_qui"
	// The stored customization cannot be read or applied.
	RuleStatusNeedsReview = "needs_review"
	// The maintainer moved the rule into the Global folder, and the
	// user's copy is still on an instance. Nothing happens to either
	// until the user picks ActionMoveToGlobal or ActionKeepInPlace.
	RuleStatusMovedToGlobal = "moved_to_global"
	// The other way around: the rule left the Global folder, and the
	// user's copy is a Global rule.
	RuleStatusMovedFromGlobal = "moved_from_global"
	// The rule belongs among the Global rules, which this Qui or API key
	// gives no access to.
	RuleStatusGlobalUnavailable = "global_unavailable"
)

// Actions for a rule the maintainer moved to or from the Global folder.
const (
	// ActionDecide is what a plan shows for such a rule. It is never
	// applied.
	ActionDecide = "decide"
	// ActionMoveToGlobal moves the user's rule to Global in Qui and
	// follows the file there.
	ActionMoveToGlobal = "move_to_global"
	// ActionKeepInPlace follows the file from its new folder and leaves
	// the rule where it is in Qui.
	ActionKeepInPlace = "keep_in_place"
	// ActionUseExistingGlobal is for a user who already has the Global
	// rule, usually from another subscription to the same repo: their
	// rule on the instance is turned off, and this subscription skips
	// the repo's Global rule.
	ActionUseExistingGlobal = "use_existing_global"
)

// SyncPlanSuggestion is the rationale the UI shows for the default pick.
type SyncPlanSuggestion struct {
	MatchType  string `json:"match_type"` // "state" | "name" | "slug" | "none"
	QuiRuleID  int    `json:"qui_rule_id,omitempty"`
	Name       string `json:"name,omitempty"`       // the suggested Qui rule's name
	Confidence string `json:"confidence,omitempty"` // "high" | "medium" | "low"
}

// SyncPlanOrphan: a rule that exists in Qui but not in the repo and was
// never part of this subscription (the user's own local rule, or a
// rule the user excluded via "skip"). qui-sync never touches these.
type SyncPlanOrphan struct {
	QuiRuleID int    `json:"qui_rule_id"`
	Name      string `json:"name"`
	Global    bool   `json:"global,omitempty"`
}

// SyncPlanRemoved: a rule that this subscription previously applied,
// but which the maintainer has now removed from the upstream repo —
// the file is gone from the clone, yet state still records the link to
// a live Qui rule. UI surfaces it in its own section so the user can
// see the auto-deactivate decision (or kick it off manually for rules
// without AutoSync).
//
// Distinct from Orphans, which mix in the user's own private rules
// (never on a subscription) and explicit "skip" decisions. This list
// only contains rules the user once said yes to applying.
type SyncPlanRemoved struct {
	// RepoPath is the stable key in state — "<category>/<slug>".
	RepoPath string `json:"repo_path"`
	// Category preserves the maintainer-side category at the time of
	// the last apply. Useful for UI grouping/display.
	Category string `json:"category"`
	// Slug is the stable identifier the rule used in the repo.
	Slug string `json:"slug"`
	// LastName is the human-readable label shown to the user since
	// the repo file is gone. Backfilled from the live Qui rule when
	// the link is still alive; falls back to the slug when even the
	// live rule has been deleted (v0.5 may add a LastName stash on
	// state so the original name survives both removals).
	LastName string `json:"last_name"`
	// QuiRuleID is the live Qui rule id this state entry links to.
	// 0 means the rule is no longer in Qui either (user deleted it
	// themselves between applies) — UI should treat that as "nothing
	// to deactivate" and offer to clear the state entry.
	QuiRuleID int `json:"qui_rule_id,omitempty"`
	// AutoSync mirrors the AutoSync flag from state — drives the
	// default action shown in UI ("Will deactivate" vs "Manual review").
	AutoSync bool `json:"auto_sync"`
	// AlreadyDeactivated is true when state.DeactivatedBecauseRemoved
	// is set, meaning qui-sync already flipped enabled=false on a prior
	// tick. UI fades the row out and shows "Deactivated" badge.
	AlreadyDeactivated bool `json:"already_deactivated"`
	// CurrentlyEnabled mirrors the live Qui rule's enabled flag at
	// plan-time. Lets the UI distinguish "we already deactivated and
	// the user has not re-enabled" from "we already deactivated but the
	// user re-enabled it later" — the latter is left alone.
	CurrentlyEnabled bool `json:"currently_enabled"`
	// QuiInstanceID is where the rule lives: the plan's instance or
	// GlobalID.
	QuiInstanceID int `json:"qui_instance_id"`
	// Hold explains why auto-sync leaves the rule alone for now. Empty
	// when it does not.
	Hold string `json:"hold,omitempty"`
}

// Values of SyncPlanRemoved.Hold.
const (
	// The repository has the same rule on the other side of the Global
	// line. Turning this one off is left to the user.
	RemovedHoldMoved = "moved"
	// The Global rules cannot be read, and the rule is or may be there.
	RemovedHoldGlobalUnknown = "global_unknown"
)

// ---- Apply types (client → server → client) ----

// SyncApplyRequest is what the UI sends when the user clicks "Apply selected".
type SyncApplyRequest struct {
	QuiInstanceID int                 `json:"qui_instance_id"`
	Decisions     []SyncApplyDecision `json:"decisions"`
	// DeactivateRemoved lists repo_paths from the SyncPlan.Removed
	// section that the caller wants to deactivate in Qui this run.
	// Each entry's state must have a valid QuiRuleID — the apply path
	// fetches the live rule, flips enabled=false, and PUTs it back.
	// Auto-sync builds this list from plan.Removed where AutoSync was
	// true and AlreadyDeactivated was false; the manual UI populates
	// it from the user's per-row "Deactivate now" clicks.
	DeactivateRemoved []string `json:"deactivate_removed,omitempty"`
	// OnlyIfUnchangedInQui makes an update skip a rule whose Qui rule
	// no longer matches the stored baseline. Auto-sync sets it: the
	// plan it decided from may be a moment old, and a user edit made
	// since must not be overwritten. Not settable from the API.
	OnlyIfUnchangedInQui bool `json:"-"`
}

type SyncApplyDecision struct {
	RepoPath string `json:"repo_path"`
	// Action: create_new | update_existing | skip, or for a rule the
	// maintainer moved, move_to_global | keep_in_place |
	// use_existing_global (with the Global rule in QuiRuleID).
	Action    string `json:"action"`
	QuiRuleID int    `json:"qui_rule_id,omitempty"`
	// QuiInstanceID is the request's instance or GlobalID. 0 leaves it to
	// qui-sync, which answers the same as the plan did.
	QuiInstanceID int `json:"qui_instance_id,omitempty"`
	// MovedFrom is required for move_to_global and keep_in_place: the
	// repo path the rule had before.
	MovedFrom         string `json:"moved_from,omitempty"`
	SortOrderOverride *int   `json:"sort_order_override,omitempty"`
	// AutoSync stages the auto-sync flag from the Plan view so a user
	// who ticks Auto on a brand-new rule has it persist in one shot —
	// Apply both creates the link and records the auto-sync intent.
	// Pre-v0.4 the user had to Apply, then go back and tick Auto on
	// the now-state-backed row. AutoSync defaults false (== unchanged).
	AutoSync bool `json:"auto_sync,omitempty"`
}

// SyncApplyResult is the outcome.
type SyncApplyResult struct {
	Created     []SyncApplyOutcome `json:"created"`
	Updated     []SyncApplyOutcome `json:"updated"`
	Skipped     []SyncApplyOutcome `json:"skipped"`
	Failed      []SyncApplyOutcome `json:"failed"`
	Deactivated []SyncApplyOutcome `json:"deactivated"`
	// NeedsReview holds rules where a stored customization could not be
	// applied to the new upstream — schema bumped, or a diff op's path
	// no longer exists. The rule was NOT pushed to Qui; user must
	// resolve via the conflict UI (Re-capture / Drop / Keep-and-skip).
	// Empty in the common case where every customization applies cleanly.
	NeedsReview []SyncApplyOutcome `json:"needs_review,omitempty"`
	// LeftAlone holds rules auto-sync did not update because they were
	// changed in Qui after the plan was made.
	LeftAlone []SyncApplyOutcome `json:"left_alone,omitempty"`
	// Moved holds rules that were made Global rules in Qui, and Kept
	// rules that stay where they are and follow the moved file.
	Moved []SyncApplyOutcome `json:"moved,omitempty"`
	Kept  []SyncApplyOutcome `json:"kept,omitempty"`
	// Backup names the snapshot of the instance taken before this
	// apply wrote anything. Empty when the apply had nothing to write.
	Backup string `json:"backup,omitempty"`
	// GlobalBackup is the same for the Global rules.
	GlobalBackup string `json:"global_backup,omitempty"`
}

type SyncApplyOutcome struct {
	RepoPath  string `json:"repo_path"`
	QuiRuleID int    `json:"qui_rule_id,omitempty"`
	Name      string `json:"name"`
	Error     string `json:"error,omitempty"`
	// QuiInstanceID is where the rule lives: an instance or GlobalID.
	QuiInstanceID int `json:"qui_instance_id,omitempty"`
	// Conflict is non-nil ONLY for entries in SyncApplyResult.NeedsReview.
	// Carries the customize-layer conflict details (schema bump vs patch
	// failed) so the UI can render the right help copy.
	Conflict *CustomizeConflict `json:"conflict,omitempty"`
	// updated: a moved rule whose content was written as well.
	updated bool
}

// CustomizeConflict mirrors customize.Conflict in API-facing form.
// Defined here (sync.go is the JSON boundary) to keep the customize
// package free of cross-package json-tag coupling and to avoid leaking
// the internal type into every caller. Translation happens at the
// integration point.
type CustomizeConflict struct {
	Reason   string `json:"reason"`
	Kind     string `json:"kind"`
	PatchErr string `json:"patch_err,omitempty"`
}

// ---- engine ----

// subscriptionLocks serializes every pull/plan/apply for the same
// subscription. One broad lock per slug is simpler and safer than a
// finer per-slug+instance lock — prevents e.g. a Pull from rewriting
// files while Apply is reading them. Different subscriptions still
// run fully in parallel.
var (
	subLocksMu sync.Mutex
	subLocks   = map[string]*sync.Mutex{}
)

func subLockFor(slug string) *sync.Mutex {
	subLocksMu.Lock()
	defer subLocksMu.Unlock()
	m, ok := subLocks[slug]
	if !ok {
		m = &sync.Mutex{}
		subLocks[slug] = m
	}
	return m
}

// SubscriptionCloneDir is the canonical on-disk location of a subscription's
// git clone. Exported so handlers can compute the path identically.
func SubscriptionCloneDir(sourcesDir, slug string) string {
	return filepath.Join(sourcesDir, slug)
}

// subscriptionPullTimeout bounds one clone or fetch of a subscription.
// A variable so tests can shorten it.
var subscriptionPullTimeout = 2 * time.Minute

// pullTimeoutErr names the time limit when it is what stopped git, so
// the log says "timed out" instead of "signal: killed".
func pullTimeoutErr(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("no answer from the repository within %s: %w", subscriptionPullTimeout, err)
	}
	return err
}

// PullSubscription fetches/clones the subscription and records the new
// HEAD SHA in state. Idempotent — first call clones, subsequent fetch.
func PullSubscription(ctx context.Context, cfg *Config, state *ConsumerState, slug string) (string, error) {
	lock := subLockFor(slug)
	lock.Lock()
	defer lock.Unlock()

	sub := state.SubscriptionSnapshot(slug)
	if sub == nil {
		return "", fmt.Errorf("subscription %q not found", slug)
	}
	auth := GitAuth{Mode: sub.Auth.Mode, KeyFile: sub.Auth.KeyFile}
	if sub.Auth.Mode == GitAuthToken && sub.Auth.TokenFile != "" {
		tok, err := os.ReadFile(sub.Auth.TokenFile)
		if err != nil {
			return "", fmt.Errorf("read token file: %w", err)
		}
		auth.Token = strings.TrimSpace(string(tok))
	}

	dir := SubscriptionCloneDir(cfg.Paths().Sources, slug)
	// A remote that stops answering must not hold the subscription lock
	// (and the auto-sync worker) forever.
	gitCtx, cancel := context.WithTimeout(ctx, subscriptionPullTimeout)
	defer cancel()
	var newSHA string
	if _, err := os.Stat(filepath.Join(dir, ".git")); os.IsNotExist(err) {
		if err := CloneSubscription(gitCtx, sub.URL, sub.Branch, dir, auth); err != nil {
			return "", pullTimeoutErr(gitCtx, err)
		}
		sha, err := CurrentSHA(ctx, dir)
		if err != nil {
			return "", err
		}
		newSHA = sha
	} else {
		sha, err := FetchSubscription(gitCtx, dir, sub.Branch, auth)
		if err != nil {
			return "", pullTimeoutErr(gitCtx, err)
		}
		newSHA = sha
	}
	state.RecordPull(slug, newSHA)
	if err := state.Save(cfg.Paths().State); err != nil {
		return "", err
	}
	return newSHA, nil
}

// repoRule is a parsed rule file from a subscription clone.
type repoRule struct {
	RepoPath  string // "<category>/<slug>"
	Category  string
	Slug      string
	Name      string
	SortOrder int
	Raw       []byte // full JSON as on disk
	Global    bool   // in a folder marked as holding Global rules
}

// listRepoRules walks a subscription clone and parses every rule file.
// Rule files live at "<category>/<filename>.json" and are identified by
// their top-level "name" field; anything else in the repo (LICENSE,
// README, scripts/, docs/) is skipped automatically.
// LoadRepoRuleByPath finds the upstream rule for a given subscription
// + repo_path triple and returns its raw JSON bytes + maintainer-
// assigned _slug. Wraps the existing listRepoRules pattern so the
// customize handlers (which need to re-read upstream by RepoPath)
// don't have to reproduce the category-vs-slug-vs-filename mapping.
//
// RepoPath in qui-sync is `<category>/<slug>` (no .json suffix). On
// disk the file is `<category>/<RuleFilename(name)>.json` where the
// filename is derived from the rule name, NOT from the slug. So a
// naive filepath.Join(cloneDir, repoPath + ".json") only works when
// rule name == slug (common but not guaranteed). listRepoRules walks
// the category dirs and indexes by the canonical RepoPath; this
// helper does the lookup.
//
// Returns notFound=true (no error) when the path doesn't match any
// upstream rule in the current clone. err is non-nil only for disk-
// read failures during the walk itself.
func LoadRepoRuleByPath(cfg *Config, sub, repoPath string) (raw []byte, slug string, notFound bool, err error) {
	cloneDir := SubscriptionCloneDir(cfg.Paths().Sources, sub)
	rules, err := listRepoRules(cloneDir)
	if err != nil {
		return nil, "", false, err
	}
	for _, rr := range rules {
		if rr.RepoPath == repoPath {
			return rr.Raw, rr.Slug, false, nil
		}
	}
	return nil, "", true, nil
}

func listRepoRules(cloneDir string) ([]repoRule, error) {
	entries, err := os.ReadDir(cloneDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []repoRule
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// archive/ holds rules the maintainer has retired — not current
		// rules. Consumers never apply them to their Qui.
		if entry.Name() == "archive" {
			continue
		}
		cat := entry.Name()
		catDir := filepath.Join(cloneDir, cat)
		global := isGlobalFolder(catDir)
		files, err := os.ReadDir(catDir)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			// Regular files only: a subscribed repo is third-party
			// content, and a symlinked .json could point at any file
			// in the container (the config directory, for one).
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			full := filepath.Join(catDir, f.Name())
			data, err := os.ReadFile(full)
			if err != nil {
				return nil, err
			}
			var parsed struct {
				Slug      string `json:"_slug"`
				Name      string `json:"name"`
				SortOrder int    `json:"sortOrder"`
			}
			if err := json.Unmarshal(data, &parsed); err != nil || parsed.Name == "" {
				// Not a rule file (malformed JSON, or lacking the
				// required "name" field). Safely ignored.
				continue
			}
			// Prefer the maintainer-assigned _slug from the file
			// payload — it stays stable across renames on the
			// maintainer side, so a renamed rule maps back to the
			// same subscriber-side state entry (and a same-Qui-rule
			// "update_existing" instead of looking like a delete +
			// create pair). Fall back to Slugify(name) when the
			// field is missing — handles legacy maintainer builds
			// (pre-_slug) and hand-curated rule files that omit it.
			//
			// Migration: existing subscriber state was keyed by
			// Slugify(original_name). Maintainer's _slug equals
			// Slugify(original_name) for non-collision cases (the
			// UniqueSlug seed is the same Slugify call), so the new
			// repo_path matches the old state-key in every common
			// case. Collision-suffixed slugs (rare) will look like
			// a fresh rule to existing subscribers; they get the
			// "Removed by maintainer" + "Create new" pair once,
			// then settle on the content-slug key going forward.
			slug := parsed.Slug
			if slug == "" {
				slug = Slugify(parsed.Name)
			}
			out = append(out, repoRule{
				RepoPath:  cat + "/" + slug,
				Category:  cat,
				Slug:      slug,
				Name:      parsed.Name,
				SortOrder: parsed.SortOrder,
				Raw:       data,
				Global:    global,
			})
		}
	}
	return out, nil
}

// PlanSync builds the plan by walking the cloned repo and joining against
// live Qui rules + previous state decisions.
func PlanSync(ctx context.Context, cfg *Config, client *QuiClient, state *ConsumerState, slug string, instanceID int) (*SyncPlan, error) {
	lock := subLockFor(slug)
	lock.Lock()
	defer lock.Unlock()

	sub := state.SubscriptionSnapshot(slug)
	if sub == nil {
		return nil, fmt.Errorf("subscription %q not found", slug)
	}
	dir := SubscriptionCloneDir(cfg.Paths().Sources, slug)
	sha, err := CurrentSHA(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("no clone for subscription (run Pull first): %w", err)
	}

	repoRules, err := listRepoRules(dir)
	if err != nil {
		return nil, fmt.Errorf("list repo rules: %w", err)
	}

	if instanceID == GlobalID {
		if err := checkGlobalOnlySync(dir, sub); err != nil {
			return nil, err
		}
	}
	liveRules, err := listInstanceRules(ctx, client, instanceID)
	if err != nil {
		return nil, fmt.Errorf("list live automations: %w", err)
	}
	// Global rules that cannot be read never stop the plan: the rules on
	// the instance do not depend on them. Rules that do are held back
	// with the reason.
	globalRules, globalErr := client.ListGlobalAutomations(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	live := newLiveRules(instanceID, liveRules, globalRules)

	stateDirty := false
	// A rule the user moved to Global in Qui keeps its id there: follow
	// it, for rules still in the repo and removed ones alike.
	for repoPath, e := range sub.Rules {
		if e.LinkedAction != "update_existing" || e.QuiInstanceID != instanceID || live.has(instanceID, e.QuiRuleID) {
			continue
		}
		g, ok := live.get(GlobalID, e.QuiRuleID)
		if !ok || !sameRuleAfterMove(g, repoPath, repoRules, e) {
			continue
		}
		if state.FollowToGlobal(slug, repoPath, e.QuiRuleID) {
			log.Printf("[sync] %s: Qui rule #%d was moved to Global; following it there", repoPath, e.QuiRuleID)
			e.QuiInstanceID = GlobalID
			stateDirty = true
		}
	}

	// Rules the maintainer moved to or from the Global folder. Found
	// before the folder filter: a subscription to one folder has to see
	// where its rule went.
	moves := findMoves(dir, repoRules, sub, instanceID, live, globalErr)
	for _, m := range moves.settled {
		if state.MoveRuleEntry(slug, m.from, m.to, instanceID) {
			if m.target != 0 {
				state.SetRuleTarget(slug, m.to, m.target)
			}
			log.Printf("[sync] %s is now %s in the repository; its settings follow", m.from, m.to)
			stateDirty = true
		}
	}
	if len(moves.settled) > 0 {
		sub = state.SubscriptionSnapshot(slug)
		if sub == nil {
			return nil, fmt.Errorf("subscription %q not found", slug)
		}
	}

	// Per-subscription category filter. Empty TargetCategory means "all
	// categories"; a set value restricts Plan/Apply to rules in that one
	// folder, and rules that left it for the Global folder.
	if sub.TargetCategory != "" {
		filtered := repoRules[:0]
		for _, rr := range repoRules {
			if rr.Category == sub.TargetCategory || fromCategory(sub.Rules[rr.RepoPath], sub.TargetCategory) || moves.open[rr.RepoPath] != "" {
				filtered = append(filtered, rr)
			}
		}
		repoRules = filtered
	}

	plan := &SyncPlan{
		SubscriptionSlug: slug,
		QuiInstanceID:    instanceID,
		SourceSHA:        sha,
	}
	usedLiveIDs := map[int]bool{}
	// Live Qui rules some state entry already links to. A rule whose own
	// link went dead must not be relinked onto one of these.
	linkedLive := map[int]bool{}
	for _, e := range sub.Rules {
		if e != nil && e.LinkedAction == "update_existing" && (entryInPlan(e, instanceID) || e.QuiInstanceID == 0) {
			if _, ok := live.byID[e.QuiRuleID]; ok {
				linkedLive[e.QuiRuleID] = true
			}
		}
	}

	// Pre-compute the set of rule slugs with a stored customization
	// file. One directory walk (ListV2ForSubscription) up front
	// instead of N disk reads (one per rule) inside the loop. Cheap
	// even for subscriptions with hundreds of rules; saves a
	// perceptible Plan-render latency in the customization-heavy
	// case. v2 listing silently skips any old-format (v0.5) files,
	// so those rules are reported as "not customized".
	customizationSlugs := map[string]bool{}
	if slugs, _ := customize.ListV2ForSubscription(cfg.Paths().State, slug); len(slugs) > 0 {
		for _, s := range slugs {
			customizationSlugs[s] = true
		}
	}

	// Rules whose linked Qui rule is gone, by index in plan.Rules.
	var needSuggestion []int
	for _, rr := range repoRules {
		pr := SyncPlanRule{
			RepoPath:      rr.RepoPath,
			Category:      rr.Category,
			Slug:          rr.Slug,
			Name:          rr.Name,
			SortOrder:     rr.SortOrder,
			SortOrderFrom: "repo",
		}

		entry := sub.Rules[rr.RepoPath]
		target := ruleTarget(rr, entry, instanceID)
		pr.QuiInstanceID = target
		pr.SharedAsGlobal = rr.Global

		// 0) The maintainer moved this rule to or from the Global folder,
		// and the user's rule in Qui is still where it was.
		if from := moves.open[rr.RepoPath]; from != "" {
			old := sub.Rules[from]
			pr.Status = RuleStatusMovedToGlobal
			if !rr.Global {
				pr.Status = RuleStatusMovedFromGlobal
			}
			pr.Action = ActionDecide
			pr.MovedFrom = from
			pr.QuiRuleID = old.QuiRuleID
			pr.QuiInstanceID = old.QuiInstanceID
			pr.AutoSync = old.AutoSync
			pr.Customizing = old.Customizing
			pr.HasCustomization = customizationSlugs[rr.Slug]
			pr.LinkSuggestion = SyncPlanSuggestion{MatchType: "state", QuiRuleID: old.QuiRuleID, Confidence: "high"}
			usedLiveIDs[old.QuiRuleID] = true
			if pr.Status == RuleStatusMovedToGlobal {
				pr.SameGlobalID = sameGlobal(sub, live, rr.Name)
				if g, ok := live.get(GlobalID, pr.SameGlobalID); ok {
					pr.SameGlobalSkips = slices.Contains(g.ExcludedOn, instanceID)
				}
			}
			plan.Rules = append(plan.Rules, pr)
			continue
		}

		// 1) State remembers a decision from last plan/apply (includes skip).
		if entry != nil && entry.LinkedAction != "" && entryInPlan(entry, instanceID) {
			pr.Action = entry.LinkedAction
			pr.QuiRuleID = entry.QuiRuleID
			pr.LinkSuggestion = SyncPlanSuggestion{
				MatchType:  "state",
				QuiRuleID:  entry.QuiRuleID,
				Confidence: "high",
			}
			pr.FromState = true
			pr.AutoSync = entry.AutoSync
			pr.Customizing = entry.Customizing
			// HasCustomization is read from the customize package so
			// the UI gets a single source of truth for the file's
			// existence (state's Customizing flag is the user's
			// declared intent; the file is the actual stored diff).
			// Backed by customizationSlugs (computed once at the top
			// of the loop) — O(1) map lookup instead of N disk reads
			// per Plan refresh.
			if customizationSlugs[rr.Slug] {
				pr.HasCustomization = true
			}
			if entry.SortOrderOverride != nil {
				pr.SortOrder = *entry.SortOrderOverride
				pr.SortOrderFrom = "override"
			}
			if entry.QuiRuleID > 0 {
				usedLiveIDs[entry.QuiRuleID] = true
			}
			if entry.LinkedAction != "skip" && target == GlobalID && globalErr != nil {
				pr.Status = RuleStatusGlobalUnavailable
			} else if entry.LinkedAction == "update_existing" {
				liveRule, ok := live.get(target, entry.QuiRuleID)
				if !ok {
					// The linked rule is gone. A rule with the same name
					// and the content qui-sync last saw there is the same
					// rule under a new id (a restore from backup creates
					// rules again): follow it. Anything else is the
					// user's to decide, so it is only suggested.
					// The suggestion is made after the loop, once every
					// relink in this plan has claimed its rule.
					name := strings.TrimSpace(rr.Name)
					for _, cand := range live.byName[target][name] {
						if linkedLive[cand.ID] || usedLiveIDs[cand.ID] || entry.QuiHash == "" ||
							ManagedRuleHash(cand.Raw, PreservedFieldsFor(entry)) != entry.QuiHash {
							continue
						}
						if !state.RelinkRule(slug, rr.RepoPath, entry.QuiRuleID, cand.ID) {
							break
						}
						log.Printf("[sync] %s: Qui rule #%d is gone; linked to #%d, the same rule under a new id", rr.RepoPath, entry.QuiRuleID, cand.ID)
						stateDirty = true
						liveRule, ok = cand, true
						pr.QuiRuleID = cand.ID
						pr.LinkSuggestion.QuiRuleID = cand.ID
						pr.Relinked = true
						usedLiveIDs[cand.ID] = true
						// entry is this plan's snapshot; match what
						// RelinkRule stored, so ruleStatus does not adopt
						// the restored sortOrder as a reorder.
						entry.QuiRuleID = cand.ID
						entry.QuiSortOrder = nil
						break
					}
					if !ok {
						needSuggestion = append(needSuggestion, len(plan.Rules))
					}
				}
				if !ok {
					pr.Status = RuleStatusMissingInQui
					pr.MaybeGlobal = target != GlobalID && globalErr != nil && !errors.Is(globalErr, ErrGlobalRulesUnsupported)
				} else {
					if ruleStatus(cfg, state, slug, rr, entry, liveRule.Raw, &pr) {
						stateDirty = true
					}
				}
			}
			plan.Rules = append(plan.Rules, pr)
			continue
		}

		// A new rule for a Global list this Qui does not give access to.
		// The user can put it on the instance instead.
		if target == GlobalID && globalErr != nil {
			pr.Action = "create_new"
			pr.Status = RuleStatusGlobalUnavailable
			pr.LinkSuggestion = SyncPlanSuggestion{MatchType: "none", Confidence: "high"}
			plan.Rules = append(plan.Rules, pr)
			continue
		}

		// 2) Auto-match by exact name against live Qui rules.
		if match, ok := live.lastNamed(target, rr.Name); ok && !usedLiveIDs[match.ID] {
			pr.Action = "update_existing"
			pr.QuiRuleID = match.ID
			pr.LinkSuggestion = SyncPlanSuggestion{
				MatchType:  "name",
				QuiRuleID:  match.ID,
				Confidence: "medium",
			}
			usedLiveIDs[match.ID] = true
			plan.Rules = append(plan.Rules, pr)
			continue
		}

		// 3) No match — create new. Default AutoSync=true so the Plan
		// UI's Auto checkbox reflects what auto-sync will actually do:
		// a brand-new rule with no state gets auto-created as disabled
		// on the next tick. A user who wants to opt out can untick Auto
		// before clicking Apply (which persists state with AutoSync=false
		// and stops auto-sync from re-creating the rule).
		pr.Action = "create_new"
		pr.AutoSync = true
		pr.LinkSuggestion = SyncPlanSuggestion{MatchType: "none", Confidence: "high"}
		plan.Rules = append(plan.Rules, pr)
	}

	// A rule whose link is gone and was not followed above: offer a
	// same-name rule that nothing links to and nothing in this plan
	// claimed. Linking it is the user's call.
	for _, i := range needSuggestion {
		for _, cand := range live.byName[plan.Rules[i].QuiInstanceID][strings.TrimSpace(plan.Rules[i].Name)] {
			if linkedLive[cand.ID] || usedLiveIDs[cand.ID] {
				continue
			}
			plan.Rules[i].LinkSuggestion = SyncPlanSuggestion{MatchType: "name", QuiRuleID: cand.ID, Name: cand.Name, Confidence: "medium"}
			break
		}
	}

	// Removed-by-maintainer: state entries the user once applied (or
	// linked) whose repo_path is no longer present in repoRules. We
	// distinguish these from generic orphans because the user's intent
	// for them is different — they once said "yes, sync this rule",
	// and qui-sync owes them visibility (and optionally an automatic
	// deactivate) on the rule's disappearance.
	//
	// A rule shown as moved above is not listed here as well.
	//
	// repoRules has already been filtered by TargetCategory above, so
	// the join here is naturally scoped to the subscription's apply
	// scope. State entries for other categories are silently ignored —
	// they don't belong to this subscription's auto-sync surface.
	repoByPath := map[string]bool{}
	for _, rr := range repoRules {
		repoByPath[rr.RepoPath] = true
	}
	for _, from := range moves.open {
		repoByPath[from] = true
	}
	for repoPath, entry := range sub.Rules {
		if entry == nil {
			continue
		}
		if repoByPath[repoPath] {
			continue // still in the repo, classified above
		}
		// Skip explicit "skip" decisions — the user already opted out
		// before any apply ran. There's no Qui-side state to manage.
		if entry.LinkedAction == "" || entry.LinkedAction == "skip" {
			continue
		}
		// TargetCategory restricts auto-sync surface; mirror that here
		// so the Removed section doesn't show entries the user won't
		// have actioned anyway. Best-effort string match — Category
		// lives in repoPath as the prefix before "/".
		if sub.TargetCategory != "" {
			slash := strings.IndexByte(repoPath, '/')
			cat := repoPath
			if slash >= 0 {
				cat = repoPath[:slash]
			}
			if cat != sub.TargetCategory && !fromCategory(entry, sub.TargetCategory) {
				continue
			}
		}
		// Skip entries linked to a different Qui instance — the user
		// switched targets at some point. Auto-sync only touches the
		// configured target instance; surfacing other-instance entries
		// would imply we'd act on them, which we won't.
		if entry.QuiInstanceID != 0 && !entryInPlan(entry, instanceID) {
			continue
		}
		where := instanceID
		if entry.QuiInstanceID == GlobalID {
			where = GlobalID
		}
		_, alive := live.get(where, entry.QuiRuleID)
		hold := ""
		switch {
		case moves.alsoMoved[repoPath]:
			hold = RemovedHoldMoved
		case where == GlobalID && globalErr != nil, !alive && globalErr != nil && !errors.Is(globalErr, ErrGlobalRulesUnsupported):
			hold = RemovedHoldGlobalUnknown
		}
		// Look up the live Qui state. If the rule no longer exists in
		// Qui (user deleted it themselves), there's nothing left to
		// deactivate — but we still surface it so the UI can offer to
		// clear the now-dangling state entry. Distinguish via QuiRuleID
		// presence + an Already=true marker below.
		// The linked rule may be gone only because a restore from
		// backup created it again under a new id: follow it, as for
		// rules still in the repo, so it can still be switched off.
		if !alive && entry.LinkedAction == "update_existing" && entry.QuiHash != "" {
			for _, cand := range live.in[where] {
				if linkedLive[cand.ID] || usedLiveIDs[cand.ID] ||
					ManagedRuleHash(cand.Raw, PreservedFieldsFor(entry)) != entry.QuiHash {
					continue
				}
				if state.RelinkRule(slug, repoPath, entry.QuiRuleID, cand.ID) {
					log.Printf("[sync] %s: Qui rule #%d is gone; linked to #%d, the same rule under a new id", repoPath, entry.QuiRuleID, cand.ID)
					stateDirty = true
					entry.QuiRuleID = cand.ID
					if hold == RemovedHoldGlobalUnknown {
						hold = ""
					}
				}
				break
			}
		}
		var liveEnabled bool
		if l, ok := live.get(where, entry.QuiRuleID); ok {
			liveEnabled = l.Enabled
			// Claim the live rule so the Orphans loop below doesn't
			// also list it. Without this, a maintainer-removed rule
			// shows up in BOTH "Removed by maintainer" AND "Rules
			// only in your Qui" — confusing for the user since both
			// sections describe the same Qui rule from different angles.
			usedLiveIDs[entry.QuiRuleID] = true
		}
		slug := ""
		category := ""
		if slash := strings.IndexByte(repoPath, '/'); slash >= 0 {
			category = repoPath[:slash]
			slug = repoPath[slash+1:]
		} else {
			slug = repoPath
		}
		plan.Removed = append(plan.Removed, SyncPlanRemoved{
			RepoPath:           repoPath,
			Category:           category,
			Slug:               slug,
			LastName:           "", // filled below from live Qui rule when alive, else slug
			QuiRuleID:          entry.QuiRuleID,
			AutoSync:           entry.AutoSync,
			AlreadyDeactivated: entry.DeactivatedBecauseRemoved,
			CurrentlyEnabled:   liveEnabled,
			QuiInstanceID:      where,
			Hold:               hold,
		})
	}
	// Backfill LastName from live Qui rules (we have liveByID; the
	// rule's name comes from there). If the live rule is also gone,
	// fall back to the slug for human readability.
	for i := range plan.Removed {
		if rem := plan.Removed[i]; rem.QuiRuleID > 0 {
			if l, ok := live.get(rem.QuiInstanceID, rem.QuiRuleID); ok {
				plan.Removed[i].LastName = l.Name
			}
		}
		if plan.Removed[i].LastName == "" {
			plan.Removed[i].LastName = plan.Removed[i].Slug
		}
	}

	// Orphans: live rules not claimed by any repo rule.
	for _, l := range liveRules {
		if !usedLiveIDs[l.ID] {
			plan.Orphans = append(plan.Orphans, SyncPlanOrphan{
				QuiRuleID: l.ID,
				Name:      l.Name,
			})
		}
	}
	// The user's own Global rules are only worth listing when the plan
	// has to do with Global rules at all.
	usesGlobal := false
	for _, pr := range plan.Rules {
		usesGlobal = usesGlobal || pr.SharedAsGlobal || pr.MaybeGlobal || pr.QuiInstanceID == GlobalID
	}
	for _, rem := range plan.Removed {
		usesGlobal = usesGlobal || rem.QuiInstanceID == GlobalID
	}
	if usesGlobal {
		if globalErr != nil {
			plan.GlobalUnavailable = globalErr.Error()
		}
		for _, g := range globalRules {
			if !usedLiveIDs[g.ID] {
				plan.Orphans = append(plan.Orphans, SyncPlanOrphan{QuiRuleID: g.ID, Name: g.Name, Global: true})
			}
		}
	}

	// Deterministic order for the UI.
	sort.Slice(plan.Rules, func(i, j int) bool {
		if plan.Rules[i].SortOrder != plan.Rules[j].SortOrder {
			return plan.Rules[i].SortOrder < plan.Rules[j].SortOrder
		}
		return plan.Rules[i].RepoPath < plan.Rules[j].RepoPath
	})
	sort.Slice(plan.Removed, func(i, j int) bool {
		return plan.Removed[i].RepoPath < plan.Removed[j].RepoPath
	})
	sort.Slice(plan.Orphans, func(i, j int) bool {
		return plan.Orphans[i].Name < plan.Orphans[j].Name
	})

	// A plan can set a missing baseline or take over an order set in
	// Qui. Saving is best effort: if it fails, the next plan works the
	// same thing out again.
	if stateDirty {
		if err := state.Save(cfg.Paths().State); err != nil {
			log.Printf("[sync] %s: save state after plan: %v", slug, err)
		}
	}
	return plan, nil
}

// ApplySync executes the decisions. Returns a per-rule outcome breakdown.
// Partial failures are tolerated — each rule succeeds or fails independently.
func ApplySync(ctx context.Context, cfg *Config, client *QuiClient, state *ConsumerState, slug string, req SyncApplyRequest) (*SyncApplyResult, error) {
	lock := subLockFor(slug)
	lock.Lock()
	defer lock.Unlock()

	if state.SubscriptionSnapshot(slug) == nil {
		return nil, fmt.Errorf("subscription %q not found", slug)
	}

	dir := SubscriptionCloneDir(cfg.Paths().Sources, slug)
	repoRules, err := listRepoRules(dir)
	if err != nil {
		return nil, fmt.Errorf("list repo rules: %w", err)
	}
	repoByPath := map[string]repoRule{}
	for _, rr := range repoRules {
		repoByPath[rr.RepoPath] = rr
	}

	sub := state.SubscriptionSnapshot(slug)
	if req.QuiInstanceID == GlobalID {
		if err := checkGlobalOnlySync(dir, sub); err != nil {
			return nil, err
		}
	}
	target := make([]int, len(req.Decisions))
	// Where this request writes, to back up those rules first. Moving a
	// rule to Global takes it off the instance, so both count.
	writes := map[int]bool{}
	needGlobal := false
	for i, d := range req.Decisions {
		target[i] = d.QuiInstanceID
		if target[i] == 0 {
			target[i] = ruleTarget(repoByPath[d.RepoPath], sub.Rules[d.RepoPath], req.QuiInstanceID)
		}
		switch d.Action {
		case "create_new", "update_existing":
			writes[target[i]] = true
		case ActionMoveToGlobal:
			writes[req.QuiInstanceID], writes[GlobalID] = true, true
		case ActionUseExistingGlobal:
			writes[req.QuiInstanceID] = true
			needGlobal = true
		}
	}
	for _, repoPath := range req.DeactivateRemoved {
		writes[removedWhere(sub.Rules[repoPath], req.QuiInstanceID)] = true
	}
	// A removed rule that is not on the instance may have been moved to
	// Global since the plan, which is not the same as gone.
	needGlobal = needGlobal || writes[GlobalID] || len(req.DeactivateRemoved) > 0

	// Qui's API exposes only the list endpoint (GET /api/instances/{id}
	// /automations) — there is no single-rule GET. Fetch the whole list
	// once at apply-start and index by rule ID so every "update_existing"
	// decision gets O(1) live-state lookup without issuing per-rule
	// requests (which would all come back as HTTP 405 Method Not Allowed).
	liveList, err := listInstanceRules(ctx, client, req.QuiInstanceID)
	if err != nil {
		return nil, fmt.Errorf("list live automations: %w", err)
	}
	// When the Global rules cannot be read, only the rules that need them
	// fail, each with the reason.
	var globalList []Automation
	var globalErr error
	if needGlobal {
		globalList, globalErr = client.ListGlobalAutomations(ctx)
	}
	live := newLiveRules(req.QuiInstanceID, liveList, globalList)

	result := &SyncApplyResult{}

	// Back up the instance before the first write, from the list just
	// fetched, so the snapshot is exactly what the writes start from.
	// No backup, no writes: the caller gets an error and Qui is
	// untouched.
	if req.QuiInstanceID != GlobalID && writes[req.QuiInstanceID] {
		name, err := BackupBeforeWrite(ctx, cfg, req.QuiInstanceID, liveList, BackupKindBeforeSync)
		if err != nil {
			return nil, fmt.Errorf("backup before sync failed, nothing was changed in Qui: %w", err)
		}
		result.Backup = name
	}
	// With no Global rules yet there is nothing to lose, and an empty
	// snapshot would only look like a broken backup.
	if writes[GlobalID] && len(globalList) > 0 {
		name, err := BackupBeforeWrite(ctx, cfg, GlobalID, globalList, BackupKindBeforeSync)
		if err != nil {
			return nil, fmt.Errorf("backup of the Global rules before sync failed, nothing was changed in Qui: %w", err)
		}
		result.GlobalBackup = name
	}

	for i, d := range req.Decisions {
		target := target[i]
		rr, ok := repoByPath[d.RepoPath]
		if !ok {
			result.Failed = append(result.Failed, SyncApplyOutcome{
				RepoPath: d.RepoPath,
				Error:    "not found in repo clone",
			})
			continue
		}

		out := SyncApplyOutcome{RepoPath: d.RepoPath, Name: rr.Name, QuiInstanceID: target}
		if target != req.QuiInstanceID && target != GlobalID {
			out.Error = fmt.Sprintf("this sync is for instance %d, not %d", req.QuiInstanceID, target)
			result.Failed = append(result.Failed, out)
			continue
		}
		// A rule becomes Global only because the maintainer shares it
		// that way, or because the user moved it there.
		if target == GlobalID && !rr.Global {
			if e := sub.Rules[d.RepoPath]; e == nil || e.QuiInstanceID != GlobalID {
				out.Error = "this rule is not shared as a Global rule"
				result.Failed = append(result.Failed, out)
				continue
			}
		}
		if globalErr != nil && (d.Action == ActionMoveToGlobal || d.Action == ActionUseExistingGlobal || target == GlobalID && d.Action != "skip" && d.Action != ActionKeepInPlace) {
			out.Error = "Global rules: " + globalErr.Error()
			result.Failed = append(result.Failed, out)
			continue
		}

		// Auto-sync decided from a plan made before its pull, which can
		// take minutes. If the user has since turned Auto off, skipped
		// the rule or linked it elsewhere, that choice wins.
		if req.OnlyIfUnchangedInQui && staleAutoDecision(state, slug, req, d, target) {
			log.Printf("[auto-sync] %s: the rule's settings changed during this run; left for the next one", d.RepoPath)
			continue
		}

		switch d.Action {
		case "skip":
			// Remember the skip for future plans.
			state.SetRuleDecision(slug, d.RepoPath, target, 0, "skip", nil)
			out.QuiRuleID = 0
			result.Skipped = append(result.Skipped, out)

		case "create_new":
			// A plan opened before another apply (or an auto-sync run)
			// created this rule still says create. Creating it again
			// would leave the first copy behind unlinked.
			if sub := state.SubscriptionSnapshot(slug); sub != nil {
				if e := sub.Rules[d.RepoPath]; e != nil && e.LinkedAction == "update_existing" && e.QuiInstanceID == target {
					if live.has(target, e.QuiRuleID) {
						out.QuiRuleID = e.QuiRuleID
						out.Error = fmt.Sprintf("already created in Qui (rule #%d) since this plan was made; plan again to see it", e.QuiRuleID)
						result.Failed = append(result.Failed, out)
						continue
					}
				}
			}
			payload, err := buildCreatePayload(rr, d.SortOrderOverride)
			if err != nil {
				out.Error = err.Error()
				result.Failed = append(result.Failed, out)
				continue
			}
			ruleID, err := client.CreateRule(ctx, target, payload)
			if err != nil {
				out.Error = err.Error()
				result.Failed = append(result.Failed, out)
				continue
			}
			out.QuiRuleID = ruleID
			state.SetRuleDecision(slug, d.RepoPath, target, ruleID, "update_existing", d.SortOrderOverride)
			state.RecordApply(slug, d.RepoPath, ruleID, sha256String(rr.Raw))
			state.RecordApplyInput(slug, d.RepoPath, applyInputHash(rr.Raw, d.SortOrderOverride))
			// Always persist the auto-sync flag — both true AND false
			// must take effect at Apply time, otherwise unticking Auto
			// on a previously-auto rule via the Plan UI would silently
			// keep the prior true value (the gated `if d.AutoSync` only
			// covered the set-true direction).
			state.SetRuleAutoSync(slug, d.RepoPath, d.AutoSync)
			// Clear the "deactivated by qui-sync" marker — if the user
			// is re-creating a previously-removed rule, the state goes
			// back to "live" so future removals re-trigger the standard
			// Removed flow.
			state.ClearDeactivatedBecauseRemoved(slug, d.RepoPath)
			result.Created = append(result.Created, out)
			// Save the new link at once. If qui-sync stops before the
			// save at the end, the rule exists in Qui and a later plan
			// would only find it by name (or create it a second time).
			if err := state.Save(cfg.Paths().State); err != nil {
				log.Printf("[sync] %s: save state after creating Qui rule #%d: %v", d.RepoPath, ruleID, err)
			}

		case "update_existing":
			if d.QuiRuleID == 0 {
				out.Error = "qui_rule_id required for update_existing"
				result.Failed = append(result.Failed, out)
				continue
			}
			out.QuiRuleID = d.QuiRuleID
			liveRule, ok := live.get(target, d.QuiRuleID)
			if !ok {
				where := fmt.Sprintf("in Qui instance %d", target)
				if target == GlobalID {
					where = "among the Global rules in Qui"
				}
				out.Error = fmt.Sprintf("rule #%d no longer exists %s: it may have been deleted in Qui since the plan was built", d.QuiRuleID, where)
				result.Failed = append(result.Failed, out)
				continue
			}
			entry := state.SubscriptionSnapshot(slug).Rules[d.RepoPath]
			preserve := PreservedFieldsFor(entry)
			if req.OnlyIfUnchangedInQui && entry != nil && entry.QuiHash != "" &&
				ManagedRuleHash(liveRule.Raw, preserve) != entry.QuiHash {
				result.LeftAlone = append(result.LeftAlone, out)
				continue
			}
			if updateLinkedRule(ctx, cfg, client, state, slug, rr, target, liveRule.Raw, d, &out) {
				result.Updated = append(result.Updated, out)
			} else if out.Conflict != nil {
				result.NeedsReview = append(result.NeedsReview, out)
			} else {
				result.Failed = append(result.Failed, out)
			}

		case ActionMoveToGlobal, ActionKeepInPlace, ActionUseExistingGlobal:
			if err := followMovedFile(ctx, cfg, client, state, slug, req.QuiInstanceID, rr, live, inRepo(repoByPath, d.MovedFrom), d, &out, result); err != nil {
				out.Error = err.Error()
				result.Failed = append(result.Failed, out)
			}

		default:
			out.Error = "invalid action: " + d.Action
			result.Failed = append(result.Failed, out)
		}
	}

	// Deactivate-on-removal: rules whose maintainer-side file is gone
	// but the consumer's Qui rule still exists. We flip enabled=false
	// rather than delete — the user can always re-enable manually if
	// they disagree with the maintainer's removal. Each entry's state
	// gets DeactivatedBecauseRemoved=true so subsequent ticks don't
	// keep retrying. Failures are tolerated per-rule.
	if len(req.DeactivateRemoved) > 0 {
		// Snapshot live state once so deactivate doesn't issue N list
		// requests when called from a UI batch.
		var freshList, freshGlobal []Automation
		var listErr error
		if req.QuiInstanceID != GlobalID && writes[req.QuiInstanceID] {
			freshList, listErr = client.ListAutomations(ctx, req.QuiInstanceID)
		}
		if needGlobal && globalErr == nil {
			freshGlobal, globalErr = client.ListGlobalAutomations(ctx)
		}
		if listErr != nil {
			// A transient Qui API failure here used to silently fall
			// through with an empty freshByID, which made EVERY entry
			// in DeactivateRemoved match the "rule already gone from
			// Qui" branch and get permanently marked as deactivated
			// in state — no flip in Qui, no chance to retry on the
			// next tick. Fail the whole batch instead: each entry is
			// recorded as a per-rule failure with the list error so
			// auto-sync logs it and the marker stays unset for retry.
			for _, repoPath := range req.DeactivateRemoved {
				result.Failed = append(result.Failed, SyncApplyOutcome{
					RepoPath: repoPath,
					Error:    "list automations: " + listErr.Error(),
				})
			}
			// The rules updated above still need their new baseline,
			// or they would look changed in Qui on the next plan.
			recordQuiHashes(ctx, client, state, slug, result)
			if err := state.Save(cfg.Paths().State); err != nil {
				return result, fmt.Errorf("save state: %w", err)
			}
			return result, nil
		}
		fresh := newLiveRules(req.QuiInstanceID, freshList, freshGlobal)
		subSnap := state.SubscriptionSnapshot(slug)
		for _, repoPath := range req.DeactivateRemoved {
			entry := subSnap.Rules[repoPath]
			out := SyncApplyOutcome{RepoPath: repoPath}
			if entry == nil || entry.QuiRuleID == 0 {
				// No state link or no Qui rule id — nothing to act on,
				// but record state so the UI knows we considered it.
				out.Error = "no Qui rule link in state"
				result.Failed = append(result.Failed, out)
				continue
			}
			out.QuiRuleID = entry.QuiRuleID
			where := removedWhere(entry, req.QuiInstanceID)
			out.QuiInstanceID = where
			if where == GlobalID && globalErr != nil {
				// Unreadable is not gone: leave the marker unset, so the
				// rule is turned off once it can be reached.
				out.Error = "Global rules: " + globalErr.Error()
				result.Failed = append(result.Failed, out)
				continue
			}
			live, ok := fresh.get(where, entry.QuiRuleID)
			if !ok && where != GlobalID {
				if fresh.has(GlobalID, entry.QuiRuleID) {
					out.Error = "the rule was moved to Global in Qui; plan again"
				} else if globalErr != nil && !errors.Is(globalErr, ErrGlobalRulesUnsupported) {
					out.Error = "the rule is not on the instance, and it may be a Global rule now: " + globalErr.Error()
				}
				if out.Error != "" {
					result.Failed = append(result.Failed, out)
					continue
				}
			}
			if !ok {
				// Rule is gone from Qui already (user deleted manually).
				// Mark deactivated in state so it stops appearing in
				// the Removed section; nothing to flip on Qui's side.
				if !state.MarkDeactivatedBecauseRemoved(slug, repoPath) {
					out.Error = "rule no longer in Qui, state update failed"
					result.Failed = append(result.Failed, out)
					continue
				}
				out.Name = repoPath // best label we have without a live rule
				result.Deactivated = append(result.Deactivated, out)
				continue
			}
			out.Name = live.Name
			if !live.Enabled {
				// Already disabled — record state and move on. No need
				// to issue a no-op PUT.
				state.MarkDeactivatedBecauseRemoved(slug, repoPath)
				result.Deactivated = append(result.Deactivated, out)
				continue
			}
			if err := turnOffRule(ctx, client, where, live); err != nil {
				out.Error = err.Error()
				result.Failed = append(result.Failed, out)
				continue
			}
			state.MarkDeactivatedBecauseRemoved(slug, repoPath)
			result.Deactivated = append(result.Deactivated, out)
		}
	}

	recordQuiHashes(ctx, client, state, slug, result)

	if err := state.Save(cfg.Paths().State); err != nil {
		return result, fmt.Errorf("save state: %w", err)
	}
	return result, nil
}

// turnOffRule writes a rule back to Qui switched off and otherwise
// unchanged.
func turnOffRule(ctx context.Context, client *QuiClient, where int, rule Automation) error {
	var data map[string]any
	if err := json.Unmarshal(rule.Raw, &data); err != nil {
		return fmt.Errorf("decode rule: %w", err)
	}
	data["enabled"] = false
	if where == GlobalID {
		// Qui refuses a Global rule with fields it sets itself.
		for _, k := range payloadStripFields {
			delete(data, k)
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encode rule: %w", err)
	}
	return client.UpdateRule(ctx, where, rule.ID, payload)
}

// staleAutoDecision reports whether the rule's current state no longer
// allows the write auto-sync planned: Auto off, skipped, or linked to
// another Qui rule. A rule with no state yet (a new rule auto-sync
// creates) is allowed only to be created.
func staleAutoDecision(state *ConsumerState, slug string, req SyncApplyRequest, d SyncApplyDecision, target int) bool {
	sub := state.SubscriptionSnapshot(slug)
	if sub == nil {
		return true
	}
	e := sub.Rules[d.RepoPath]
	// An entry for another instance says nothing about this one (the
	// subscription's target was changed): as if there were no state.
	if e == nil || e.LinkedAction == "" || (e.QuiInstanceID != 0 && !entryInPlan(e, req.QuiInstanceID)) {
		return d.Action != "create_new"
	}
	// Moved to Global, or put on the instance, since the plan.
	if e.QuiInstanceID != 0 && e.QuiInstanceID != target {
		return true
	}
	if e.LinkedAction == "skip" || !e.AutoSync {
		return true
	}
	if d.Action == "update_existing" && (e.LinkedAction != "update_existing" || e.QuiRuleID != d.QuiRuleID) {
		return true
	}
	// A create for a rule that is linked by now (another apply made it).
	return d.Action == "create_new" && e.LinkedAction == "update_existing"
}

// recordQuiHashes stores, for every rule this apply created or
// updated, the hash of the rule as Qui now holds it. That is the
// baseline for "changed in Qui". It is read back from Qui rather than
// computed from the payload, because Qui may store a rule in a
// slightly different form than it was sent. When the list fails the
// baselines are cleared; the next auto-sync run sets them again from a
// rule nobody has touched yet.
func recordQuiHashes(ctx context.Context, client *QuiClient, state *ConsumerState, slug string, result *SyncApplyResult) {
	written := append(append([]SyncApplyOutcome{}, result.Created...), result.Updated...)
	for _, o := range result.Moved {
		// A moved rule whose content was left as the user had it keeps
		// the baseline it has: that is what shows it as changed in Qui.
		if o.updated {
			written = append(written, o)
		}
	}
	listed := map[int]map[int]json.RawMessage{}
	for _, o := range written {
		if listed[o.QuiInstanceID] != nil {
			continue
		}
		byID := map[int]json.RawMessage{}
		listed[o.QuiInstanceID] = byID
		if list, err := client.ListRules(ctx, o.QuiInstanceID); err == nil {
			for _, a := range list {
				byID[a.ID] = a.Raw
			}
		}
	}
	sub := state.SubscriptionSnapshot(slug)
	for _, o := range written {
		hash := ""
		var sortOrder *int
		if raw, ok := listed[o.QuiInstanceID][o.QuiRuleID]; ok && sub != nil {
			hash = ManagedRuleHash(raw, PreservedFieldsFor(sub.Rules[o.RepoPath]))
			sortOrder = RuleSortOrder(raw)
		}
		state.SetRuleQuiHash(slug, o.RepoPath, hash, sortOrder)
	}
}

// PreservedFieldsFor returns the preserved-field list of a rule entry, or
// the default list.
func PreservedFieldsFor(entry *SubRuleStateData) []string {
	if entry != nil && len(entry.PreservedFields) > 0 {
		return entry.PreservedFields
	}
	return DefaultPreservedFields()
}

// ManagedRuleHash hashes the part of a Qui rule that qui-sync manages:
// the rule without server fields, without sortOrder, and without the
// preserved fields the user owns (trackers, enabled and the rest). Changing a preserved
// field in Qui is normal use and does not count as a change. Returns
// "" when raw is not a JSON object.
func ManagedRuleHash(raw []byte, preserve []string) string {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return ""
	}
	for _, k := range payloadStripFields {
		delete(obj, k)
	}
	for _, k := range preserve {
		delete(obj, k)
	}
	// Qui renumbers sortOrder on every rule when the user reorders
	// them; that is tracked on its own (QuiSortOrder).
	delete(obj, "sortOrder")
	for _, k := range neverFromRepo {
		delete(obj, k)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return ""
	}
	return sha256String(out)
}

// RuleSortOrder reads sortOrder from a rule, or nil when it has none.
func RuleSortOrder(raw []byte) *int {
	var obj struct {
		SortOrder *float64 `json:"sortOrder"`
	}
	if json.Unmarshal(raw, &obj) != nil || obj.SortOrder == nil {
		return nil
	}
	v := int(*obj.SortOrder)
	return &v
}

// sameSortOrder reports whether two optional sort orders are equal.
func sameSortOrder(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// applyInputHash hashes what qui-sync applies from its own side: the
// effective repo rule (customization merged in) and the sort-order
// override. Qui never sees this hash; it only tells whether the input
// changed since the last apply.
func applyInputHash(effective []byte, sortOverride *int) string {
	var obj map[string]any
	if err := json.Unmarshal(effective, &obj); err != nil || obj == nil {
		return sha256String(effective)
	}
	for _, k := range payloadStripFields {
		delete(obj, k)
	}
	if sortOverride != nil {
		obj["sortOrder"] = *sortOverride
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return sha256String(effective)
	}
	return sha256String(out)
}

// ruleStatus fills in pr.Status for a rule linked from state whose Qui
// rule exists. It also updates state where the plan learns something:
// a missing baseline, or an order the user set in Qui. It returns true
// when it changed state, so the caller saves it.
func ruleStatus(cfg *Config, state *ConsumerState, slug string, rr repoRule, entry *SubRuleStateData, liveRaw json.RawMessage, pr *SyncPlanRule) bool {
	effective, conflict, err := effectiveUpstream(cfg, slug, rr)
	if err != nil {
		conflict = &CustomizeConflict{Kind: "apply_failed", Reason: err.Error()}
	}
	if conflict != nil {
		pr.Status = RuleStatusNeedsReview
		pr.Conflict = conflict
		return false
	}
	dirty := false
	preserve := PreservedFieldsFor(entry)

	var ours bool
	if entry.AppliedInputHash != "" {
		ours = applyInputHash(effective, entry.SortOrderOverride) != entry.AppliedInputHash
	} else {
		// State from before v0.7.0: only the repo file's SHA is known.
		ours = sha256String(rr.Raw) != entry.AppliedSHA
	}

	// The user reordered rules in Qui since qui-sync last wrote this
	// one. Keep their order: it becomes the sort-order override, the
	// same as a priority set in qui-sync.
	override := entry.SortOrderOverride
	liveSort := RuleSortOrder(liveRaw)
	if entry.QuiSortOrder != nil && liveSort != nil && *liveSort != *entry.QuiSortOrder {
		v := *liveSort
		override = &v
		pr.SortOrder = v
		pr.SortOrderFrom = "override"
		newInput := ""
		if !ours && entry.AppliedInputHash != "" {
			newInput = applyInputHash(effective, override)
		}
		state.AdoptQuiSortOrder(slug, rr.RepoPath, v, newInput)
		dirty = true
	}

	quiHash := ManagedRuleHash(liveRaw, preserve)
	var theirs bool
	if entry.QuiHash != "" {
		theirs = quiHash != entry.QuiHash
	} else if !ours {
		// No baseline yet: state from before v0.7.0, or reading the
		// rule back after a write failed. With Auto on, older
		// versions rewrote the rule on every run, so Qui holds what
		// qui-sync wrote. Otherwise the rule counts as unchanged only
		// when it matches what an apply would write now.
		same := entry.AutoSync
		if !same {
			eff := rr
			eff.Raw = effective
			if want, err := buildUpdatePayload(eff, liveRaw, preserve, override); err == nil {
				same = ManagedRuleHash(want, preserve) == quiHash
			}
		}
		if same && quiHash != "" {
			state.SetRuleQuiHash(slug, rr.RepoPath, quiHash, liveSort)
			dirty = true
		} else {
			theirs = true
		}
	}
	// No baseline and something new on our side: there is no way to
	// tell whether the user also changed the rule. It shows as an
	// update, as it did before v0.7.0.

	// Both sides look changed, but Qui may already hold exactly what an
	// apply would write: qui-sync wrote it and stopped before saving
	// state (or the user made the same change). Then it is up to date;
	// record that, so the rule is not stuck as changed in Qui.
	if ours && theirs {
		eff := rr
		eff.Raw = effective
		if want, err := buildUpdatePayload(eff, liveRaw, preserve, override); err == nil && ManagedRuleHash(want, preserve) == quiHash && quiHash != "" && sameSortOrder(RuleSortOrder(want), liveSort) {
			state.RecordApply(slug, rr.RepoPath, entry.QuiRuleID, sha256String(rr.Raw))
			state.RecordApplyInput(slug, rr.RepoPath, applyInputHash(effective, override))
			state.SetRuleQuiHash(slug, rr.RepoPath, quiHash, liveSort)
			ours, theirs, dirty = false, false, true
		}
	}

	switch {
	case ours && theirs:
		pr.Status = RuleStatusUpdateAndChanged
	case theirs:
		pr.Status = RuleStatusChangedInQui
	case ours:
		pr.Status = RuleStatusUpdateAvailable
	default:
		pr.Status = RuleStatusUpToDate
	}
	return dirty
}

// effectiveUpstream returns the repo rule with the user's stored
// customization applied (Layer 2), or rr.Raw unchanged when there is
// none. A customization that cannot be read or applied cleanly comes
// back as a conflict: the rule must not be written, and the user
// resolves it (Re-capture or Drop). err is for a customization that
// failed to apply for another reason.
//
// The per-(sub, slug) save lock is held around load and apply so a
// concurrent toggle-OFF (which deletes the file) cannot land between
// the two.
func effectiveUpstream(cfg *Config, slug string, rr repoRule) (json.RawMessage, *CustomizeConflict, error) {
	cmu := customize.SaveLockFor(slug, rr.Slug)
	cmu.Lock()
	defer cmu.Unlock()
	cust, err := customize.LoadV2(cfg.Paths().State, slug, rr.Slug)
	if err != nil {
		// A file this build cannot read (a v0.5-format holdover, a
		// newer schema after a downgrade, or a corrupted file) routes
		// the rule to NeedsReview. Applying plain upstream instead
		// would overwrite the user's customized rule in Qui with no
		// warning.
		reason := err.Error()
		if errors.Is(err, customize.ErrUnsupportedV2Version) {
			reason = "This rule has a customization saved in a format this version of qui-sync cannot read. It was left unchanged in Qui. Open Customize and capture it again, or drop it to follow the repo."
		}
		return nil, &CustomizeConflict{Kind: "version_unsupported", Reason: reason}, nil
	}
	if cust == nil {
		return rr.Raw, nil, nil
	}
	applied, conflicts, err := customize.ApplyBridge(rr.Raw, cust)
	if err != nil {
		return nil, nil, fmt.Errorf("apply customization: %w", err)
	}
	// The first medium-or-high severity conflict blocks the rule. Low
	// and info conflicts still produce a usable effective rule.
	if c := firstBlockingConflict(conflicts); c != nil {
		return nil, &CustomizeConflict{Reason: c.Message, Kind: string(c.Reason)}, nil
	}
	return applied, nil, nil
}

// ---- payload builders ----

// buildCreatePayload starts from the repo JSON, strips server-assigned
// identity/timestamp fields, applies defaults for user-owned fields
// (enabled: false per design), and applies the user's sort-order override.
// The repo's placeholder trackers are sent as they are; the rule starts
// disabled, so it does nothing until the user sets real trackers.
func buildCreatePayload(rr repoRule, sortOverride *int) (json.RawMessage, error) {
	var obj map[string]any
	if err := json.Unmarshal(rr.Raw, &obj); err != nil {
		return nil, fmt.Errorf("parse repo rule: %w", err)
	}
	// Strip fields the server assigns.
	for _, k := range payloadStripFields {
		delete(obj, k)
	}
	for _, k := range neverFromRepo {
		delete(obj, k)
	}
	// Start all created rules disabled so the user reviews in Qui first.
	obj["enabled"] = false
	if sortOverride != nil {
		obj["sortOrder"] = *sortOverride
	}
	return json.Marshal(obj)
}

// repoOwnedFields are the rule fields the maintainer's export always
// writes when they have a value. When one is missing from the repo
// rule, the maintainer's rule has no value for it, so the update drops
// it instead of keeping the live value.
var repoOwnedFields = []string{"name", "conditions", "sortOrder"}

// payloadStripFields are server-assigned or qui-sync-only fields that
// never go into a PUT body.
var payloadStripFields = []string{"id", "instanceId", "_slug", "_description", "createdAt", "updatedAt"}

// neverFromRepo are fields of a Global rule that are about the user's own
// Qui: which of their instances it runs on, and the list Qui works out of
// instances it cannot run on. A repo file never sets them.
var neverFromRepo = []string{"instanceSelection", "willNotRunOn"}

// buildUpdatePayload builds the PUT body for an existing rule.
//
//  1. Start from the live rule, so a field the user's Qui has and the
//     repo file lacks survives the update. A newer Qui on the
//     subscriber's side may know fields the maintainer's export never
//     wrote; a PUT without them would reset them to Qui's default.
//  2. Overlay every field of the repo rule (the customize-merged one
//     when a customization exists), except the preserved fields.
//  3. Preserved fields (trackers, enabled, interval ...) keep the live
//     value, or stay absent when live has none.
//  4. A repo-owned field the repo rule lacks is removed.
//  5. Server fields are stripped, and a sort-order override wins.
//
// The overlay is per top-level field. A field inside conditions that
// only the live rule has is replaced along with the rest of
// conditions: the maintainer may have removed it on purpose, and the
// two cases cannot be told apart.
func buildUpdatePayload(rr repoRule, liveRaw json.RawMessage, preserveFields []string, sortOverride *int) (json.RawMessage, error) {
	var repo map[string]any
	if err := json.Unmarshal(rr.Raw, &repo); err != nil {
		return nil, fmt.Errorf("parse repo rule: %w", err)
	}
	var merged map[string]any
	if err := json.Unmarshal(liveRaw, &merged); err != nil {
		return nil, fmt.Errorf("parse live rule: %w", err)
	}
	if merged == nil {
		return nil, fmt.Errorf("parse live rule: not an object")
	}

	for _, k := range neverFromRepo {
		delete(repo, k)
	}
	preserved := make(map[string]bool, len(preserveFields))
	for _, f := range preserveFields {
		preserved[f] = true
	}
	for k, v := range repo {
		if !preserved[k] {
			merged[k] = v
		}
	}
	for _, f := range repoOwnedFields {
		if _, ok := repo[f]; !ok && !preserved[f] {
			delete(merged, f)
		}
	}
	for _, k := range payloadStripFields {
		delete(merged, k)
	}
	if sortOverride != nil {
		merged["sortOrder"] = *sortOverride
	}
	return json.Marshal(merged)
}

// ---- helpers ----

// sha256String computes a hex SHA256 of arbitrary bytes. Used to stamp
// applied_sha on a rule entry so v0.3 drift detection has something to
// compare against.
func sha256String(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
