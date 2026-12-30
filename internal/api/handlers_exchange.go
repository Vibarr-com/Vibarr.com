package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/exchange"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
)

type peerContextKey struct{}

func peerFromContext(ctx context.Context) (exchange.Peer, bool) {
	p, ok := ctx.Value(peerContextKey{}).(exchange.Peer)
	return p, ok
}

func extractPeerToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get("X-Vibarr-Peer-Token")); tok != "" {
		return tok
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
		return strings.TrimSpace(authHdr[7:])
	}
	return ""
}

func (s *Server) handlePeer(pattern string, fn http.HandlerFunc) {
	s.routes = append(s.routes, RouteSpec{Pattern: pattern, Access: AccessPeer})
	wrapped := withBodyCap(pattern, func(w http.ResponseWriter, r *http.Request) {
		tok := extractPeerToken(r)
		if tok == "" {
			writeError(w, http.StatusUnauthorized, "peer token required")
			return
		}
		peer, err := s.exchange.AuthenticatePeer(r.Context(), tok)
		if err != nil {
			if errors.Is(err, exchange.ErrPeerUnauthorized) {
				writeError(w, http.StatusUnauthorized, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "peer authentication error")
			return
		}
		fn(w, r.WithContext(context.WithValue(r.Context(), peerContextKey{}, peer)))
	})
	s.mux.HandleFunc(pattern, wrapped)
}

func (s *Server) registerExchangeRoutes() {
	// Owner-only management and remote watch proxy routes.
	s.handleOwner("GET /api/v1/exchange/status", s.handleExchangeStatus)
	s.handleOwner("PATCH /api/v1/exchange/identity", s.handleExchangeUpdateIdentity)
	s.handleOwner("POST /api/v1/exchange/passes", s.handleExchangeCreatePass)
	s.handleOwner("DELETE /api/v1/exchange/passes/{id}", s.handleExchangeRevokePass)
	s.handleOwner("POST /api/v1/exchange/connect", s.handleExchangeConnect)
	s.handleOwner("GET /api/v1/exchange/peers", s.handleExchangeListPeers)
	s.handleOwner("PATCH /api/v1/exchange/peers/{id}", s.handleExchangeUpdatePeer)
	s.handleOwner("POST /api/v1/exchange/peers/{id}/approve-mutual", s.handleExchangeApproveMutual)
	s.handleOwner("POST /api/v1/exchange/peers/{id}/ping", s.handleExchangePingPeer)
	s.handleOwner("DELETE /api/v1/exchange/peers/{id}", s.handleExchangeDeletePeer)
	s.handleOwner("GET /api/v1/exchange/peers/{id}/catalog", s.handleExchangePeerCatalog)
	s.handleOwner("GET /api/v1/exchange/peers/{id}/stream", s.handleExchangePeerStream)
	s.handleOwner("GET /api/v1/exchange/peers/{id}/subtitle", s.handleExchangePeerSubtitle)
	s.handleOwner("POST /api/v1/exchange/peers/{id}/download", s.handleExchangePeerDownload)
	s.handleOwner("GET /api/v1/exchange/downloads", s.handleExchangeListDownloads)
	s.handleOwner("DELETE /api/v1/exchange/downloads/{id}", s.handleExchangeCancelDownload)

	// Peer-to-peer protocol routes (never accept browser user sessions for peer access).
	s.handlePublic("POST /api/v1/exchange/v1/redeem", s.withLockdownGuard(s.handleExchangePeerRedeem))
	s.handlePeer("GET /api/v1/exchange/v1/ping", s.withLockdownGuard(s.handleExchangePeerPing))
	s.handlePeer("GET /api/v1/exchange/v1/catalog", s.withLockdownGuard(s.handleExchangePeerServeCatalog))
	s.handlePeer("GET /api/v1/exchange/v1/stream", s.withLockdownGuard(s.handleExchangePeerServeStream))
	s.handlePeer("GET /api/v1/exchange/v1/download", s.withLockdownGuard(s.handleExchangeV1Download))
	s.handlePeer("GET /api/v1/exchange/v1/subtitle", s.withLockdownGuard(s.handleExchangePeerServeSubtitle))
	s.handlePeer("POST /api/v1/exchange/v1/disconnect", s.handleExchangePeerDisconnect)
}

// Exchange returns the server-to-server library exchange service (used by tests and bootstrap).
func (s *Server) Exchange() *exchange.Service { return s.exchange }

func (s *Server) suggestedExchangeURL(r *http.Request) string {
	if s.hosting != nil {
		hc := s.hosting.getConfig()
		for _, orig := range hc.TrustedOrigins {
			o := strings.TrimRight(strings.TrimSpace(orig), "/")
			if strings.HasPrefix(strings.ToLower(o), "https://") {
				return o + hc.BaseURL
			}
		}
		if len(hc.TrustedOrigins) > 0 {
			o := strings.TrimRight(strings.TrimSpace(hc.TrustedOrigins[0]), "/")
			if o != "" {
				return o + hc.BaseURL
			}
		}
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	if host := strings.TrimSpace(r.Host); host != "" {
		return scheme + "://" + host
	}
	return ""
}

func (s *Server) handleExchangeStatus(w http.ResponseWriter, r *http.Request) {
	ident, err := s.exchange.GetOrCreateIdentity(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	passes, err := s.exchange.ListPasses(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	peers, err := s.exchange.ListPeers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	suggested := ident.PublicURL
	if suggested == "" {
		suggested = s.suggestedExchangeURL(r)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"identity":      ident,
		"suggested_url": suggested,
		"passes":        passes,
		"peers":         peers,
	})
}

func (s *Server) handleExchangeUpdateIdentity(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ServerName string `json:"server_name"`
		PublicURL  string `json:"public_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	ident, err := s.exchange.UpdateIdentity(r.Context(), body.ServerName, body.PublicURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ident)
}

func (s *Server) handleExchangeCreatePass(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to create an Exchange Pass.")
		return
	}
	var in exchange.CreatePassInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	created, err := s.exchange.CreatePass(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "exchange.pass_created", map[string]any{
		"pass_id":           created.Pass.ID,
		"verification_code": created.Pass.VerificationCode,
		"label":             created.Pass.Label,
	}, "exchange", strconv.FormatInt(created.Pass.ID, 10))
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleExchangeRevokePass(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid pass id")
		return
	}
	if err := s.exchange.RevokePass(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "active pass not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) handleExchangeConnect(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to connect a peer server.")
		return
	}
	var in exchange.ConnectInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	peer, err := s.exchange.ConnectWithPass(r.Context(), in)
	if err != nil {
		if errors.Is(err, exchange.ErrPeerAlreadyExists) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, exchange.ErrInvalidPass) || errors.Is(err, exchange.ErrUnsafePeerURL) || errors.Is(err, exchange.ErrSelfConnect) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.invalidatePeerWatchIndex()
	_, _ = s.events.Publish(r.Context(), "exchange.peer_connected", map[string]any{
		"peer_id":   peer.ID,
		"peer_name": peer.Name,
		"direction": peer.Direction,
	}, "exchange", strconv.FormatInt(peer.ID, 10))
	writeJSON(w, http.StatusCreated, peer)
}

func (s *Server) handleExchangeListPeers(w http.ResponseWriter, r *http.Request) {
	peers, err := s.exchange.ListPeers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"peers": peers})
}

func (s *Server) handleExchangeUpdatePeer(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to update a peer server.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	var in exchange.UpdatePeerInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	peer, err := s.exchange.UpdatePeer(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.invalidatePeerWatchIndex()
	writeJSON(w, http.StatusOK, peer)
}

func (s *Server) handleExchangeApproveMutual(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to approve a mutual peer.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	var body struct {
		AllowPrivateNet bool `json:"allow_private_net"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	peer, err := s.exchange.ApproveMutualPeer(r.Context(), id, body.AllowPrivateNet)
	if err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, exchange.ErrNoMutualOffer) || errors.Is(err, exchange.ErrUnsafePeerURL) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.invalidatePeerWatchIndex()
	_, _ = s.events.Publish(r.Context(), "exchange.mutual_approved", map[string]any{
		"peer_id":   peer.ID,
		"peer_name": peer.Name,
	}, "exchange", strconv.FormatInt(peer.ID, 10))
	writeJSON(w, http.StatusOK, peer)
}

func (s *Server) handleExchangePingPeer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	res, err := s.exchange.PingPeer(r.Context(), id)
	if err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleExchangeDeletePeer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	if err := s.exchange.DeletePeer(r.Context(), id); err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidatePeerWatchIndex()
	_, _ = s.events.Publish(r.Context(), "exchange.peer_removed", map[string]any{
		"peer_id": id,
	}, "exchange", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleExchangePeerCatalog(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	force := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	cat, err := s.exchange.FetchPeerCatalog(r.Context(), id, force)
	if err != nil {
		switch {
		case errors.Is(err, exchange.ErrPeerNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, exchange.ErrPeerUnauthorized):
			writeError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, exchange.ErrPeerPaused):
			writeError(w, http.StatusForbidden, err.Error())
		default:
			writeError(w, http.StatusBadGateway, err.Error())
		}
		return
	}

	// Enrich remote items with the local owner's watch progress (stored locally, never sent to the peer).
	user, _ := auth.UserFromContext(r.Context())
	progressByPath := map[string][3]float64{}
	if user != nil && user.ID > 0 {
		prefix := fmt.Sprintf("peer:%d/", id)
		rows, qerr := s.db.ReadMain().QueryContext(r.Context(),
			"SELECT rel_path, position_s, duration_s, completed FROM watch_progress WHERE user_id = ? AND rel_path LIKE ?",
			user.ID, prefix+"%",
		)
		if qerr == nil {
			defer rows.Close()
			for rows.Next() {
				var rp string
				var pos, dur float64
				var comp int
				if rows.Scan(&rp, &pos, &dur, &comp) == nil {
					progressByPath[rp] = [3]float64{pos, dur, float64(comp)}
				}
			}
		}
	}

	type playerRemoteItem struct {
		exchange.RemoteItem
		PeerID     int64   `json:"peer_id"`
		PeerName   string  `json:"peer_name"`
		ProgressID string  `json:"rel_path"`
		PositionS  float64 `json:"position_s,omitempty"`
		DurationS  float64 `json:"duration_s,omitempty"`
		Completed  bool    `json:"completed,omitempty"`
	}
	enriched := make([]playerRemoteItem, 0, len(cat.Items))
	for _, it := range cat.Items {
		key := fmt.Sprintf("peer:%d/%s", id, it.ItemID)
		row := playerRemoteItem{
			RemoteItem: it,
			PeerID:     id,
			PeerName:   cat.ServerName,
			ProgressID: key,
		}
		if p, ok := progressByPath[key]; ok {
			row.PositionS = p[0]
			row.DurationS = p[1]
			row.Completed = p[2] != 0
		}
		enriched = append(enriched, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"peer_id":         id,
		"server_id":       cat.ServerID,
		"server_name":     cat.ServerName,
		"share_movies":    cat.ShareMovies,
		"share_tv":        cat.ShareTV,
		"allow_downloads": cat.AllowDownloads,
		"movies_count":    cat.MoviesCount,
		"tv_count":        cat.TVCount,
		"fetched_at":      cat.FetchedAt,
		"from_cache":      cat.FromCache,
		"stale":           cat.Stale,
		"files":           enriched,
	})
}

func (s *Server) handleExchangePeerStream(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" {
		writeError(w, http.StatusBadRequest, "item is required")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "Too many concurrent media streams. Close another player tab and try again.")
		return
	}
	defer releaseSlot()

	resp, err := s.exchange.OpenPeerStream(r.Context(), id, itemID, r.Header.Get("Range"), r.Header.Get("If-Range"))
	if err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, exchange.ErrInvalidItem) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, "could not stream from connected server")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			writeError(w, http.StatusUnauthorized, "peer server revoked access")
		case http.StatusForbidden:
			writeError(w, http.StatusForbidden, "peer server paused or restricted this item")
		case http.StatusNotFound:
			writeError(w, http.StatusNotFound, "media item not found on peer server")
		case http.StatusTooManyRequests:
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, "peer server stream limit reached")
		default:
			writeError(w, http.StatusBadGateway, fmt.Sprintf("peer stream failed (HTTP %d)", resp.StatusCode))
		}
		return
	}

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		for _, hdr := range []string{"Content-Range", "Accept-Ranges"} {
			if v := resp.Header.Get(hdr); v != "" {
				w.Header().Set(hdr, v)
			}
		}
		w.Header().Set("Cache-Control", "private")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}

	// Allowlist only safe video MIME types from remote peers so a malicious server can never inject HTML/SVG under our origin.
	rawCT := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	safeCT := sanitizePeerVideoContentType(rawCT)
	if safeCT == "" {
		writeError(w, http.StatusBadGateway, "peer server returned an unsupported media content type")
		return
	}
	w.Header().Set("Content-Type", safeCT)
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", "inline")
	for _, hdr := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	w.Header().Set("Cache-Control", "private")
	defer s.endStreamOnMaintenance(w)()
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func sanitizePeerVideoContentType(ct string) string {
	switch ct {
	case "video/mp4", "video/webm", "video/quicktime", "video/x-matroska", "application/octet-stream", "":
		if ct == "" {
			return "application/octet-stream"
		}
		return ct
	default:
		return ""
	}
}

func (s *Server) handleExchangePeerSubtitle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" {
		writeError(w, http.StatusBadRequest, "item is required")
		return
	}
	subIdx, err := strconv.Atoi(r.URL.Query().Get("sub"))
	if err != nil || subIdx < 0 || subIdx > 64 {
		writeError(w, http.StatusBadRequest, "invalid subtitle index")
		return
	}
	offsetMs, _ := strconv.ParseInt(r.URL.Query().Get("offset_ms"), 10, 64)
	if s.subtitleSem != nil {
		select {
		case s.subtitleSem <- struct{}{}:
			defer func() { <-s.subtitleSem }()
		default:
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusTooManyRequests, "too many subtitle requests in progress")
			return
		}
	}
	raw, err := s.exchange.FetchPeerSubtitle(r.Context(), id, itemID, subIdx, offsetMs)
	if err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, exchange.ErrInvalidItem) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	sanitized := player.RenderVTT(player.DecodeSubtitleText(raw), 0)
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write([]byte(sanitized))
}

// ── Peer-to-Peer Protocol Handlers (/api/v1/exchange/v1/*) ──────────────────────────

func (s *Server) handleExchangePeerRedeem(w http.ResponseWriter, r *http.Request) {
	ip := ""
	if s.hosting != nil {
		ip = s.hosting.clientIP(r).String()
	}
	xpassRLKey := rlKey("xpass:", ip)
	if s.exchangeRL != nil {
		if ok, waitSec := s.exchangeRL.Acquire(xpassRLKey, ""); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, "too many exchange pairing attempts; try again later")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req exchange.RedeemRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	resp, err := s.exchange.RedeemPass(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, exchange.ErrInvalidPass):
			writeError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, exchange.ErrPassExpired), errors.Is(err, exchange.ErrPassUsed):
			writeError(w, http.StatusGone, err.Error())
		case errors.Is(err, exchange.ErrPeerAlreadyExists):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, exchange.ErrSelfConnect):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			if isInternalStoreErr(err) {
				slog.Warn("exchange pass redeem store error", "error", err)
				writeError(w, http.StatusInternalServerError, "could not complete pairing; please try again")
			} else {
				writeError(w, http.StatusBadRequest, err.Error())
			}
		}
		return
	}
	if s.exchangeRL != nil {
		s.exchangeRL.Forgive(xpassRLKey, "")
	}
	_, _ = s.events.Publish(r.Context(), "exchange.pass_redeemed", map[string]any{
		"peer_name":    req.PeerName,
		"offer_mutual": req.OfferMutual,
	}, "exchange", req.PeerUUID)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleExchangePeerPing(w http.ResponseWriter, r *http.Request) {
	peer, _ := peerFromContext(r.Context())
	ident, _ := s.exchange.GetOrCreateIdentity(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"server_id":        ident.ServerID,
		"server_name":      ident.ServerName,
		"version":          config.Version,
		"protocol_version": exchange.ProtocolVersion,
		"paused":           peer.SharePaused,
		"share_movies":     peer.ShareMovies,
		"share_tv":         peer.ShareTV,
		"allow_downloads":  peer.AllowDownloads,
		"timestamp":        time.Now().UTC().Format(time.RFC3339),
	})
}

// A paired server refuses a catalog with more items, or a larger answer, than this outright.
const (
	peerCatalogMaxItems = 5000
	peerCatalogMaxBytes = 9 << 20
)

// fitPeerCatalog returns the leading items that fit what a paired server accepts.
func fitPeerCatalog(scanned []localPeerMedia) []exchange.RemoteItem {
	items := make([]exchange.RemoteItem, 0, min(len(scanned), peerCatalogMaxItems))
	size := 0
	for _, entry := range scanned {
		if len(items) >= peerCatalogMaxItems {
			break
		}
		raw, err := json.Marshal(entry.Item)
		if err != nil {
			continue
		}
		if size += len(raw) + 1; size > peerCatalogMaxBytes {
			break
		}
		items = append(items, entry.Item)
	}
	return items
}

type localPeerMedia struct {
	Item     exchange.RemoteItem
	RelPath  string
	SubPaths []string
}

// peerSharedPaths maps each main-folder file the peer may see to "movie" or "tv". Only files imported
// as a movie or episode count, so home videos and saved creator videos stay private. A non-empty
// relPath limits the answer to that one file.
func (s *Server) peerSharedPaths(ctx context.Context, peer exchange.Peer, relPath string) (map[string]string, error) {
	kinds := map[string]string{}
	for _, src := range []struct{ table, kind string }{{"slots", "movie"}, {"episodes", "tv"}} {
		q := "SELECT x.file_path FROM " + src.table + " x INNER JOIN titles t ON t.id = x.title_id WHERE t.media_type = ? AND " + library.OnMainRootSQL("x")
		args := []any{src.kind}
		if relPath != "" {
			q += " AND x.file_path = ?"
			args = append(args, relPath)
		} else {
			q += " AND x.file_path != ''"
		}
		rows, err := s.db.ReadMain().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var fp string
			if err := rows.Scan(&fp); err != nil {
				_ = rows.Close()
				return nil, err
			}
			kinds[normalizeRelPath(fp)] = src.kind
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	for rel, kind := range kinds {
		if (kind == "tv" && !peer.ShareTV) || (kind == "movie" && !peer.ShareMovies) {
			delete(kinds, rel)
		}
	}
	return kinds, nil
}

func (s *Server) scanAllowedPeerLibrary(ctx context.Context, r *http.Request, peer exchange.Peer) ([]localPeerMedia, int, int, error) {
	root := s.configuredMediaDir(r)
	if strings.TrimSpace(root) == "" {
		return []localPeerMedia{}, 0, 0, nil
	}
	shared, err := s.peerSharedPaths(ctx, peer, "")
	if err != nil {
		return nil, 0, 0, err
	}
	// No cap: the movie/TV share switch is applied after the scan, so a cap here hides whole sections.
	files, err := player.ScanLibraryAllowed(root, -1, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	// Pass nil user so the host owner's private watch progress is NEVER exposed to remote peers.
	files = s.enrichPlayerFiles(ctx, nil, files)
	hashItemID, err := s.exchange.NewItemIDHasher(ctx)
	if err != nil {
		return nil, 0, 0, err
	}

	out := make([]localPeerMedia, 0, len(files))
	moviesSeen := map[string]bool{}
	tvSeen := map[string]bool{}

	for _, f := range files {
		mt, ok := shared[normalizeRelPath(f.RelPath)]
		if !ok {
			continue
		}
		itemID := hashItemID(f.RelPath)
		tracks := make([]exchange.SubtitleTrack, 0, len(f.Subtitles))
		for idx, sp := range f.Subtitles {
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(sp)), ".")
			tracks = append(tracks, exchange.SubtitleTrack{
				Index: idx,
				Label: filepath.Base(sp),
				Ext:   ext,
			})
		}
		title := f.Title
		if title == "" {
			title = strings.TrimSuffix(f.Name, filepath.Ext(f.Name))
		}
		if mt == "tv" {
			tvSeen[strings.ToLower(title)] = true
		} else {
			moviesSeen[strings.ToLower(title)] = true
		}
		out = append(out, localPeerMedia{
			Item: exchange.RemoteItem{
				ItemID:      itemID,
				Name:        f.Name,
				SizeBytes:   f.SizeBytes,
				Ext:         f.Ext,
				Subtitles:   tracks,
				TitleID:     f.TitleID,
				MediaType:   mt,
				Title:       title,
				Year:        f.Year,
				PosterURL:   f.PosterURL,
				Overview:    f.Overview,
				Season:      f.Season,
				Episode:     f.Episode,
				EpisodeName: f.EpisodeName,
				Variant:     f.Variant,
				IsSample:    f.IsSample,
			},
			RelPath:  f.RelPath,
			SubPaths: f.Subtitles,
		})
	}
	return out, len(moviesSeen), len(tvSeen), nil
}

// sharedPeerFile returns the main-folder path of an item the peer may see, or "" when there is none.
// It never reads the library folder: the index names the file, or else the imported files do.
func (s *Server) sharedPeerFile(ctx context.Context, peer exchange.Peer, itemID string) (string, error) {
	hashItemID, err := s.exchange.NewItemIDHasher(ctx)
	if err != nil {
		return "", err
	}
	indexed := ""
	if _, rel, ok := s.lookupPersistedWatchTarget(ctx, itemID); ok && hashItemID(rel) == itemID {
		indexed = rel
	}
	shared, err := s.peerSharedPaths(ctx, peer, indexed)
	if err != nil {
		return "", err
	}
	for rel := range shared {
		if hashItemID(rel) == itemID {
			return rel, nil
		}
	}
	return "", nil
}

func (s *Server) acquirePeerCatalogSlot(peerID int64) (func(), bool) {
	s.peerCatalogMu.Lock()
	if s.peerCatalogBusy == nil {
		s.peerCatalogBusy = map[int64]bool{}
	}
	if s.peerCatalogBusy[peerID] {
		s.peerCatalogMu.Unlock()
		return nil, false
	}
	s.peerCatalogBusy[peerID] = true
	s.peerCatalogMu.Unlock()
	return func() {
		s.peerCatalogMu.Lock()
		delete(s.peerCatalogBusy, peerID)
		s.peerCatalogMu.Unlock()
	}, true
}

func (s *Server) handleExchangePeerServeCatalog(w http.ResponseWriter, r *http.Request) {
	peer, _ := peerFromContext(r.Context())
	if peer.SharePaused {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	releaseCatalog, ok := s.acquirePeerCatalogSlot(peer.ID)
	if !ok {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusTooManyRequests, "catalog request already in progress")
		return
	}
	defer releaseCatalog()

	ident, err := s.exchange.GetOrCreateIdentity(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load server identity")
		return
	}
	scanned, moviesCount, tvCount, err := s.scanAllowedPeerLibrary(r.Context(), r, peer)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read shared library")
		return
	}
	items := fitPeerCatalog(scanned)
	writeJSON(w, http.StatusOK, exchange.RemoteCatalog{
		ServerID:        ident.ServerID,
		ServerName:      ident.ServerName,
		ProtocolVersion: exchange.ProtocolVersion,
		ShareMovies:     peer.ShareMovies,
		ShareTV:         peer.ShareTV,
		AllowDownloads:  peer.AllowDownloads,
		MoviesCount:     moviesCount,
		TVCount:         tvCount,
		Items:           items,
	})
}

type ctxReadSeeker struct {
	ctx context.Context
	rs  io.ReadSeeker
}

func (c *ctxReadSeeker) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.rs.Read(p)
}

func (c *ctxReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.rs.Seek(offset, whence)
}

func (s *Server) handleExchangePeerServeStream(w http.ResponseWriter, r *http.Request) {
	peer, _ := peerFromContext(r.Context())
	if peer.SharePaused {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" || len(itemID) > 64 {
		writeError(w, http.StatusBadRequest, "item is required")
		return
	}
	// Acquire per-peer stream slot BEFORE scanning the filesystem so burst requests cannot amplify disk I/O.
	// The returned context is cancelled immediately if the peer is paused, restricted, disconnected, or deleted.
	streamCtx, releasePeerSlot, ok := s.exchange.AcquirePeerStream(r.Context(), peer.ID, peer.MaxStreams)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, exchange.ErrStreamLimitReached.Error())
		return
	}
	defer releasePeerSlot()

	// Re-verify peer credentials and share flags AFTER registering the stream cancel hook so a
	// concurrent DeletePeer, MarkInboundDisconnected, or UpdatePeer cannot race past CancelPeerStreams.
	freshPeer, err := s.exchange.AuthenticatePeer(streamCtx, extractPeerToken(r))
	if err != nil {
		writeError(w, http.StatusUnauthorized, exchange.ErrPeerUnauthorized.Error())
		return
	}
	if freshPeer.SharePaused {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	if s.isLockdownEnabled(streamCtx) {
		writeLockdownError(w)
		return
	}
	peer = freshPeer

	rel, err := s.sharedPeerFile(streamCtx, peer, itemID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read shared library")
		return
	}
	if rel == "" || !player.IsVideoExt(filepath.Ext(rel)) || player.IsWorkFile(filepath.Base(rel)) {
		writeError(w, http.StatusNotFound, "media item not found")
		return
	}
	full, err := player.SafeResolve(s.configuredMediaDir(r), rel)
	if err != nil {
		writeError(w, http.StatusForbidden, "media path unavailable")
		return
	}

	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "invalid media file")
		return
	}
	if err := streamCtx.Err(); err != nil {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	w.Header().Set("Cache-Control", "private")
	if ct := player.VideoContentType(filepath.Ext(info.Name())); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	defer s.endStreamOnMaintenance(w)()
	http.ServeContent(w, r, info.Name(), info.ModTime(), &ctxReadSeeker{ctx: streamCtx, rs: f})
}

func (s *Server) handleExchangePeerServeSubtitle(w http.ResponseWriter, r *http.Request) {
	peer, _ := peerFromContext(r.Context())
	if peer.SharePaused {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	subIdx, err := strconv.Atoi(r.URL.Query().Get("sub"))
	if itemID == "" || err != nil || subIdx < 0 {
		writeError(w, http.StatusBadRequest, "item and sub index are required")
		return
	}
	offsetMs, _ := strconv.ParseInt(r.URL.Query().Get("offset_ms"), 10, 64)
	if s.peerSubtitleSem != nil {
		select {
		case s.peerSubtitleSem <- struct{}{}:
			defer func() { <-s.peerSubtitleSem }()
		default:
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusTooManyRequests, "too many subtitle requests in progress")
			return
		}
	}
	rel, err := s.sharedPeerFile(r.Context(), peer, itemID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read shared library")
		return
	}
	var subRel string
	if rel != "" {
		if subs := player.SidecarSubtitles(s.configuredMediaDir(r), rel); subIdx < len(subs) {
			subRel = subs[subIdx]
		}
	}
	if subRel == "" {
		writeError(w, http.StatusNotFound, "subtitle track not found")
		return
	}
	ext := strings.ToLower(filepath.Ext(subRel))
	if ext != ".srt" && ext != ".vtt" {
		writeError(w, http.StatusBadRequest, "unsupported subtitle format")
		return
	}
	full, err := player.SafeResolve(s.configuredMediaDir(r), subRel)
	if err != nil {
		writeError(w, http.StatusForbidden, "subtitle path unavailable")
		return
	}
	const maxSubtitleBytes = 10 << 20
	sf, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "subtitle file not found")
		return
	}
	defer sf.Close()
	fi, err := sf.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxSubtitleBytes {
		writeError(w, http.StatusNotFound, "subtitle file unavailable")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(sf, maxSubtitleBytes+1))
	if err != nil || int64(len(raw)) > maxSubtitleBytes {
		writeError(w, http.StatusNotFound, "subtitle file unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(player.RenderVTT(player.DecodeSubtitleText(raw), offsetMs)))
}

func (s *Server) handleExchangePeerDisconnect(w http.ResponseWriter, r *http.Request) {
	peer, _ := peerFromContext(r.Context())
	if err := s.exchange.MarkInboundDisconnected(r.Context(), peer.ID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"disconnected": true})
}

// isPeerProgressKey reports whether rel is an owner-only remote peer progress key ("peer:<id>/<32hex>").
func isPeerProgressKey(rel string) (int64, bool) {
	if !strings.HasPrefix(rel, "peer:") {
		return 0, false
	}
	rest := strings.TrimPrefix(rel, "peer:")
	idPart, itemPart, ok := strings.Cut(rest, "/")
	if !ok || len(itemPart) != 32 {
		return 0, false
	}
	for _, c := range itemPart {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return 0, false
		}
	}
	peerID, err := strconv.ParseInt(idPart, 10, 64)
	if err != nil || peerID <= 0 {
		return 0, false
	}
	return peerID, true
}
