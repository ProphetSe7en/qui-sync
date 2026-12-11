package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidBackupName is returned for a backup name that cannot be a
// snapshot directory. ErrBackupNotFound is returned when it is valid
// but does not exist.
var (
	ErrInvalidBackupName = errors.New("invalid backup name")
	ErrBackupNotFound    = errors.New("backup not found")
)

// ValidBackupName reports whether name can be a backup directory as
// the Backups list shows it: one path element, not a dot entry, not an
// in-progress .tmp directory. The name comes from a request and is
// joined onto the backup directory, so anything that could walk out of
// it is refused. Not tied to BackupTimestampLayout, so a snapshot the
// user copied in under another name stays restorable.
func ValidBackupName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return false
	}
	return !strings.HasSuffix(name, ".tmp")
}

// RestoreResult counts what a restore did. Backup names the snapshot of
// the target instance taken before anything was written.
type RestoreResult struct {
	Created int    `json:"created"`
	Updated int    `json:"updated"`
	Failed  int    `json:"failed"`
	Backup  string `json:"backup"`
	// Errors names each rule that was not restored and why. Rule is the
	// rule's name, or the snapshot file when the name could not be read.
	Errors []RestoreError `json:"errors,omitempty"`
}

// RestoreError is one rule a restore could not write.
type RestoreError struct {
	Rule  string `json:"rule"`
	Error string `json:"error"`
}

func (r *RestoreResult) fail(rule string, err error) {
	r.Failed++
	r.Errors = append(r.Errors, RestoreError{Rule: rule, Error: err.Error()})
}

// RestoreBackup writes the rules of one snapshot into a Qui instance.
// A rule that still exists in the target is replaced (by id when
// restoring into the instance the backup came from, else by a name that
// is unique on both sides); the rest are created. Every field in the snapshot is written, trackers and
// enabled included.
//
// Before the first write the target instance is backed up
// (BackupKindBeforeRestore). If that fails nothing is written.
// Restoring that snapshot puts changed rules back; rules the restore
// created stay, since restore never deletes.
func RestoreBackup(ctx context.Context, cfg *Config, client *QuiClient, sourceInstanceID int, name string, targetInstanceID int) (*RestoreResult, error) {
	if !ValidBackupName(name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidBackupName, name)
	}
	if sourceInstanceID <= 0 || targetInstanceID <= 0 {
		return nil, fmt.Errorf("%w: invalid instance id", ErrInvalidBackupName)
	}
	dir := filepath.Join(InstanceBackupDir(cfg, sourceInstanceID), name)
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrBackupNotFound, name)
	}
	// Read the whole snapshot before anything else. The backup taken
	// below prunes old snapshots, and an auto-sync can prune at any
	// time; either may remove the very snapshot being restored.
	type restoreFile struct {
		name string
		data []byte
		err  error
	}
	var contents []restoreFile
	for _, f := range files {
		if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		contents = append(contents, restoreFile{name: f.Name(), data: data, err: err})
	}

	liveRules, err := client.ListAutomations(ctx, targetInstanceID)
	if err != nil {
		return nil, fmt.Errorf("list automations (instance %d): %w", targetInstanceID, err)
	}
	backup, err := BackupBeforeWrite(ctx, cfg, targetInstanceID, liveRules, BackupKindBeforeRestore)
	if err != nil {
		return nil, fmt.Errorf("backup before restore failed, nothing was changed in Qui: %w", err)
	}

	// Which live rule each snapshot rule replaces. Restoring into the
	// instance the backup came from, a rule that still has its id is
	// matched by id. Otherwise a name decides, but only a name that is
	// unique on both sides: Qui allows the same name twice (a rule kept
	// in two categories), and a shared name cannot tell which is which.
	// Anything unmatched is created.
	type restoreRule struct {
		label   string
		name    string
		id      int
		payload []byte
	}
	res := &RestoreResult{Backup: backup}
	var rules []restoreRule
	for _, c := range contents {
		if c.err != nil {
			res.fail(c.name, fmt.Errorf("could not read the backup file: %w", c.err))
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(c.data, &obj); err != nil {
			res.fail(c.name, fmt.Errorf("the backup file is not a rule: %w", err))
			continue
		}
		if obj == nil {
			res.fail(c.name, errors.New("the backup file is not a rule: it is empty (null)"))
			continue
		}
		ruleName, _ := obj["name"].(string)
		label := ruleName
		if strings.TrimSpace(label) == "" {
			label = c.name
		}
		id := 0
		if v, ok := obj["id"].(float64); ok {
			id = int(v)
		}
		// Strip server-assigned fields so Qui accepts the payload.
		for _, k := range []string{"id", "instanceId", "createdAt", "updatedAt"} {
			delete(obj, k)
		}
		payload, err := json.Marshal(obj)
		if err != nil {
			res.fail(label, err)
			continue
		}
		name := strings.TrimSpace(ruleName)
		rules = append(rules, restoreRule{label: label, name: name, id: id, payload: payload})
	}

	liveNameByID := map[int]string{}
	liveByName := map[string][]int{}
	for _, lr := range liveRules {
		liveNameByID[lr.ID] = strings.TrimSpace(lr.Name)
		liveByName[strings.TrimSpace(lr.Name)] = append(liveByName[strings.TrimSpace(lr.Name)], lr.ID)
	}
	target := make([]int, len(rules))
	used := map[int]bool{}
	if sourceInstanceID == targetInstanceID {
		for i, r := range rules {
			// The id alone is not enough: a reinstalled Qui can give a
			// backed-up id to a different rule. Same id and same name.
			if name, ok := liveNameByID[r.id]; ok && r.id != 0 && name == r.name && !used[r.id] {
				target[i] = r.id
				used[r.id] = true
			}
		}
	}
	// Names still to place, and the live rules not taken by an id.
	openNames := map[string]int{}
	for i, r := range rules {
		if target[i] == 0 {
			openNames[r.name]++
		}
	}
	freeByName := map[string][]int{}
	for name, ids := range liveByName {
		for _, id := range ids {
			if !used[id] {
				freeByName[name] = append(freeByName[name], id)
			}
		}
	}
	ambiguous := make([]bool, len(rules))
	for i, r := range rules {
		if target[i] != 0 {
			continue
		}
		switch free := freeByName[r.name]; {
		case len(free) == 0:
			// Nothing live by that name: create it.
		case len(free) == 1 && openNames[r.name] == 1:
			target[i] = free[0]
			used[free[0]] = true
		default:
			ambiguous[i] = true
		}
	}

	for i, r := range rules {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if ambiguous[i] {
			res.fail(r.label, fmt.Errorf("more than one rule is named %q, so it is not clear which one to replace; rename them in Qui, or restore into the instance the backup was taken from", r.name))
			continue
		}
		if target[i] != 0 {
			if err := client.UpdateAutomation(ctx, targetInstanceID, target[i], r.payload); err != nil {
				res.fail(r.label, err)
			} else {
				res.Updated++
			}
			continue
		}
		if _, err := client.CreateAutomation(ctx, targetInstanceID, r.payload); err != nil {
			res.fail(r.label, err)
		} else {
			res.Created++
		}
	}
	return res, nil
}
