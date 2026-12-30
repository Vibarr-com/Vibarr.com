package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/downloads"
)

// registerRoutingRoutes wires the download client routing API. Every route is owner-only.
func (s *Server) registerRoutingRoutes() {
	s.handleOwner("GET /api/v1/download-clients/routing", s.handleRoutingPreview)
	s.handleOwner("PUT /api/v1/download-clients/order", s.handleSetDownloadClientOrder)
}

// normalizeRoutingModes validates the routing mode of each protocol in a settings patch.
func normalizeRoutingModes(patch map[string]any) error {
	for _, protocol := range []string{"usenet", "torrent"} {
		key := downloads.RoutingModeSettingKey(protocol)
		raw, exists := patch[key]
		if !exists {
			continue
		}
		text, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s must be priority or ratio", key)
		}
		mode, err := downloads.NormalizeRoutingMode(text)
		if err != nil {
			return fmt.Errorf("%s must be priority or ratio", key)
		}
		patch[key] = mode
	}
	return nil
}

// pushFailedDetail words a grab that no client accepted: every client with its reason, then
// where to look.
func pushFailedDetail(err error) string {
	var pe *downloads.PushError
	if errors.As(err, &pe) && len(pe.Attempts) > 0 {
		return pe.Error() + " Check Settings -> Download Clients, then retry."
	}
	return "No download client accepted this release. Check Settings -> Download Clients, then retry."
}

// handleRoutingPreview answers "which client gets the next download, and why" for one protocol
// (?protocol=usenet|torrent) or for both. An optional size_gb checks a download of that size
// against each client's size limits and free disk. Nothing is sent and no turn is used up.
func (s *Server) handleRoutingPreview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var sizeBytes int64
	if raw := strings.TrimSpace(q.Get("size_gb")); raw != "" {
		gb, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(gb) || math.IsInf(gb, 0) || gb < 0 || gb > float64(downloads.MaxClientSizeGB) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("size_gb must be a number from 0 to %d", downloads.MaxClientSizeGB))
			return
		}
		sizeBytes = int64(gb * float64(int64(1)<<30))
	}
	protocols := []string{"usenet", "torrent"}
	if raw := strings.TrimSpace(q.Get("protocol")); raw != "" {
		norm, err := downloads.NormalizeProtocol(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "protocol must be usenet or torrent")
			return
		}
		protocols = []string{norm}
	}
	out := map[string]downloads.RoutePreview{}
	for _, protocol := range protocols {
		preview, err := s.downloads.PreviewRoute(r.Context(), protocol, sizeBytes)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not work out the next download client")
			return
		}
		out[protocol] = preview
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSetDownloadClientOrder saves the routing levels of one protocol in a single step.
func (s *Server) handleSetDownloadClientOrder(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in downloads.ClientOrderInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "send the protocol and the list of levels, each a list of client ids")
		return
	}
	if err := s.downloads.SetClientOrder(r.Context(), in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "download_client.order_changed", map[string]any{"protocol": in.Protocol}, "download_client", in.Protocol)
	clients, err := s.downloads.ListClients(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the order was saved but the client list could not be read")
		return
	}
	writeJSON(w, http.StatusOK, clients)
}
