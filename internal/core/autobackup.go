package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Backup kinds. A scheduled or manual snapshot is named by its
// timestamp alone. Snapshots qui-sync takes by itself before it writes
// to Qui carry the kind as a suffix, "<timestamp>_before-sync", so the
// Backups page can label them and so they get their own retention.
const (
	BackupKindScheduled     = ""
	BackupKindBeforeSync    = "before-sync"
	BackupKindBeforeRestore = "before-restore"
)

// AutoBackupKeep is how many snapshots of each automatic kind are kept
// per instance. Scheduled retention settings do not touch them.
const AutoBackupKeep = 10

var autoBackupKinds = []string{BackupKindBeforeSync, BackupKindBeforeRestore}

// backupDirName builds a snapshot directory name. seq is 1 for the
// first snapshot in a second; later ones in the same second get
// "-<seq>" after the timestamp.
func backupDirName(ts string, seq int, kind string) string {
	name := ts
	if seq > 1 {
		name += "-" + strconv.Itoa(seq)
	}
	if kind != BackupKindScheduled {
		name += "_" + kind
	}
	return name
}

// BackupKindOf returns the kind encoded in a snapshot directory name,
// or BackupKindScheduled when the name carries none.
func BackupKindOf(name string) string {
	for _, k := range autoBackupKinds {
		if strings.HasSuffix(name, "_"+k) {
			return k
		}
	}
	return BackupKindScheduled
}

// backupSortKey splits a snapshot name into its timestamp and sequence
// number, so names from the same second order by sequence instead of
// as strings ("-10" would sort before "-2").
func backupSortKey(name string) (string, int) {
	kind := BackupKindOf(name)
	if kind != BackupKindScheduled {
		name = strings.TrimSuffix(name, "_"+kind)
	}
	if len(name) > len(BackupTimestampLayout)+1 && name[len(BackupTimestampLayout)] == '-' {
		if n, err := strconv.Atoi(name[len(BackupTimestampLayout)+1:]); err == nil {
			return name[:len(BackupTimestampLayout)], n
		}
	}
	return name, 1
}

// nextBackupSeq returns the sequence number for a new snapshot taken
// at ts: one more than the highest number already used in that second,
// counting every kind and any leftover .tmp directory.
func nextBackupSeq(base, ts string) int {
	entries, err := os.ReadDir(base)
	if err != nil {
		return 1
	}
	maxSeq := 0
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".tmp")
		if !strings.HasPrefix(name, ts) {
			continue
		}
		if t, n := backupSortKey(name); t == ts && n > maxSeq {
			maxSeq = n
		}
	}
	return maxSeq + 1
}

// listAutoBackups returns the snapshots of one automatic kind for an
// instance, newest first.
func listAutoBackups(cfg *Config, instanceID int, kind string) ([]string, error) {
	all, err := ListInstanceBackups(cfg, instanceID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range all {
		if BackupKindOf(name) == kind {
			out = append(out, name)
		}
	}
	SortBackupsNewestFirst(out, func(n string) string { return n })
	return out, nil
}

// SortBackupsNewestFirst orders snapshots by time, newest first. Names
// from the same second order by sequence number, so "-10" comes after
// "-2" and a snapshot without a number is the first of its second.
func SortBackupsNewestFirst[T any](items []T, name func(T) string) {
	sort.SliceStable(items, func(i, j int) bool {
		ti, si := backupSortKey(name(items[i]))
		tj, sj := backupSortKey(name(items[j]))
		if ti != tj {
			return ti > tj
		}
		return si > sj
	})
}

// BackupBeforeWrite snapshots an instance's rules before qui-sync
// changes them. rules is the list the caller just fetched, so the
// snapshot shows exactly what the write starts from.
//
// When the newest snapshot of the same kind already holds the same
// rules (ignoring updatedAt, which Qui bumps on every save), no new
// snapshot is written and that one's name is returned. Repeated
// auto-sync runs over an unchanged Qui then keep one snapshot instead
// of filling the retention with copies.
//
// Older snapshots of the kind beyond AutoBackupKeep are removed
// afterwards. A failed cleanup is not an error: the snapshot exists.
func BackupBeforeWrite(ctx context.Context, cfg *Config, instanceID int, rules []Automation, kind string) (name string, err error) {
	if kind == BackupKindScheduled {
		return "", fmt.Errorf("BackupBeforeWrite needs an automatic kind")
	}
	if instanceID <= 0 && instanceID != GlobalBackupID {
		return "", fmt.Errorf("invalid instance id %d", instanceID)
	}
	mu := lockForInstanceBackup(instanceID)
	mu.Lock()
	defer mu.Unlock()

	existing, err := listAutoBackups(cfg, instanceID, kind)
	if err != nil {
		return "", fmt.Errorf("list backups: %w", err)
	}
	if len(existing) > 0 {
		dir := filepath.Join(InstanceBackupDir(cfg, instanceID), existing[0])
		if snapshotMatches(dir, rules) {
			return existing[0], nil
		}
	}
	dir, err := writeSnapshotLocked(ctx, cfg, instanceID, rules, kind)
	if err != nil {
		return "", err
	}
	_, _ = pruneAutoBackupsLocked(cfg, instanceID, kind, AutoBackupKeep)
	return filepath.Base(dir), nil
}

// PruneAutoBackups removes the oldest snapshots of an automatic kind
// beyond keep, and returns the names it removed.
func PruneAutoBackups(cfg *Config, instanceID int, kind string, keep int) ([]string, error) {
	mu := lockForInstanceBackup(instanceID)
	mu.Lock()
	defer mu.Unlock()
	return pruneAutoBackupsLocked(cfg, instanceID, kind, keep)
}

func pruneAutoBackupsLocked(cfg *Config, instanceID int, kind string, keep int) ([]string, error) {
	if kind == BackupKindScheduled || keep <= 0 {
		return nil, nil
	}
	names, err := listAutoBackups(cfg, instanceID, kind)
	if err != nil {
		return nil, err
	}
	var deleted []string
	for i, name := range names {
		if i < keep {
			continue
		}
		if err := os.RemoveAll(filepath.Join(InstanceBackupDir(cfg, instanceID), name)); err != nil {
			return deleted, fmt.Errorf("remove %s: %w", name, err)
		}
		deleted = append(deleted, name)
	}
	return deleted, nil
}

// snapshotMatches reports whether the snapshot in dir holds exactly
// the given rules: the same file names, and the same content apart
// from updatedAt. Any read or parse problem counts as a mismatch, so
// the caller writes a fresh snapshot.
func snapshotMatches(dir string, rules []Automation) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	files := map[string]bool{}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".json") {
			files[e.Name()] = true
		}
	}
	if len(files) != len(rules) {
		return false
	}
	for _, r := range rules {
		fname := snapshotFileName(r)
		if !files[fname] {
			return false
		}
		data, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil {
			return false
		}
		a, okA := normalizeForCompare(data)
		b, okB := normalizeForCompare(r.Raw)
		if !okA || !okB || !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

// normalizeForCompare re-encodes a rule without updatedAt. Go sorts
// map keys when marshalling, so equal rules give equal bytes whatever
// the original key order or indentation.
func normalizeForCompare(raw []byte) ([]byte, bool) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false
	}
	delete(obj, "updatedAt")
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, false
	}
	return out, true
}
