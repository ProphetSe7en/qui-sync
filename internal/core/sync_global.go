package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Global rules in a subscription. A rule the maintainer shares from the
// Global folder goes to the subscriber's Global rules, and everything
// else to the chosen instance. Where a rule was put is remembered, so a
// rule that is already in use never changes place by itself.

// liveRules is what Qui holds for one plan: the rules on the instance and
// the Global rules. Qui numbers both from the same series, so an id is
// never used twice.
type liveRules struct {
	byID   map[int]Automation
	where  map[int]int
	in     map[int][]Automation
	byName map[int]map[string][]Automation
}

func newLiveRules(instanceID int, instance, global []Automation) *liveRules {
	l := &liveRules{
		byID:   map[int]Automation{},
		where:  map[int]int{},
		in:     map[int][]Automation{GlobalID: global},
		byName: map[int]map[string][]Automation{GlobalID: {}},
	}
	// A sync of Global rules alone has no instance.
	if instanceID != GlobalID {
		l.in[instanceID] = instance
		l.byName[instanceID] = map[string][]Automation{}
	}
	for where, rules := range l.in {
		for _, r := range rules {
			l.byID[r.ID] = r
			l.where[r.ID] = where
			// Every rule per name: Qui allows the same name twice, and a
			// restore of two same-name rules brings both back.
			name := strings.TrimSpace(r.Name)
			l.byName[where][name] = append(l.byName[where][name], r)
		}
	}
	return l
}

// get returns rule id when it lives at where.
func (l *liveRules) get(where, id int) (Automation, bool) {
	r, ok := l.byID[id]
	if !ok || l.where[id] != where {
		return Automation{}, false
	}
	return r, true
}

func (l *liveRules) has(where, id int) bool {
	_, ok := l.get(where, id)
	return ok
}

func (l *liveRules) lastNamed(where int, name string) (Automation, bool) {
	rules := l.byName[where][strings.TrimSpace(name)]
	if len(rules) == 0 {
		return Automation{}, false
	}
	return rules[len(rules)-1], true
}

// entryInPlan reports whether a state entry says anything about a plan
// for instanceID. Global rules belong to every plan. An entry for another
// instance does not: the subscription's target was changed.
func entryInPlan(e *SubRuleStateData, instanceID int) bool {
	return e != nil && (e.QuiInstanceID == instanceID || e.QuiInstanceID == GlobalID)
}

// ruleTarget returns where a repo rule lives or would be created: where
// it was put before, or else where the maintainer shares it.
func ruleTarget(rr repoRule, e *SubRuleStateData, instanceID int) int {
	if entryInPlan(e, instanceID) && e.LinkedAction != "" {
		return e.QuiInstanceID
	}
	if rr.Global {
		return GlobalID
	}
	return instanceID
}

// linkedGlobal reports whether the subscription already links Global rule
// id to one of its rules.
func linkedGlobal(sub *SubscriptionStateData, id int) bool {
	for _, e := range sub.Rules {
		if e.QuiInstanceID == GlobalID && e.LinkedAction == "update_existing" && e.QuiRuleID == id {
			return true
		}
	}
	return false
}

// sameGlobal returns the user's own Global rule with the same name as a
// repo rule, unless the subscription links it to another rule already.
func sameGlobal(sub *SubscriptionStateData, live *liveRules, name string) int {
	for _, g := range live.byName[GlobalID][strings.TrimSpace(name)] {
		if !linkedGlobal(sub, g.ID) {
			return g.ID
		}
	}
	return 0
}

// fromCategory reports whether a rule was in cat before the maintainer
// moved it to or from the Global folder.
func fromCategory(e *SubRuleStateData, cat string) bool {
	return e != nil && cat != "" && e.FromCategory == cat
}

// sameRuleAfterMove checks that a Global rule with the id of a rule that
// left the instance is that rule: it still has its content, or its name.
func sameRuleAfterMove(g Automation, repoPath string, repoRules []repoRule, e *SubRuleStateData) bool {
	if e.QuiHash != "" && ManagedRuleHash(g.Raw, PreservedFieldsFor(e)) == e.QuiHash {
		return true
	}
	for _, rr := range repoRules {
		if rr.RepoPath == repoPath && sameNameAfterMove(g.Name, rr.Name) {
			return true
		}
	}
	name, _, _ := strings.Cut(g.Name, " (imported")
	_, slug, _ := strings.Cut(repoPath, "/")
	return slug != "" && Slugify(name) == slug
}

// ruleMove is one rule whose file moved between folders.
type ruleMove struct {
	from, to string
	// target is where the rule belongs from now on. 0 leaves it.
	target int
}

type ruleMoves struct {
	// settled moves change nothing in Qui, so only state has to follow.
	settled []ruleMove
	// open moves are the user's to decide: new repo path -> old one.
	open map[string]string
	// alsoMoved holds old paths whose rule is in the repository on the
	// other side of the line, whatever became of it there: the same rule
	// was in several folders, or both files existed for a while. Only the
	// user can tell whether their copy has been replaced.
	alsoMoved map[string]bool
}

// findMoves pairs rules that left their folder with a rule of the same
// slug that turned up across the line between the Global folder and the
// others. Without it such a move would look like one rule removed and a
// new one added, and auto-sync would turn the old one off and add the new
// one turned off: the rule would stop working without anyone noticing.
func findMoves(cloneDir string, repoRules []repoRule, sub *SubscriptionStateData, instanceID int, live *liveRules, globalErr error) ruleMoves {
	out := ruleMoves{open: map[string]string{}, alsoMoved: map[string]bool{}}
	inRepo := map[string]bool{}
	for _, rr := range repoRules {
		inRepo[rr.RepoPath] = true
	}
	gone := map[string][]string{} // slug -> old repo paths
	for path, e := range sub.Rules {
		cat, slug, ok := strings.Cut(path, "/")
		if !ok || inRepo[path] || !entryInPlan(e, instanceID) || e.LinkedAction == "" {
			continue
		}
		if sub.TargetCategory != "" && cat != sub.TargetCategory && !fromCategory(e, sub.TargetCategory) {
			continue
		}
		gone[slug] = append(gone[slug], path)
	}
	for _, rr := range repoRules {
		for _, p := range gone[rr.Slug] {
			cat, _, _ := strings.Cut(p, "/")
			wasGlobal := cat == GlobalCategory || isGlobalFolder(filepath.Join(cloneDir, cat))
			if wasGlobal != rr.Global && sub.Rules[p].LinkedAction == "update_existing" {
				out.alsoMoved[p] = true
			}
		}
	}
	// Linked to a rule that is still there first, then linked, then the
	// rest, and by path, so every plan picks the same one.
	rank := func(path string) int {
		e := sub.Rules[path]
		switch {
		case e.LinkedAction != "update_existing":
			return 2
		case !live.has(e.QuiInstanceID, e.QuiRuleID):
			return 1
		}
		return 0
	}
	globalUnknown := globalErr != nil && !errors.Is(globalErr, ErrGlobalRulesUnsupported)
	taken := map[string]bool{}
	for _, rr := range repoRules {
		if e := sub.Rules[rr.RepoPath]; entryInPlan(e, instanceID) && e.LinkedAction != "" {
			continue
		}
		var paths []string
		for _, p := range gone[rr.Slug] {
			cat, _, _ := strings.Cut(p, "/")
			wasGlobal := cat == GlobalCategory || isGlobalFolder(filepath.Join(cloneDir, cat))
			if wasGlobal != rr.Global && !taken[p] {
				paths = append(paths, p)
			}
		}
		if len(paths) == 0 {
			continue
		}
		sort.Slice(paths, func(i, j int) bool {
			if a, b := rank(paths[i]), rank(paths[j]); a != b {
				return a < b
			}
			return paths[i] < paths[j]
		})
		from := paths[0]
		taken[from] = true
		e := sub.Rules[from]
		home := ruleTarget(rr, nil, instanceID)
		switch {
		case e.LinkedAction != "update_existing":
			// Skipped, or not created yet. A skipped rule that is still
			// linked keeps its link.
			m := ruleMove{from: from, to: rr.RepoPath}
			if e.QuiRuleID == 0 {
				m.target = home
			}
			out.settled = append(out.settled, m)
		case e.QuiInstanceID == home:
			out.settled = append(out.settled, ruleMove{from: from, to: rr.RepoPath})
		case live.has(e.QuiInstanceID, e.QuiRuleID), globalUnknown, e.QuiInstanceID == GlobalID && globalErr != nil:
			out.open[rr.RepoPath] = from
		default:
			// The user deleted the rule in Qui. It stays deleted: the
			// plan shows it as missing under its new path.
			out.settled = append(out.settled, ruleMove{from: from, to: rr.RepoPath, target: home})
		}
	}
	return out
}

// removedWhere returns where a rule that left the repository lives.
func removedWhere(e *SubRuleStateData, instanceID int) int {
	if e != nil && e.QuiInstanceID == GlobalID {
		return GlobalID
	}
	return instanceID
}

func inRepo(repoByPath map[string]repoRule, path string) bool {
	_, ok := repoByPath[path]
	return ok
}

// updateLinkedRule writes the repo version of a rule over the Qui rule it
// is linked to and records the link. It returns false when nothing was
// written, with the reason in out.Error or out.Conflict.
//
// The order of the layers:
//
//	repo rule → the user's customization → fields the user owns → PUT
//
// A customization that cannot be read or applied is a conflict for the
// user to resolve (capture again or drop), never a broken merge in Qui.
func updateLinkedRule(ctx context.Context, cfg *Config, client *QuiClient, state *ConsumerState, slug string, rr repoRule, target int, liveRaw json.RawMessage, d SyncApplyDecision, out *SyncApplyOutcome) bool {
	effective, conflict, err := effectiveUpstream(cfg, slug, rr)
	if err != nil {
		out.Error = err.Error()
		return false
	}
	if conflict != nil {
		out.Conflict = conflict
		return false
	}
	preserve := PreservedFieldsFor(state.SubscriptionSnapshot(slug).Rules[rr.RepoPath])
	merged := rr
	merged.Raw = effective
	payload, err := buildUpdatePayload(merged, liveRaw, preserve, d.SortOrderOverride)
	if err != nil {
		out.Error = err.Error()
		return false
	}
	if err := client.UpdateRule(ctx, target, out.QuiRuleID, payload); err != nil {
		out.Error = err.Error()
		return false
	}
	state.SetRuleDecision(slug, rr.RepoPath, target, out.QuiRuleID, "update_existing", d.SortOrderOverride)
	state.RecordApply(slug, rr.RepoPath, out.QuiRuleID, sha256String(rr.Raw))
	state.RecordApplyInput(slug, rr.RepoPath, applyInputHash(effective, d.SortOrderOverride))
	// The Qui baseline still describes the rule before this write;
	// recordQuiHashes sets the new one at the end. Until then there is
	// none, so a state saved partway (after a create) cannot show this
	// rule as changed in Qui.
	state.SetRuleQuiHash(slug, rr.RepoPath, "", nil)
	// Both true and false must take effect at Apply time.
	state.SetRuleAutoSync(slug, rr.RepoPath, d.AutoSync)
	// A re-apply of any kind brings a rule that was turned off because
	// the maintainer removed it back to a normal state.
	state.ClearDeactivatedBecauseRemoved(slug, rr.RepoPath)
	return true
}

// followMovedFile carries out the user's answer for a rule the maintainer
// moved to or from the Global folder. Keeping it in place changes only
// what qui-sync remembers. Moving it to Global moves the user's own rule
// in Qui, so its trackers and other settings come along, and then writes
// the repo version, unless the user had changed the rule in Qui: that is
// shown in the next plan like any other change.
func followMovedFile(ctx context.Context, cfg *Config, client *QuiClient, state *ConsumerState, slug string, instanceID int, rr repoRule, live *liveRules, oldStillInRepo bool, d SyncApplyDecision, out *SyncApplyOutcome, result *SyncApplyResult) error {
	_, fromSlug, _ := strings.Cut(d.MovedFrom, "/")
	entry := state.SubscriptionSnapshot(slug).Rules[d.MovedFrom]
	if entry == nil || entry.LinkedAction != "update_existing" || !entryInPlan(entry, instanceID) || oldStillInRepo || fromSlug != rr.Slug {
		return errors.New("the rule no longer looks like one that was moved; plan again")
	}
	out.QuiRuleID = entry.QuiRuleID
	out.QuiInstanceID = entry.QuiInstanceID

	if d.Action == ActionKeepInPlace {
		if !state.MoveRuleEntry(slug, d.MovedFrom, rr.RepoPath, instanceID) {
			return errors.New("the rule already has settings under its new folder; plan again")
		}
		result.Kept = append(result.Kept, *out)
		return nil
	}

	if !rr.Global || entry.QuiInstanceID != instanceID {
		return errors.New("this rule is not shared as a Global rule")
	}
	before, ok := live.get(instanceID, entry.QuiRuleID)
	if !ok {
		return fmt.Errorf("rule #%d no longer exists in Qui instance %d", entry.QuiRuleID, instanceID)
	}
	if taken := state.SubscriptionSnapshot(slug).Rules[rr.RepoPath]; entryInPlan(taken, instanceID) && taken.LinkedAction != "" {
		return errors.New("the rule already has settings under its new folder; plan again")
	}
	if d.Action == ActionUseExistingGlobal {
		global, ok := live.get(GlobalID, d.QuiRuleID)
		if !ok {
			return errors.New("the Global rule you already had is gone; plan again")
		}
		// Turning off the instance's rule would leave it with none.
		if slices.Contains(global.ExcludedOn, instanceID) {
			return fmt.Errorf("your Global rule %q does not run on this instance. Add the instance to the rule in Qui, then plan again", global.Name)
		}
		if before.Enabled {
			if err := turnOffRule(ctx, client, instanceID, before); err != nil {
				return err
			}
		}
		// Skipped with no link: the Global rule belongs to whatever put
		// it there, and two subscriptions must not both write it.
		state.MoveRuleEntry(slug, d.MovedFrom, rr.RepoPath, instanceID)
		state.SkipWithoutLink(slug, rr.RepoPath, GlobalID)
		out.QuiRuleID = 0
		out.QuiInstanceID = GlobalID
		result.Skipped = append(result.Skipped, *out)
		return nil
	}
	// The plan may be older than a move from another subscription.
	if sameGlobal(state.SubscriptionSnapshot(slug), live, rr.Name) != 0 {
		return fmt.Errorf("you already have a Global rule named %q; plan again to use that one", rr.Name)
	}
	if err := client.MoveRuleToGlobal(ctx, instanceID, entry.QuiRuleID); err != nil {
		return err
	}
	state.MoveRuleEntry(slug, d.MovedFrom, rr.RepoPath, instanceID)
	state.SetRuleTarget(slug, rr.RepoPath, GlobalID)
	out.QuiInstanceID = GlobalID
	// The rule is in its new place in Qui now. Save that at once, so a
	// stop before the end cannot leave it looking deleted.
	if err := state.Save(cfg.Paths().State); err != nil {
		log.Printf("[sync] %s: save state after moving Qui rule #%d to Global: %v", rr.RepoPath, entry.QuiRuleID, err)
	}
	// With nothing to compare against, the rule counts as changed, so no
	// edit is lost.
	changed := entry.QuiHash == "" || ManagedRuleHash(before.Raw, PreservedFieldsFor(entry)) != entry.QuiHash
	if changed {
		result.Moved = append(result.Moved, *out)
		return nil
	}
	list, err := client.ListGlobalAutomations(ctx)
	if err != nil {
		return fmt.Errorf("the rule was moved to Global, but its update failed: %w", err)
	}
	for _, g := range list {
		if g.ID != entry.QuiRuleID {
			continue
		}
		if !updateLinkedRule(ctx, cfg, client, state, slug, rr, GlobalID, g.Raw, d, out) {
			if out.Conflict != nil {
				result.NeedsReview = append(result.NeedsReview, *out)
				return nil
			}
			return fmt.Errorf("the rule was moved to Global, but its update failed: %s", out.Error)
		}
		out.updated = true
		result.Moved = append(result.Moved, *out)
		return nil
	}
	return errors.New("Qui moved the rule to Global but does not list it there; plan again")
}

// listInstanceRules lists the rules on the instance a sync is for. A sync
// of Global rules alone (instanceID GlobalID) has no instance.
func listInstanceRules(ctx context.Context, client *QuiClient, instanceID int) ([]Automation, error) {
	if instanceID == GlobalID {
		return nil, nil
	}
	return client.ListAutomations(ctx, instanceID)
}

// SubscriptionGlobalRules counts the rules a subscription takes (the
// folder it follows, or every folder) and how many of them are shared as
// Global rules.
func SubscriptionGlobalRules(cloneDir, category string) (global, total int) {
	rules, err := listRepoRules(cloneDir)
	if err != nil {
		return 0, 0
	}
	for _, rr := range rules {
		if category != "" && rr.Category != category {
			continue
		}
		total++
		if rr.Global {
			global++
		}
	}
	return global, total
}

// GlobalOnly reports whether every rule a subscription takes is shared as
// a Global rule. Such a subscription needs no instance. A clone without
// rules is not Global only.
func GlobalOnly(cloneDir, category string) bool {
	global, total := SubscriptionGlobalRules(cloneDir, category)
	return total > 0 && global == total
}

// ErrNeedsInstance: a sync without an instance for a subscription whose
// rules need one.
var ErrNeedsInstance = errors.New("choose an instance to sync to")

// checkGlobalOnlySync refuses a sync without an instance when the
// subscription has rules that belong on one: rules outside a Global
// folder, or rules it already placed on an instance.
func checkGlobalOnlySync(cloneDir string, sub *SubscriptionStateData) error {
	if !GlobalOnly(cloneDir, sub.TargetCategory) {
		return fmt.Errorf("this subscription has rules that are not Global rules: %w", ErrNeedsInstance)
	}
	for repoPath, e := range sub.Rules {
		if e != nil && e.LinkedAction != "" && e.QuiInstanceID > 0 {
			return fmt.Errorf("%s is on instance %d in your Qui: %w", repoPath, e.QuiInstanceID, ErrNeedsInstance)
		}
	}
	return nil
}
