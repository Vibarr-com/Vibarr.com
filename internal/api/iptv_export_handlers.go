package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/iptv"
)

type iptvViewerLogicalChannel struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	ChannelNumber int    `json:"channel_number"`
	GroupTitle    string `json:"group_title"`
	StreamPath    string `json:"stream_path"`
}

func (s *Server) handleIPTVListLogical(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	kidsOnly := user != nil && user.Role == "kid"
	list, err := s.iptv.ListLogicalChannels(r.Context(), kidsOnly)
	if err != nil {
		writeIPTVError(w, err, "logical channel not found")
		return
	}
	if !iptvIsOwner(r) {
		trimmed := make([]iptvViewerLogicalChannel, 0, len(list))
		for _, lc := range list {
			trimmed = append(trimmed, iptvViewerLogicalChannel{
				ID:            lc.ID,
				Name:          lc.Name,
				ChannelNumber: lc.ChannelNumber,
				GroupTitle:    lc.GroupTitle,
				StreamPath:    "/api/v1/player/iptv/logical/" + strconv.FormatInt(lc.ID, 10) + "/stream",
			})
		}
		writeJSON(w, http.StatusOK, trimmed)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleIPTVCreateLogical(w http.ResponseWriter, r *http.Request) {
	var in iptv.CreateLogicalInput
	if !decodeIPTVBody(w, r, &in) {
		return
	}
	created, err := s.iptv.CreateLogicalChannel(r.Context(), in)
	if err != nil {
		writeIPTVError(w, err, "logical channel not found")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleIPTVDeleteLogical(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if err := s.iptv.DeleteLogicalChannel(r.Context(), id); err != nil {
		writeIPTVError(w, err, "logical channel not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleIPTVLogicalSuggestions(w http.ResponseWriter, r *http.Request) {
	list, err := s.iptv.SuggestFailoverGroups(r.Context())
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleIPTVLogicalStream(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	kidsOnly := user != nil && user.Role == "kid"
	limited := !iptvIsOwner(r)
	screen := "logical:" + strconv.FormatInt(id, 10)
	maxStreams := 0
	if limited {
		_, maxStreams = s.iptvMemberAccess(r.Context())
		// Refuse before resolving: picking a source contacts the provider and can cool a source down.
		if !s.iptvSlots.WouldAdmit(iptvViewerKey(r), screen, maxStreams) {
			writeIPTVScreensInUse(w)
			return
		}
	}
	var target iptv.StreamTarget
	var err error
	if r.URL.Query().Get("seg") != "" {
		target, err = s.iptv.ResolveLogicalStreamTargetNoProbe(r.Context(), id, kidsOnly)
	} else {
		target, err = s.iptv.ResolveLogicalStreamTarget(r.Context(), id, kidsOnly)
	}
	if err != nil {
		writeIPTVError(w, err, "logical channel unavailable")
		return
	}
	if limited {
		var done func()
		var ok bool
		if w, r, done, ok = s.claimIPTVScreen(w, r, iptvViewerKey(r), screen, maxStreams); !ok {
			return
		}
		defer done()
	}
	target.SourceChannelID = target.ID
	target.ID = id
	target.Logical = true
	role := ""
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		role = u.Role
	}
	owner, req := iptvIsOwner(r), r
	sourceID := target.SourceChannelID
	w = &iptvRecheckWriter{ResponseWriter: w, next: time.Now().Add(iptvStreamRecheckEvery()), check: func() bool {
		return s.iptvLogicalStreamStillAllowed(req, id, sourceID, role, owner, kidsOnly)
	}}
	s.iptv.ServeStream(w, r, target)
}

func (s *Server) handleIPTVListExportTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.iptv.ListExportTokens(r.Context())
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleIPTVCreateExportToken(w http.ResponseWriter, r *http.Request) {
	if s.getAuthMode() == "no_auth" {
		writeError(w, http.StatusBadRequest, "Export links cannot be created while login is turned off. Re-enable Login Mode in Settings → General first.")
		return
	}
	if refuseUnsignedOwner(w, r) {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeIPTVBody(w, r, &body) {
			return
		}
	}
	created, err := s.iptv.CreateExportToken(r.Context(), body.Name)
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	base := s.requestBaseURL(r)
	created.PlaylistURL = base + "/api/v1/iptv/export/playlist.m3u?token=" + created.RawToken
	created.GuideURL = base + "/api/v1/iptv/export/guide.xml?token=" + created.RawToken
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleIPTVRevokeExportToken(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if err := s.iptv.RevokeExportToken(r.Context(), id); err != nil {
		writeIPTVError(w, err, "export token not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) extractIPTVExportToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.URL.Query().Get("token")); tok != "" {
		return tok
	}
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) > 7 && strings.EqualFold(hdr[:7], "Bearer ") {
		return strings.TrimSpace(hdr[7:])
	}
	return ""
}

func (s *Server) requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r != nil && (r.TLS != nil || (s.hosting != nil && (s.hosting.isTrustedPeer(r) || (s.hosting.edge != nil && s.hosting.edge.vouchesForwardedProto(r))) && forwardedProtoIsHTTPS(r))) {
		scheme = "https"
	}
	host := strings.NewReplacer("\r", "", "\n", "").Replace(strings.TrimSpace(r.Host))
	if host == "" {
		host = "localhost:9705"
	}
	base := ""
	if s.hosting != nil {
		base = strings.TrimRight(s.hosting.getConfig().BaseURL, "/")
	}
	return scheme + "://" + host + base
}

func (s *Server) handleIPTVExportPlaylist(w http.ResponseWriter, r *http.Request) {
	rawTok := s.extractIPTVExportToken(r)
	if _, err := s.iptv.VerifyExportToken(r.Context(), rawTok); err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or revoked export token")
		return
	}
	m3u, err := s.iptv.ExportCleanedM3U(r.Context(), s.requestBaseURL(r), rawTok)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to export playlist")
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(m3u))
}

func (s *Server) handleIPTVExportGuide(w http.ResponseWriter, r *http.Request) {
	rawTok := s.extractIPTVExportToken(r)
	if _, err := s.iptv.VerifyExportToken(r.Context(), rawTok); err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or revoked export token")
		return
	}
	raw, err := s.iptv.ExportCleanedXMLTV(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to export guide")
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
}

func (s *Server) handleIPTVExportStreamLogical(w http.ResponseWriter, r *http.Request) {
	rawTok := s.extractIPTVExportToken(r)
	tokID, err := s.iptv.VerifyExportToken(r.Context(), rawTok)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or revoked export token")
		return
	}
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	viewerKey := "export:" + strconv.FormatInt(tokID, 10)
	screen := "logical:" + strconv.FormatInt(id, 10)
	_, maxStreams := s.iptvMemberAccess(r.Context())
	// Refuse before resolving: picking a source contacts the provider and can cool a source down.
	if !s.iptvSlots.WouldAdmit(viewerKey, screen, maxStreams) {
		writeIPTVScreensInUse(w)
		return
	}
	var target iptv.StreamTarget
	if r.URL.Query().Get("seg") != "" {
		target, err = s.iptv.ResolveLogicalStreamTargetNoProbe(r.Context(), id, false)
	} else {
		target, err = s.iptv.ResolveLogicalStreamTarget(r.Context(), id, false)
	}
	if err != nil {
		writeIPTVError(w, err, "logical channel unavailable")
		return
	}
	w, r, done, ok := s.claimIPTVScreen(w, r, viewerKey, screen, maxStreams)
	if !ok {
		return
	}
	defer done()
	target.SourceChannelID = target.ID
	target.ID = id
	target.Logical = true
	req := r
	w = &iptvRecheckWriter{ResponseWriter: w, next: time.Now().Add(iptvStreamRecheckEvery()), check: func() bool {
		_, verr := s.iptv.VerifyExportToken(req.Context(), rawTok)
		return verr == nil && !s.isLockdownEnabled(req.Context())
	}}
	s.iptv.ServeStream(w, r, target)
}

func (s *Server) handleIPTVExportStreamChannel(w http.ResponseWriter, r *http.Request) {
	rawTok := s.extractIPTVExportToken(r)
	tokID, err := s.iptv.VerifyExportToken(r.Context(), rawTok)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or revoked export token")
		return
	}
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	target, err := s.iptv.GetChannelForStream(r.Context(), id, false)
	if err != nil {
		writeIPTVError(w, err, "channel unavailable")
		return
	}
	_, maxStreams := s.iptvMemberAccess(r.Context())
	w, r, done, ok := s.claimIPTVScreen(w, r, "export:"+strconv.FormatInt(tokID, 10), "ch:"+strconv.FormatInt(id, 10), maxStreams)
	if !ok {
		return
	}
	defer done()
	req := r
	w = &iptvRecheckWriter{ResponseWriter: w, next: time.Now().Add(iptvStreamRecheckEvery()), check: func() bool {
		_, verr := s.iptv.VerifyExportToken(req.Context(), rawTok)
		return verr == nil && !s.isLockdownEnabled(req.Context())
	}}
	s.iptv.ServeStream(w, r, target)
}
