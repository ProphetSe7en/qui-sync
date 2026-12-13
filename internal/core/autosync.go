package core

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"
)

// AutoSyncWorker runs in a background goroutine. On each tick it pulls
// every subscription, plans against the stored target instance, and
// applies only rules marked auto_sync=true. New rules (not in state)
// are always skipped — they need manual review first.
//
// The worker reads the pull interval from cfg on every tick so config
// changes (via UI reload) take effect without restart.
type AutoSyncWorker struct {
	cfg           func() *Config        // live config getter (Server.getConfig)
	consumerState func() *ConsumerState // live state getter
	newClient     func() (*QuiClient, error)
	stopCh        chan struct{}
}

func NewAutoSyncWorker(
	getCfg func() *Config,
	getState func() *ConsumerState,
	newClient func() (*QuiClient, error),
) *AutoSyncWorker {
	return &AutoSyncWorker{
		cfg:           getCfg,
		consumerState: getState,
		newClient:     newClient,
		stopCh:        make(chan struct{}),
	}
}

// Start begins the background loop. Call from main goroutine after
// the HTTP server is up. Blocks until Stop() is called or ctx is
// cancelled.
func (w *AutoSyncWorker) Start(ctx context.Context) {
	log.Println("[auto-sync] worker started")
	// Check every 30 seconds whether it's time to do a sync. This is
	// cheaper than recalculating a dynamic timer when config changes.
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	var lastRun time.Time

	for {
		select {
		case <-ctx.Done():
			log.Println("[auto-sync] worker stopped (context)")
			return
		case <-w.stopCh:
			log.Println("[auto-sync] worker stopped (explicit)")
			return
		case <-ticker.C:
			interval := ParsePullInterval(w.cfg().AutoPullInterval)
			if interval == 0 {
				continue // auto-sync disabled
			}
			if time.Since(lastRun) < interval {
				continue // not yet time
			}
			lastRun = time.Now()
			w.runOnce(ctx)
		}
	}
}

func (w *AutoSyncWorker) Stop() {
	close(w.stopCh)
}

func (w *AutoSyncWorker) runOnce(ctx context.Context) {
	cfg := w.cfg()
	state := w.consumerState()
	client, err := w.newClient()
	if err != nil {
		log.Printf("[auto-sync] client error: %v", err)
		return
	}

	slugs := state.ListSubscriptionSlugs()
	if len(slugs) == 0 {
		return
	}
	// Same order every tick, so the log reads the same way each time.
	sort.Strings(slugs)

	for _, slug := range slugs {
		if ctx.Err() != nil {
			return
		}
		// Older builds made a hidden subscription whose clone is a
		// symlink to the maintainer's working copy. Startup removes it
		// (RemoveLegacyLocalSubscription); this guard stays so a fetch
		// can never hard-reset that working copy.
		if slug == legacyLocalSlug {
			continue
		}
		sub := state.SubscriptionSnapshot(slug)
		if sub == nil || sub.TargetInstanceID == 0 {
			continue // no target set — skip
		}

		// Pull
		newSHA, err := PullSubscription(ctx, cfg, state, slug)
		if err != nil {
			log.Printf("[auto-sync] pull %s: %v", slug, err)
			continue
		}

		// Plan
		plan, err := PlanSync(ctx, cfg, client, state, slug, sub.TargetInstanceID)
		if err != nil {
			log.Printf("[auto-sync] plan %s: %v", slug, err)
			continue
		}
		// The plan may have given a rule's settings a new repo path.
		if sub = state.SubscriptionSnapshot(slug); sub == nil {
			continue
		}

		// Build decisions for auto-apply this tick. Three categories
		// of rule funnel in here:
		//
		//   1. State-backed rules with AutoSync=true: applied only when
		//      their status is update_available (repo or customization
		//      changed, Qui untouched), with PreservedFields keeping the
		//      user's enabled/trackers/intervals. A rule changed in Qui
		//      is logged and left alone.
		//   2. State-backed rules with AutoSync=false: skipped (the
		//      user has opted out of automatic updates for this rule).
		//   3. Brand-new rules (no state): auto-CREATED in the user's
		//      Qui with enabled=false. The user reviews and flips
		//      enabled=true in Qui themselves. Default AutoSync=true
		//      so future maintainer updates to the same rule also
		//      flow through; user can opt out via Plan UI later.
		//
		// Explicit "skip" decisions on state-backed rules are also
		// honoured — a user who said "no thanks" once doesn't get
		// the rule auto-applied later just because the maintainer
		// pushed an update to it.
		var decisions []SyncApplyDecision
		var changedInQui, waiting []string
		for _, pr := range plan.Rules {
			entry := sub.Rules[pr.RepoPath]
			if entry != nil && entry.LinkedAction == "skip" {
				continue
			}
			// Per-rule opt-out for state-backed rules.
			if entry != nil && !entry.AutoSync {
				continue
			}
			// Linked rules are written only when the repo side has
			// something new and the rule is untouched in Qui. A rule
			// the user changed in Qui is reported, never overwritten:
			// the user keeps their version or takes the repo's in the
			// Subscribe tab.
			if pr.Status != "" {
				switch pr.Status {
				case RuleStatusUpdateAvailable:
					// apply below
				case RuleStatusUpToDate:
					continue
				case RuleStatusChangedInQui, RuleStatusUpdateAndChanged:
					changedInQui = append(changedInQui, pr.RepoPath)
					continue
				default:
					// missing_in_qui, needs_review, a rule moved to or
					// from the Global folder, or Global rules out of
					// reach: nothing auto-sync can do. The Subscribe
					// tab shows them.
					waiting = append(waiting, pr.RepoPath)
					continue
				}
			}
			// Safety guard for new rules (no state yet): only let
			// create_new through. PlanSync's match-by-name fallback
			// can produce a non-state update_existing classification
			// when the maintainer's repo carries a rule with the same
			// NAME as one of the user's private Qui rules. Without
			// this guard, auto-sync would overwrite the user's
			// private rule with the maintainer's payload — they never
			// opted in to sharing it. Brand-new rules (truly absent
			// from Qui) still flow through as create_new.
			if !pr.FromState && pr.Action != "create_new" {
				continue
			}
			decisions = append(decisions, SyncApplyDecision{
				RepoPath:      pr.RepoPath,
				Action:        pr.Action,
				QuiRuleID:     pr.QuiRuleID,
				QuiInstanceID: pr.QuiInstanceID,
				// Persist AutoSync=true on auto-created new rules so
				// future maintainer changes also flow through without
				// the user having to revisit the Plan UI.
				AutoSync: true,
				SortOrderOverride: func() *int {
					if pr.SortOrderFrom == "override" {
						v := pr.SortOrder
						return &v
					}
					return nil
				}(),
			})
		}

		// Removed-by-maintainer: rules state once linked but the repo
		// no longer carries. For each AutoSync entry that we haven't
		// already flipped, queue a deactivate. The "AlreadyDeactivated"
		// guard makes the operation idempotent across ticks so we don't
		// spam Qui with no-op PUTs or fire duplicate notifications.
		var deactivate []string
		for _, rem := range plan.Removed {
			if !rem.AutoSync || rem.AlreadyDeactivated || rem.Hold != "" {
				continue
			}
			deactivate = append(deactivate, rem.RepoPath)
		}

		if len(changedInQui) > 0 {
			log.Printf("[auto-sync] %s: %d rule(s) changed in Qui, left as they are: %s", slug, len(changedInQui), strings.Join(changedInQui, ", "))
		}
		if len(waiting) > 0 {
			log.Printf("[auto-sync] %s: %d rule(s) need a look in the Subscribe tab, left as they are: %s", slug, len(waiting), strings.Join(waiting, ", "))
		}
		if len(decisions) == 0 && len(deactivate) == 0 {
			log.Printf("[auto-sync] %s: pulled %s, no auto-sync rules with changes", slug, newSHA[:7])
			continue
		}

		result, err := ApplySync(ctx, cfg, client, state, slug, SyncApplyRequest{
			QuiInstanceID:        sub.TargetInstanceID,
			Decisions:            decisions,
			DeactivateRemoved:    deactivate,
			OnlyIfUnchangedInQui: true,
		})
		if err != nil {
			log.Printf("[auto-sync] apply %s: %v", slug, err)
			continue
		}

		nC := len(result.Created)
		nU := len(result.Updated)
		nF := len(result.Failed)
		nD := len(result.Deactivated)
		log.Printf("[auto-sync] %s: %d created, %d updated, %d deactivated, %d failed, %d need review (backup %s)", slug, nC, nU, nD, nF, len(result.NeedsReview), result.Backup)
		// Rules held back for review are left unchanged in Qui. Name
		// them, since auto-sync has no UI of its own: without this line
		// a rule with an unreadable customization stops updating with
		// no visible reason.
		for _, la := range result.LeftAlone {
			log.Printf("[auto-sync] %s: %s was changed in Qui while syncing, left as it is", slug, la.RepoPath)
		}
		for _, nr := range result.NeedsReview {
			kind := ""
			if nr.Conflict != nil {
				kind = nr.Conflict.Kind
			}
			log.Printf("[auto-sync] %s: %s held for review (%s), left unchanged in Qui; open it in the Subscribe tab", slug, nr.RepoPath, kind)
		}
		// Notifications for deactivations land in v0.5 with the proper
		// agents pattern from docs/notification-agents-pattern.md —
		// don't add a one-off Discord call here. Users see the result
		// via the Plan UI "Deactivated"/"Re-enabled" badges plus the
		// server log line above; that's enough for v0.4 ship.
	}
}
