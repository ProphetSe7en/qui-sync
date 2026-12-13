package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/prophetse7en/qui-sync/internal/core"
)

// handleGetRuleFile shows how the shared rules would be divided in a Qui
// Rule file, and whether the repository has an up-to-date one.
func (s *Server) handleGetRuleFile(w http.ResponseWriter, r *http.Request) {
	cfg := s.getConfig()
	defer core.LockRepo(cfg)()
	f, err := core.RuleFileFor(cfg)
	exists, current := core.RuleFileState(cfg.Paths().Repo, f)
	out := map[string]any{"enabled": cfg.RuleFile, "exists": exists, "current": current, "name": core.RuleFileName}
	if err != nil {
		out["error"] = err.Error()
	} else {
		out["global"], out["parts"], out["skipped"] = f.Global, f.Parts, f.Skipped
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleDownloadRuleFile(w http.ResponseWriter, r *http.Request) {
	cfg := s.getConfig()
	unlock := core.LockRepo(cfg)
	f, err := core.RuleFileFor(cfg)
	unlock()
	if err != nil {
		writeErr(w, 409, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+core.RuleFileName+`"`)
	_, _ = w.Write(f.Data)
}

// handleSetRuleFile adds the Rule file to the repository and keeps it up
// to date, or takes it out again. Sending enabled twice brings it up to
// date.
func (s *Server) handleSetRuleFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.cfgWriteMu.Lock()
	defer s.cfgWriteMu.Unlock()
	cfg := s.getConfig()
	// Closing the browser must not stop this halfway.
	if err := core.SetRuleFile(context.WithoutCancel(r.Context()), cfg, req.Enabled); err != nil {
		writeErr(w, 500, err)
		return
	}
	newCfg := *cfg
	newCfg.RuleFile = req.Enabled
	if err := core.SaveConfig(s.cfgPath, &newCfg); err != nil {
		writeErr(w, 500, err)
		return
	}
	s.mu.Lock()
	s.cfg = &newCfg
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"enabled": req.Enabled})
}
