package api

import "net/http"

// handleUsenetProviderStats reports per-server counts for the built-in Usenet downloader.
// Owner only; no user name or password is part of the answer.
func (s *Server) handleUsenetProviderStats(w http.ResponseWriter, r *http.Request) {
	scores, err := s.downloads.ProviderScorecard(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the Usenet providers")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": scores})
}
