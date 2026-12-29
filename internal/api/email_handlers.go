package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/vibarr/vibarr/internal/email"
)

func (s *Server) handleEmailPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, email.BuiltinPresets())
}

func (s *Server) handleGetEmailConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.email.GetConfig(r.Context()))
}

func (s *Server) handlePatchEmailConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var patch email.ConfigPatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	view, err := s.email.SaveConfig(r.Context(), patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "email"}, "settings", "email")
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleTestEmail(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		To string `json:"to"`
	}
	if r.Body != nil {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	res, err := s.email.SendTest(r.Context(), body.To, s.instanceName(r))
	if err != nil {
		if !res.OK && res.Detail == "" {
			res.Detail = email.SanitizeError(err)
		}
		status := http.StatusBadGateway
		if errors.Is(err, email.ErrSetup) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
