package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// BackupTimestampLayout is the directory name format for a single
// backup snapshot. Sortable, filesystem-safe, readable at a glance.
const BackupTimestampLayout = "2006-01-02_15-04-05"

// InstanceBackupDir returns the <data-volume>/backups-full/<instance-id>/
// root where that instance's snapshots are stored. GlobalBackupID gives
// <data-volume>/backups-full/global/.
func InstanceBackupDir(cfg *Config, instanceID int) string {
	if instanceID == GlobalBackupID {
		return filepath.Join(cfg.Paths().FullBackups, GlobalBackupName)
	}
	return filepath.Join(cfg.Paths().FullBackups, strconv.Itoa(instanceID))
}

// CreateBackup snapshots every automation in a Qui instance into a
// timestamped directory under /data/backups-full/<instance-id>/. Full
// 1:1 copy — no stripping, no placeholders. Returns the absolute path
// of the created directory and the number of rules written.
//
// Writes go to a sibling "<ts>.tmp" directory first and get atomically
// renamed to the final "<ts>" path only on success. A context-cancel,
// write error, or container kill mid-backup leaves a .tmp directory
// that the retention pruner skips (unparseable timestamp) and a future
// cleanup pass can sweep — the finished list never contains partial
// snapshots.
//
// With GlobalBackupID it backs up the Global rules instead. When there
// are none it writes nothing and returns ErrNoGlobalRules, so a Qui that
// does not use them gets no row of empty snapshots.
//
// Used by both the manual "Backup now" button and the background
// scheduler so the on-disk shape is identical regardless of trigger.
func CreateBackup(ctx context.Context, cfg *Config, client *QuiClient, instanceID int) (dir string, ruleCount int, err error) {
	if instanceID <= 0 && instanceID != GlobalBackupID {
		return "", 0, fmt.Errorf("invalid instance id %d", instanceID)
	}
	// Serialise concurrent CreateBackup calls for the same instance so
	// two firings landing in the same second can't collide on the
	// `<ts>.tmp` working dir or the final os.Rename. Different
	// instances still run in parallel — see lockForInstanceBackup.
	mu := lockForInstanceBackup(instanceID)
	mu.Lock()
	defer mu.Unlock()
	var rules []Automation
	if instanceID == GlobalBackupID {
		rules, err = client.ListGlobalAutomations(ctx)
		if err == nil && len(rules) == 0 {
			err = ErrNoGlobalRules
		}
		if err != nil {
			return "", 0, fmt.Errorf("Global rules: %w", err)
		}
	} else if rules, err = client.ListAutomations(ctx, instanceID); err != nil {
		return "", 0, fmt.Errorf("list automations (instance %d): %w", instanceID, err)
	}
	dir, err = writeSnapshotLocked(ctx, cfg, instanceID, rules, BackupKindScheduled)
	if errors.Is(err, errBackupExists) && takenJustNow(dir) {
		// Two schedules set to the same time that cover the same
		// instance, or the Global rules, which every schedule covers,
		// both get here in the same second. The first one's snapshot
		// serves both.
		return dir, len(rules), nil
	}
	if err != nil {
		return "", 0, err
	}
	return dir, len(rules), nil
}

// takenJustNow reports whether a snapshot was written moments ago. When
// the clocks go back, an hourly schedule meets its own name from an hour
// earlier, and that snapshot does not count as a new backup.
func takenJustNow(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && time.Since(info.ModTime()).Abs() < time.Minute
}

// errBackupExists is returned, with the path of the existing snapshot,
// when a scheduled snapshot was already taken in the same second.
var errBackupExists = errors.New("backup already exists")

// writeSnapshotLocked writes rules as one snapshot directory named
// after the current time and kind. The caller holds the instance's
// backup lock. Writes go to "<name>.tmp" and are renamed into place
// only when every file is written.
func writeSnapshotLocked(ctx context.Context, cfg *Config, instanceID int, rules []Automation, kind string) (dir string, err error) {
	ts := time.Now().Format(BackupTimestampLayout)
	base := InstanceBackupDir(cfg, instanceID)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("mkdir backup dir: %w", err)
	}
	// Two snapshots of one instance in the same second get a sequence
	// number, one higher than any snapshot of that second, so a number
	// freed by retention is never reused and order stays by time. A
	// scheduled snapshot keeps the bare timestamp, which the age-based
	// pruner needs; for it a clash stays an error as before.
	seq := 1
	if kind != BackupKindScheduled {
		seq = nextBackupSeq(base, ts)
	}
	finalDir := filepath.Join(base, backupDirName(ts, seq, kind))
	if _, statErr := os.Lstat(finalDir); statErr == nil {
		return finalDir, fmt.Errorf("%w: %s", errBackupExists, filepath.Base(finalDir))
	} else if !os.IsNotExist(statErr) {
		return "", fmt.Errorf("check backup dir: %w", statErr)
	}
	tmpDir := finalDir + ".tmp"
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir backup tmp: %w", err)
	}
	// Ensure we never leave a partial .tmp around on any failure path.
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	for _, rule := range rules {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		data, mErr := json.MarshalIndent(json.RawMessage(rule.Raw), "", "  ")
		if mErr != nil {
			data = rule.Raw
		}
		if wErr := os.WriteFile(filepath.Join(tmpDir, snapshotFileName(rule)), data, 0o644); wErr != nil {
			return "", fmt.Errorf("write %s: %w", snapshotFileName(rule), wErr)
		}
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		return "", fmt.Errorf("finalize backup: %w", err)
	}
	return finalDir, nil
}

func snapshotFileName(rule Automation) string {
	return fmt.Sprintf("%s_%d.json", Slugify(rule.Name), rule.ID)
}

// ListInstanceBackups returns the timestamp strings of every backup
// under instance <id>, sorted newest-first. Missing directory returns
// an empty slice without error — nothing to list is not a failure.
func ListInstanceBackups(cfg *Config, instanceID int) ([]string, error) {
	dir := InstanceBackupDir(cfg, instanceID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// Skip in-progress backups — CreateBackup writes to <ts>.tmp
		// and renames to <ts> only on success. A lingering .tmp is
		// a crashed or interrupted backup.
		if strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// PruneInstanceBackups applies the retention policy to a single
// instance's snapshots and returns the list of timestamps deleted.
//
// Retention semantics:
//   - If keepLastN > 0, the newest keepLastN snapshots are always kept
//     regardless of age.
//   - If retentionDays > 0, snapshots older than that age are candidates
//     for removal, but only beyond the keepLastN floor.
//   - If retentionDays is 0, nothing is ever removed, whatever
//     keepLastN says.
//   - Both rules combine: "delete snapshots older than retentionDays AND
//     outside the keepLastN most recent".
func PruneInstanceBackups(cfg *Config, instanceID int, retentionDays, keepLastN int, now time.Time) ([]string, error) {
	if retentionDays <= 0 {
		return nil, nil
	}
	all, err := ListInstanceBackups(cfg, instanceID)
	if err != nil {
		return nil, err
	}
	// Snapshots qui-sync takes on its own before a write have their own
	// retention (PruneAutoBackups). Leave them out here, both from the
	// deletions and from the keepLastN count.
	var timestamps []string
	for _, name := range all {
		if BackupKindOf(name) == BackupKindScheduled {
			timestamps = append(timestamps, name)
		}
	}

	// timestamps is sorted newest-first. Keep the first keepLastN as
	// the "protected" floor; consider the rest for age-based eviction.
	var deleted []string
	for i, ts := range timestamps {
		if keepLastN > 0 && i < keepLastN {
			continue
		}
		t, err := time.Parse(BackupTimestampLayout, ts)
		if err != nil {
			// Unparseable timestamp: leave it alone, don't risk
			// deleting a snapshot we can't date.
			continue
		}
		if now.Sub(t) <= time.Duration(retentionDays)*24*time.Hour {
			continue // within retention window
		}
		if err := os.RemoveAll(filepath.Join(InstanceBackupDir(cfg, instanceID), ts)); err != nil {
			return deleted, fmt.Errorf("remove %s: %w", ts, err)
		}
		deleted = append(deleted, ts)
	}
	return deleted, nil
}

// PruneAllBackups enumerates every instance that has a backup directory
// and prunes each according to the shared retention config. Used by the
// scheduler after a successful round of backups.
func PruneAllBackups(cfg *Config, retentionDays, keepLastN int, now time.Time) (map[int][]string, error) {
	base := cfg.Paths().FullBackups
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := map[int][]string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id, err := strconv.Atoi(e.Name())
		if e.Name() == GlobalBackupName {
			id, err = GlobalBackupID, nil
		}
		if err != nil {
			continue
		}
		deleted, err := PruneInstanceBackups(cfg, id, retentionDays, keepLastN, now)
		// Always record whatever was successfully deleted, even on
		// mid-loop failure — losing partial results would make the
		// caller's "pruned N snapshots" log misleading.
		if len(deleted) > 0 {
			out[id] = deleted
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
