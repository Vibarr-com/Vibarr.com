package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/vibarr/vibarr/internal/calendar"
	"github.com/vibarr/vibarr/internal/tv"
)

func (s *Server) parseCalendarQuery(r *http.Request) (start, end string, kind calendar.Kind, ok bool, msg string) {
	q := r.URL.Query()
	var err error
	start, end, err = calendar.ParseRange(q.Get("start"), q.Get("end"), s.calendar.Now())
	if err != nil {
		return "", "", "", false, err.Error()
	}
	kind, err = calendar.ParseKind(q.Get("kind"))
	if err != nil {
		return "", "", "", false, err.Error()
	}
	return start, end, kind, true, ""
}

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	start, end, kind, valid, msg := s.parseCalendarQuery(r)
	if !valid {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	allowed := s.visibleTitleIDs(r.Context(), user)
	rng, err := s.calendar.Range(r.Context(), start, end, kind, allowed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load calendar")
		return
	}
	writeJSON(w, http.StatusOK, rng)
}

func (s *Server) handleCalendarICS(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	start, end, kind, valid, msg := s.parseCalendarQuery(r)
	if !valid {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	allowed := s.visibleTitleIDs(r.Context(), user)
	rng, err := s.calendar.Range(r.Context(), start, end, kind, allowed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to export calendar")
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="vibarr-calendar.ics"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = calendar.WriteICS(w, rng, s.calendar.Now())
}

func (s *Server) handlePatchEpisode(w http.ResponseWriter, r *http.Request) {
	titleID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || titleID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series id")
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("epId"), 10, 64)
	if err != nil || epID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid episode id")
		return
	}

	var patch tv.EpisodePatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	// Reject trailing JSON tokens or garbage after the first object.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "unexpected trailing data in JSON payload")
		return
	}

	updated, err := s.tv.UpdateEpisode(r.Context(), titleID, epID, patch)
	if err != nil {
		switch {
		case errors.Is(err, tv.ErrEmptyPatch), errors.Is(err, tv.ErrInvalidAirDate), errors.Is(err, tv.ErrInvalidName):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "episode not found")
		default:
			writeError(w, http.StatusInternalServerError, "failed to update episode")
		}
		return
	}

	fields := make([]string, 0, 2)
	if patch.Name != nil {
		fields = append(fields, "name")
	}
	if patch.AirDate != nil {
		fields = append(fields, "air_date")
	}
	_, _ = s.events.Publish(r.Context(), "episode.updated", map[string]any{
		"title_id":   titleID,
		"episode_id": epID,
		"fields":     fields,
	}, "episode", strconv.FormatInt(epID, 10))
	writeJSON(w, http.StatusOK, updated)
}
