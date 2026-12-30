package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/cleanup"
)

func (s *Server) handleListCleanupTrash(w http.ResponseWriter, r *http.Request) {
	items, err := s.cleanup.ListTrash(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load recycle bin")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleRestoreCleanupTrash(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid recycle bin id")
		return
	}
	restored, err := s.cleanup.RestoreTrashItem(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, cleanup.ErrTrashNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, cleanup.ErrRestoreCollision), errors.Is(err, cleanup.ErrRestoreInUse):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, cleanup.ErrAlreadyRunning):
			writeError(w, http.StatusConflict, err.Error())
		default:
			slog.Warn("cleanup trash restore failed", "id", id, "err", err)
			writeError(w, http.StatusInternalServerError, "failed to restore item from recycle bin")
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "cleanup.trash_restored", map[string]any{
		"id": restored.ID, "title": restored.TitleName, "path": restored.OriginalRelPath,
	}, "cleanup", strconv.FormatInt(restored.ID, 10))
	writeJSON(w, http.StatusOK, restored)
}

func (s *Server) handlePurgeCleanupTrash(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid recycle bin id")
		return
	}
	freed, err := s.cleanup.PurgeTrashItem(r.Context(), id)
	if err != nil {
		if errors.Is(err, cleanup.ErrTrashNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		slog.Warn("cleanup trash purge failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to permanently delete recycle bin item")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purged": true, "freed_bytes": freed})
}

func (s *Server) handlePurgeExpiredCleanupTrash(w http.ResponseWriter, r *http.Request) {
	count, freed, err := s.cleanup.PurgeExpiredTrash(r.Context())
	if err != nil {
		slog.Warn("cleanup expired trash purge failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to purge expired recycle bin items")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purged_count": count, "freed_bytes": freed})
}

func (s *Server) handleListLeavingSoon(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	var kidID int64
	if user != nil && user.Role == "kid" {
		kidID = user.ID
	}
	items, err := s.cleanup.ListLeavingSoon(r.Context(), kidID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load leaving soon list")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleKeepLeavingSoon(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if user.Role == "kid" {
		writeError(w, http.StatusForbidden, "Only household adults or the server owner can keep titles")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid item id")
		return
	}
	if err := s.cleanup.KeepLeavingSoonItem(r.Context(), id, user.ID); err != nil {
		if errors.Is(err, cleanup.ErrLeavingNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		slog.Warn("cleanup keep leaving soon failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to keep leaving soon item")
		return
	}
	_, _ = s.events.Publish(r.Context(), "cleanup.leaving_soon_kept", map[string]any{
		"id": id, "by": user.Username,
	}, "cleanup", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"kept": true})
}

func (s *Server) handleGetStorageHistory(w http.ResponseWriter, r *http.Request) {
	days := 30
	if raw := r.URL.Query().Get("days"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			days = parsed
		}
	}
	// Refresh today's snapshot on demand so the chart always includes live disk & savings numbers.
	current, _ := s.cleanup.RecordStorageSnapshot(r.Context())
	history, err := s.cleanup.StorageHistory(r.Context(), days)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load storage history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current": current,
		"history": history,
	})
}
