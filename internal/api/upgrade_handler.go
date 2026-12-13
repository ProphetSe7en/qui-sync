package api

import (
	"net/http"

	"github.com/prophetse7en/qui-sync/internal/core"
)

// handleUpgradeNotice returns the notice about the copies kept before an
// upgrade, with show false when there is none or it has been read.
func (s *Server) handleUpgradeNotice(w http.ResponseWriter, r *http.Request) {
	dir := s.getConfig().Paths().State
	n, err := core.LoadUpgradeNotice(dir)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if n == nil {
		writeJSON(w, 200, map[string]any{"show": false})
		return
	}
	writeJSON(w, 200, map[string]any{"show": true, "dir": dir, "files": n.Files})
}

func (s *Server) handleDismissUpgradeNotice(w http.ResponseWriter, r *http.Request) {
	if err := core.DismissUpgradeNotice(s.getConfig().Paths().State); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
