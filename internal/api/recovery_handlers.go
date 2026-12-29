package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/vibarr/vibarr/internal/recovery"
)

// The automatic retry switch is saved like every other on/off general setting. It is absent, and so
// off, until the owner turns it on.
func init() {
	boolSettingKeys[recovery.AutoRetrySettingKey] = true
}

// Recovery returns the shared service that replaces failed downloads so manual and
// automatic sweeps serialize per target.
func (s *Server) Recovery() *recovery.Service {
	s.recoveryOnce.Do(func() {
		s.recoverySvc = recovery.NewService(s.db, s.hunt, s.events)
	})
	return s.recoverySvc
}

// handleSearchAgainForDownload looks for a different release for one failed download.
func (s *Server) handleSearchAgainForDownload(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid download id")
		return
	}
	att, err := s.Recovery().SearchAgain(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "download not found")
	case errors.Is(err, recovery.ErrNotFailed), errors.Is(err, recovery.ErrNoTarget), errors.Is(err, recovery.ErrTargetSatisfied):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not search for another release")
	default:
		writeJSON(w, http.StatusOK, att)
	}
}
