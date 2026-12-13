package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/prophetse7en/qui-sync/internal/core"
)

// Backups are stored at <data-volume>/backups-full/<instance-id>/<timestamp>/
// Each backup is a directory of JSON files — one per rule, full 1:1 copy
// from Qui with ALL fields (trackers, enabled, intervals, everything).
//
// Path routing goes through cfg.Paths().FullBackups so the same
// parent-directory fallback the rest of the codebase uses also applies
// here — if RepoDir is set to a volume root like /data, backups land
// inside /data/backups-full rather than at /backups-full (root fs).

func backupsFullDir(cfg *core.Config) string {
	return cfg.Paths().FullBackups
}

func instanceBackupDir(cfg *core.Config, instanceID int) string {
	return core.InstanceBackupDir(cfg, instanceID)
}

// handleCreateBackup dumps all automations from a Qui instance into a
// timestamped directory. Full 1:1 — no stripping, no placeholders.
// Shares its on-disk shape with the background scheduler via
// core.CreateBackup so manual and scheduled snapshots are identical.
func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	instanceID, err := strconv.Atoi(idStr)
	if idStr == core.GlobalBackupName {
		instanceID = core.GlobalID
	} else if err != nil || instanceID <= 0 {
		writeErr(w, 400, fmt.Errorf("invalid instance id %q", idStr))
		return
	}

	cfg := s.getConfig()
	client, err := s.newClient()
	if err != nil {
		writeErr(w, 500, err)
		return
	}

	dir, ruleCount, err := core.CreateBackup(r.Context(), cfg, client, instanceID)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	ts := filepath.Base(dir)
	writeJSON(w, 200, map[string]any{
		"instance_id": instanceID,
		"timestamp":   ts,
		"rule_count":  ruleCount,
	})
}

// handleGlobalRules tells the Backup and Publish tabs whether this Qui has
// Global rules, how many, and whether they are shared. A problem reading
// them comes back as error, so the tabs can show it.
func (s *Server) handleGlobalRules(w http.ResponseWriter, r *http.Request) {
	client, err := s.newClient()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	rules, err := client.ListGlobalAutomations(r.Context())
	out := map[string]any{
		"supported":  !errors.Is(err, core.ErrGlobalRulesUnsupported),
		"rule_count": len(rules),
		"shared":     s.getConfig().ShareGlobalRules,
	}
	if state, err := core.LoadMaintainerState(s.getConfig().Paths().State); err == nil {
		excluded, n := state.ExcludedSnapshot(core.GlobalID), 0
		for _, rule := range rules {
			if excluded[rule.ID] {
				n++
			}
		}
		out["excluded_count"] = n
	}
	if err != nil && !errors.Is(err, core.ErrGlobalRulesUnsupported) {
		out["error"] = err.Error()
	}
	writeJSON(w, 200, out)
}

type backupSummary struct {
	ID         string `json:"id"`          // <instance-id>/<timestamp>, or global/<timestamp>
	InstanceID int    `json:"instance_id"` // core.GlobalID for the Global rules
	Timestamp  string `json:"timestamp"`
	RuleCount  int    `json:"rule_count"`
	// Kind is "" for a manual or scheduled snapshot, otherwise
	// "before-sync" or "before-restore".
	Kind string `json:"kind,omitempty"`
}

// handleListBackups returns all backups grouped by instance id, with the
// Global rules under "global".
func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	cfg := s.getConfig()
	baseDir := backupsFullDir(cfg)

	result := map[string][]backupSummary{}

	instanceDirs, err := os.ReadDir(baseDir)
	if os.IsNotExist(err) {
		writeJSON(w, 200, result)
		return
	}
	if err != nil {
		writeErr(w, 500, err)
		return
	}

	for _, id := range instanceDirs {
		if !id.IsDir() {
			continue
		}
		instID, err := strconv.Atoi(id.Name())
		if id.Name() == core.GlobalBackupName {
			instID, err = core.GlobalID, nil
		}
		if err != nil {
			continue
		}
		key := id.Name()
		tsDirs, err := os.ReadDir(filepath.Join(baseDir, id.Name()))
		if err != nil {
			continue
		}
		for _, ts := range tsDirs {
			if !ts.IsDir() {
				continue
			}
			// Skip in-progress / crashed backups. CreateBackup writes to
			// <ts>.tmp/ and renames to <ts>/ only on success; a stale
			// .tmp would otherwise show up as a "restorable" snapshot
			// that's actually missing rules.
			if strings.HasSuffix(ts.Name(), ".tmp") {
				continue
			}
			files, _ := os.ReadDir(filepath.Join(baseDir, id.Name(), ts.Name()))
			count := 0
			for _, f := range files {
				if !f.IsDir() && strings.HasSuffix(f.Name(), ".json") {
					count++
				}
			}
			result[key] = append(result[key], backupSummary{
				ID:         id.Name() + "/" + ts.Name(),
				InstanceID: instID,
				Timestamp:  ts.Name(),
				RuleCount:  count,
				Kind:       core.BackupKindOf(ts.Name()),
			})
		}
		// Newest first.
		core.SortBackupsNewestFirst(result[key], func(b backupSummary) string { return b.Timestamp })
	}

	writeJSON(w, 200, result)
}

type restoreReq struct {
	InstanceID       int    `json:"instance_id"` // source instance of the backup
	Timestamp        string `json:"timestamp"`
	TargetInstanceID int    `json:"target_instance_id"` // where to restore to
	// Global restores a backup of the Global rules. The two instance ids
	// are then left out.
	Global bool `json:"global"`
}

// validBackupName is kept as a thin wrapper so the untrusted-input
// test keeps covering the name check at the API boundary.
func validBackupName(name string) bool { return core.ValidBackupName(name) }

// handleRestoreBackup restores a snapshot into a Qui instance through
// core.RestoreBackup, which backs up the target first.
func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	var req restoreReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Global && req.InstanceID == 0 && req.TargetInstanceID == 0 && req.Timestamp != "" {
		req.InstanceID, req.TargetInstanceID = core.GlobalID, core.GlobalID
	} else if req.Global || req.InstanceID <= 0 || req.Timestamp == "" || req.TargetInstanceID <= 0 {
		writeErr(w, 400, fmt.Errorf("instance_id, timestamp, and target_instance_id are required"))
		return
	}
	if !validBackupName(req.Timestamp) {
		writeErr(w, 400, fmt.Errorf("invalid backup timestamp %q", req.Timestamp))
		return
	}

	cfg := s.getConfig()
	client, err := s.newClient()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	res, err := core.RestoreBackup(r.Context(), cfg, client, req.InstanceID, req.Timestamp, req.TargetInstanceID)
	switch {
	case errors.Is(err, core.ErrInvalidBackupName):
		writeErr(w, 400, err)
		return
	case errors.Is(err, core.ErrBackupNotFound):
		writeErr(w, 404, err)
		return
	case err != nil:
		// Stopped partway (the request was cancelled): what was written
		// is otherwise not recorded anywhere.
		if res != nil {
			log.Printf("restore %s into instance %d stopped: %v (%d created, %d updated, %d failed; earlier rules saved as backup %s)",
				req.Timestamp, req.TargetInstanceID, err, res.Created, res.Updated, res.Failed, res.Backup)
		}
		writeErr(w, 502, err)
		return
	}
	writeJSON(w, 200, res)
}
