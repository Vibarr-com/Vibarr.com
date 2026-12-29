package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/importer"
)

// ── Download Auto-Import Handlers ────────────────────────────────────────────

func (s *Server) handleImportDownload(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid download id")
		return
	}
	var body struct {
		SourcePath string `json:"source_path"`
	}
	if r.Body != nil {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	res, err := s.importer.ImportByHand(r.Context(), id, strings.TrimSpace(body.SourcePath))
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "download not found")
		case errors.Is(err, importer.ErrBadState), errors.Is(err, importer.ErrTargetExists), errors.Is(err, importer.ErrBusy):
			writeJSON(w, http.StatusConflict, map[string]any{"detail": err.Error(), "result": res})
		case errors.Is(err, importer.ErrOutsideStaging), errors.Is(err, importer.ErrSymlinkRejected), errors.Is(err, importer.ErrOverlapConfig):
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error(), "result": res})
		case errors.Is(err, importer.ErrNoPlayableVideo), errors.Is(err, importer.ErrMalwareFound), errors.Is(err, importer.ErrLowDisk), errors.Is(err, importer.ErrMediaOffline), errors.Is(err, os.ErrNotExist):
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": err.Error(), "result": res})
		default:
			slog.Warn("download import failed", "download_id", id, "error", err)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": "import failed; inspect logs for details", "result": res})
		}
		return
	}
	if res.Status == "skipped" {
		writeJSON(w, http.StatusUnprocessableEntity, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleImportSweep(w http.ResponseWriter, r *http.Request) {
	s.importer.RetryNow(false)
	rep, err := s.importer.SweepWhenFree(r.Context(), 30*time.Second)
	if err != nil {
		if errors.Is(err, importer.ErrSweepRunning) {
			writeJSON(w, http.StatusConflict, map[string]string{"detail": err.Error(), "code": "sweep_running"})
			return
		}
		slog.Warn("import sweep error", "error", err)
		writeError(w, http.StatusInternalServerError, "import sweep failed")
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// ── Custom Intent Profile CRUD Handlers ──────────────────────────────────────

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var in decision.IntentProfile
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	created, err := s.profiles.Create(r.Context(), in)
	if err != nil {
		writeProfileErr(w, err, nil)
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{
		"namespace": decision.ProfilesNamespace,
		"id":        created.ID,
		"action":    "created",
	}, "profile", created.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "profile id is required")
		return
	}
	var patch decision.ProfilePatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	updated, err := s.profiles.Update(r.Context(), id, patch)
	if err != nil {
		writeProfileErr(w, err, nil)
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{
		"namespace": decision.ProfilesNamespace,
		"id":        updated.ID,
		"action":    "updated",
	}, "profile", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "profile id is required")
		return
	}
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	usage, err := s.profiles.Delete(r.Context(), id, force)
	if err != nil {
		writeProfileErr(w, err, &usage)
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{
		"namespace": decision.ProfilesNamespace,
		"id":        id,
		"action":    "deleted",
	}, "profile", id)
	w.WriteHeader(http.StatusNoContent)
}

func writeProfileErr(w http.ResponseWriter, err error, usage *decision.Usage) {
	var ve *decision.ValidationError
	if errors.As(err, &ve) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"field":  ve.Field,
			"detail": ve.Msg,
		})
		return
	}
	switch {
	case errors.Is(err, decision.ErrBuiltinProfile):
		writeJSON(w, http.StatusForbidden, map[string]string{"detail": err.Error(), "code": "builtin_profile"})
	case errors.Is(err, decision.ErrProfileNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, decision.ErrProfileExists):
		writeJSON(w, http.StatusConflict, map[string]string{"detail": err.Error(), "code": "profile_exists"})
	case errors.Is(err, decision.ErrProfileInUse):
		body := map[string]any{"detail": err.Error(), "code": "profile_in_use"}
		if usage != nil {
			body["usage"] = usage
		}
		writeJSON(w, http.StatusConflict, body)
	default:
		slog.Warn("profile store error", "error", err)
		writeError(w, http.StatusInternalServerError, "profile update failed")
	}
}
