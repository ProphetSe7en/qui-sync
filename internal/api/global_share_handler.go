package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/prophetse7en/qui-sync/internal/core"
)

// handleShareGlobalRules turns sharing of Qui's Global rules on or off.
// Turning it on first checks that it can work, so the problem shows here
// and not in the next publish. Turning it off leaves the files that are
// already in the repository, as removing an instance does.
func (s *Server) handleShareGlobalRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Enabled {
		client, err := s.newClient()
		if err != nil {
			writeErr(w, 500, err)
			return
		}
		if _, err := client.ListGlobalAutomations(r.Context()); err != nil {
			writeErr(w, 502, fmt.Errorf("Global rules cannot be shared: %w", err))
			return
		}
	}

	s.cfgWriteMu.Lock()
	defer s.cfgWriteMu.Unlock()
	cfg := s.getConfig()
	if req.Enabled {
		if err := cfg.CheckGlobalFolder(); err != nil {
			writeErr(w, 409, err)
			return
		}
		if err := core.CheckGlobalFolderFree(cfg.Paths().Repo); err != nil {
			writeErr(w, 409, err)
			return
		}
	}
	newCfg := *cfg
	newCfg.ShareGlobalRules = req.Enabled
	if err := core.SaveConfig(s.cfgPath, &newCfg); err != nil {
		writeErr(w, 500, err)
		return
	}
	s.mu.Lock()
	s.cfg = &newCfg
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"enabled": req.Enabled})
}
