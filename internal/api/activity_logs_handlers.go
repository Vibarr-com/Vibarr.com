package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/activity"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/logring"
)

func parseActivityQuery(r *http.Request) (activity.Query, error) {
	qs := r.URL.Query()
	q := activity.Query{
		TypePrefix: strings.TrimSpace(qs.Get("type_prefix")),
		EntityKind: strings.TrimSpace(qs.Get("entity_kind")),
		EntityID:   strings.TrimSpace(qs.Get("entity_id")),
		Level:      strings.ToLower(strings.TrimSpace(qs.Get("level"))),
		Q:          strings.TrimSpace(qs.Get("q")),
	}
	for _, raw := range qs["type"] {
		for _, part := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(part); t != "" {
				q.Types = append(q.Types, t)
			}
		}
	}
	if fromStr := strings.TrimSpace(qs.Get("from")); fromStr != "" {
		t, err := parseFlexTime(fromStr)
		if err != nil {
			return q, errors.New("invalid from timestamp (expected RFC3339 or YYYY-MM-DD)")
		}
		q.From = t
	}
	if toStr := strings.TrimSpace(qs.Get("to")); toStr != "" {
		t, err := parseFlexTime(toStr)
		if err != nil {
			return q, errors.New("invalid to timestamp (expected RFC3339 or YYYY-MM-DD)")
		}
		// If date-only YYYY-MM-DD, include the entire day
		if len(toStr) == 10 {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		q.To = t
	}
	if bStr := strings.TrimSpace(qs.Get("before_id")); bStr != "" {
		b, err := strconv.ParseInt(bStr, 10, 64)
		if err != nil || b < 0 {
			return q, errors.New("invalid before_id")
		}
		q.BeforeID = b
	}
	if lStr := strings.TrimSpace(qs.Get("limit")); lStr != "" {
		l, err := strconv.Atoi(lStr)
		if err != nil || l < 1 || l > activity.MaxPageLimit {
			return q, fmt.Errorf("limit must be between 1 and %d", activity.MaxPageLimit)
		}
		q.Limit = l
	}
	if err := activity.ValidateQuery(q); err != nil {
		return q, err
	}
	return q, nil
}

func parseFlexTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, errors.New("bad timestamp")
}

func (s *Server) handleActivityHistory(w http.ResponseWriter, r *http.Request) {
	q, err := parseActivityQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := s.activity.Search(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleActivityHistoryTypes(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if sStr := strings.TrimSpace(r.URL.Query().Get("since")); sStr != "" {
		t, err := parseFlexTime(sStr)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid since timestamp")
			return
		}
		since = t
	}
	counts, err := s.activity.TypeCounts(r.Context(), since)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"types": counts})
}

func (s *Server) handleActivityHistoryGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	ev, err := s.activity.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "event not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

func (s *Server) handleActivityHistoryExport(w http.ResponseWriter, r *http.Request) {
	q, err := parseActivityQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "json" {
		writeError(w, http.StatusBadRequest, "format must be csv or json")
		return
	}

	truncated, herr := s.activity.HasMore(r.Context(), q, activity.MaxExportRows)
	if herr != nil {
		slog.Warn("activity history export truncation check failed", "err", herr)
	}
	ts := time.Now().UTC().Format("20060102_150405")
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="vibarr_history_%s.csv"`, ts))
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="vibarr_history_%s.json"`, ts))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if truncated {
		w.Header().Set("X-Export-Truncated", "true")
		w.Header().Set("X-Export-Limit", strconv.Itoa(activity.MaxExportRows))
	}
	if _, err := s.activity.Export(r.Context(), q, w, format, activity.MaxExportRows); err != nil && r.Context().Err() == nil {
		slog.Warn("activity history export interrupted", "format", format, "err", err)
	}
}

func (s *Server) handleActivityHistoryPrune(w http.ResponseWriter, r *http.Request) {
	beforeStr := strings.TrimSpace(r.URL.Query().Get("before"))
	if beforeStr == "" {
		writeError(w, http.StatusBadRequest, "before query parameter (RFC3339 or YYYY-MM-DD) is required")
		return
	}
	before, err := parseFlexTime(beforeStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid before timestamp")
		return
	}
	deleted, err := s.activity.Prune(r.Context(), before, 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "activity.pruned", map[string]any{
		"deleted": deleted,
		"before":  before.UTC().Format(time.RFC3339),
	}, "activity", "prune")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// ── Live System Logs Console Handlers (Owner-Only) ────────────────────────────

func (s *Server) handleSystemLogs(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	level := strings.TrimSpace(qs.Get("level"))
	q := strings.TrimSpace(qs.Get("q"))
	var afterSeq int64
	if a := strings.TrimSpace(qs.Get("after_seq")); a != "" {
		v, err := strconv.ParseInt(a, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid after_seq")
			return
		}
		afterSeq = v
	}
	limit := 200
	if l := strings.TrimSpace(qs.Get("limit")); l != "" {
		v, err := strconv.Atoi(l)
		if err != nil || v < 1 || v > logring.DefaultCapacity {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = v
	}
	items := s.logs.List(level, q, afterSeq, limit)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func writeLogSSE(w http.ResponseWriter, e logring.Entry) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", e.Seq, string(b))
}

func (s *Server) handleSystemLogsStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	if user, _ := auth.UserFromContext(r.Context()); user != nil {
		release, claimed := s.claimEventStream(user.ID)
		if !claimed {
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusTooManyRequests, "too many live event streams for this account; close another tab or app")
			return
		}
		defer release()
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")

	// Subscribe BEFORE replaying missed entries so nothing is lost in between. Initial auth has
	// completed under the maintenance gate; release the request count before writing to the client.
	stopCh := s.maint.StreamStopCh()
	ch, cancel := s.logs.Subscribe()
	defer cancel()
	releaseGateOp(r.Context())

	var afterSeq int64
	if rawLast := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawLast != "" {
		if v, err := strconv.ParseInt(rawLast, 10, 64); err == nil && v > 0 {
			afterSeq = v
		}
	} else if rawQ := strings.TrimSpace(r.URL.Query().Get("after_seq")); rawQ != "" {
		if v, err := strconv.ParseInt(rawQ, 10, 64); err == nil && v > 0 {
			afterSeq = v
		}
	}

	// Line numbers restart with the process: an id above the newest line is from an earlier run.
	if afterSeq > 0 {
		if newest := s.logs.List("", "", 0, 1); len(newest) == 0 || afterSeq > newest[0].Seq {
			afterSeq = 0
		}
	}

	var sentUpTo int64 = afterSeq
	initial := s.logs.List("", "", afterSeq, 200)
	if !sseSend(w, func() {
		_, _ = fmt.Fprint(w, "retry: 5000\n: connected\n\n")
		for _, e := range initial {
			writeLogSSE(w, e)
			if e.Seq > sentUpTo {
				sentUpTo = e.Seq
			}
		}
	}) {
		return
	}
	_ = flusher

	ticker := time.NewTicker(sseHeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-stopCh:
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			if e.Seq <= sentUpTo {
				continue
			}
			sentUpTo = e.Seq
			if !sseSend(w, func() { writeLogSSE(w, e) }) {
				return
			}
		case <-ticker.C:
			doneOp, ok := s.maint.TryBeginOp()
			if !ok {
				return
			}
			authorized := s.streamStillAuthorized(r, true, "owner")
			doneOp()
			if !authorized {
				return
			}
			if !sseSend(w, func() { _, _ = fmt.Fprint(w, ": heartbeat\n\n") }) {
				return
			}
		}
	}
}
