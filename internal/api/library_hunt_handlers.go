package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/movies"
)

func (s *Server) handleSetTitleMonitored(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid title id")
		return
	}
	var body struct {
		Monitored *bool `json:"monitored"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Monitored == nil {
		writeError(w, http.StatusBadRequest, "monitored boolean is required")
		return
	}
	mediaType, err := s.movies.SetMonitored(r.Context(), id, *body.Monitored)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "title not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "title.monitored", map[string]any{
		"title_id":   id,
		"media_type": mediaType,
		"monitored":  *body.Monitored,
	}, mediaType, strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         id,
		"media_type": mediaType,
		"monitored":  *body.Monitored,
	})
}

func (s *Server) handleDeleteMovieSlot(w http.ResponseWriter, r *http.Request) {
	movieID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || movieID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	slotID, err := strconv.ParseInt(r.PathValue("slotId"), 10, 64)
	if err != nil || slotID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid slot id")
		return
	}
	fileKept, err := s.movies.DeleteSlot(r.Context(), movieID, slotID)
	if err != nil {
		if errors.Is(err, movies.ErrLastSlot) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"detail": err.Error(),
				"code":   "last_slot",
			})
			return
		}
		if errors.Is(err, movies.ErrSlotBusy) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"detail": err.Error(),
				"code":   "slot_busy",
			})
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "slot not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "movie.slot_deleted", map[string]any{
		"movie_id":  movieID,
		"slot_id":   slotID,
		"file_kept": fileKept != "",
	}, "movie", strconv.FormatInt(movieID, 10))
	resp := map[string]any{"deleted": true}
	if fileKept != "" {
		resp["file_kept"] = fileKept
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleMovieReleaseSearch(w http.ResponseWriter, r *http.Request) {
	movieID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || movieID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	var body struct {
		SlotID int64 `json:"slot_id"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	out, err := s.hunt.SearchMovie(r.Context(), movieID, body.SlotID)
	if err != nil {
		writeHuntSearchError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMovieReleaseGrab(w http.ResponseWriter, r *http.Request) {
	movieID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || movieID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	var body struct {
		CandidateID string `json:"candidate_id"`
		SlotID      int64  `json:"slot_id"`
		Force       bool   `json:"force"`
		Confirm     bool   `json:"confirm_downgrade"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.SlotID <= 0 {
		writeError(w, http.StatusBadRequest, "slot_id is required")
		return
	}
	if body.CandidateID == "" {
		writeError(w, http.StatusBadRequest, "candidate_id is required")
		return
	}
	if !body.Confirm {
		down, err := s.hunt.MovieGrabDowngrade(r.Context(), movieID, body.SlotID, body.CandidateID)
		if writeDowngradeNeedsConfirm(w, down, err) {
			return
		}
	}

	res, err := s.hunt.GrabMovie(r.Context(), movieID, body.SlotID, body.CandidateID, body.Force)
	if err != nil {
		writeHuntGrabError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"download":    res.Download,
		"dispatch":    res.Dispatch,
		"slot_status": res.TargetStatus,
	})
}

func (s *Server) handleEpisodeReleaseSearch(w http.ResponseWriter, r *http.Request) {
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
	var body struct {
		ProfileID string `json:"profile_id"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	out, err := s.hunt.SearchEpisode(r.Context(), titleID, epID, body.ProfileID)
	if err != nil {
		writeHuntSearchError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleEpisodeReleaseGrab(w http.ResponseWriter, r *http.Request) {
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
	var body struct {
		CandidateID string `json:"candidate_id"`
		Force       bool   `json:"force"`
		Confirm     bool   `json:"confirm_downgrade"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.CandidateID == "" {
		writeError(w, http.StatusBadRequest, "candidate_id is required")
		return
	}
	if !body.Confirm {
		down, err := s.hunt.EpisodeGrabDowngrade(r.Context(), titleID, epID, body.CandidateID)
		if writeDowngradeNeedsConfirm(w, down, err) {
			return
		}
	}

	res, err := s.hunt.GrabEpisode(r.Context(), titleID, epID, body.CandidateID, body.Force)
	if err != nil {
		writeHuntGrabError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"download":       res.Download,
		"dispatch":       res.Dispatch,
		"episode_status": res.TargetStatus,
	})
}

func (s *Server) handleSeasonReleaseSearch(w http.ResponseWriter, r *http.Request) {
	titleID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || titleID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series id")
		return
	}
	seasonNum, err := strconv.Atoi(r.PathValue("season"))
	if err != nil || seasonNum <= 0 {
		writeError(w, http.StatusBadRequest, "invalid season number")
		return
	}
	var body struct {
		ProfileID string `json:"profile_id"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	out, err := s.hunt.SearchSeason(r.Context(), titleID, seasonNum, body.ProfileID)
	if err != nil {
		writeHuntSearchError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSeasonReleaseGrab(w http.ResponseWriter, r *http.Request) {
	titleID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || titleID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series id")
		return
	}
	seasonNum, err := strconv.Atoi(r.PathValue("season"))
	if err != nil || seasonNum <= 0 {
		writeError(w, http.StatusBadRequest, "invalid season number")
		return
	}
	var body struct {
		CandidateID string `json:"candidate_id"`
		Force       bool   `json:"force"`
		Confirm     bool   `json:"confirm_downgrade"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.CandidateID == "" {
		writeError(w, http.StatusBadRequest, "candidate_id is required")
		return
	}
	if !body.Confirm {
		down, err := s.hunt.SeasonGrabDowngrade(r.Context(), titleID, seasonNum, body.CandidateID)
		if writeDowngradeNeedsConfirm(w, down, err) {
			return
		}
	}
	res, err := s.hunt.GrabSeason(r.Context(), titleID, seasonNum, body.CandidateID, body.Force)
	if err != nil {
		writeHuntGrabError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"download":       res.Download,
		"dispatch":       res.Dispatch,
		"episode_status": res.TargetStatus,
	})
}

// writeDowngradeNeedsConfirm answers 409 when a manual grab would replace a better file and the
// request did not repeat with confirm_downgrade. It reports whether it wrote the response.
func writeDowngradeNeedsConfirm(w http.ResponseWriter, down *hunt.Downgrade, err error) bool {
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not compare this release with the current file")
		return true
	}
	if down == nil {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"detail":    "This release is lower quality than the file you have. Repeat the grab with confirm_downgrade to replace it.",
		"code":      "downgrade_needs_confirmation",
		"current":   down.Current,
		"candidate": down.Candidate,
	})
	return true
}

func writeHuntSearchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "target not found")
	case errors.Is(err, hunt.ErrNoIndexers):
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"detail": err.Error(),
			"code":   "no_indexers",
		})
	default:
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

func writeHuntGrabError(w http.ResponseWriter, err error) {
	if writeTorrentKillSwitchError(w, err) {
		return
	}
	switch {
	case errors.Is(err, hunt.ErrCandidateExpired):
		writeJSON(w, http.StatusGone, map[string]string{
			"detail": err.Error(),
			"code":   "candidate_expired",
		})
	case errors.Is(err, hunt.ErrCandidateMismatch), errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "candidate or target not found")
	case errors.Is(err, hunt.ErrCandidateBlocklisted), errors.Is(err, downloads.ErrReleaseBlocklisted):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"detail": err.Error(),
			"code":   "blocklisted",
		})
	case errors.Is(err, downloads.ErrDuplicateDownload):
		var de *downloads.DuplicateError
		existingID := int64(0)
		if errors.As(err, &de) {
			existingID = de.ExistingID
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail":      err.Error(),
			"code":        "duplicate_download",
			"existing_id": existingID,
		})
	case errors.Is(err, downloads.ErrClientPushFailed):
		var pe *downloads.PushError
		var attempts []downloads.PushAttempt
		if errors.As(err, &pe) {
			attempts = pe.Attempts
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"code":     "client_push_failed",
			"detail":   pushFailedDetail(err),
			"attempts": attempts,
		})
	case errors.Is(err, downloads.ErrInvalidLink):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"detail": err.Error(),
			"code":   "invalid_link",
		})
	case errors.Is(err, hunt.ErrCandidateRejected):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"detail": err.Error(),
			"code":   "rejected",
		})
	default:
		writeError(w, http.StatusBadRequest, err.Error())
	}
}
