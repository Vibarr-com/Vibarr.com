package exchange

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxCatalogResponseBytes   = 10 << 20 // 10 MiB hard cap on peer catalog JSON
	maxSubtitleResponseBytes  = 10 << 20 // 10 MiB hard cap on peer subtitle VTT
	maxControlResponseBytes   = 64 << 10 // 64 KiB cap on ping/redeem responses
	maxRemoteCatalogItems     = 5000     // hard cap on items accepted from a single peer catalog
	maxRemoteSubtitlesPerItem = 64       // hard cap on subtitle tracks per remote item
)

// ConnectWithPass redeems another Vibarr owner's Exchange Pass, optionally offering mutual sharing back.
func (s *Service) ConnectWithPass(ctx context.Context, in ConnectInput) (Peer, error) {
	payload, err := DecodePass(in.PassCode)
	if err != nil {
		return Peer{}, err
	}
	ident, err := s.GetOrCreateIdentity(ctx)
	if err != nil {
		return Peer{}, err
	}
	if payload.ServerID == ident.ServerID {
		return Peer{}, ErrSelfConnect
	}

	peerURL, err := validatePeerURLInternal(payload.URL, in.AllowPrivateNet, s.allowLoopbackForTests)
	if err != nil {
		return Peer{}, err
	}

	// Pre-flight duplicate & peer-limit checks BEFORE calling the remote redeem endpoint
	// so we never burn another server's single-use Exchange Pass when local insert will fail.
	var existingPeerID int64
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT id FROM exchange_peers WHERE peer_uuid = ?", payload.ServerID).Scan(&existingPeerID); err == nil {
		return Peer{}, ErrPeerAlreadyExists
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Peer{}, err
	}
	var currentPeerCount int
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM exchange_peers").Scan(&currentPeerCount); err == nil && currentPeerCount >= maxConnectedPeers {
		return Peer{}, fmt.Errorf("maximum of %d connected servers reached", maxConnectedPeers)
	}

	myName := sanitizeLabel(in.MyServerName, 64)
	if myName == "" {
		myName = ident.ServerName
	} else if myName != ident.ServerName {
		_ = s.writeSettingString(ctx, "server_name", myName)
	}

	shareMovies := true
	if in.ShareMovies != nil {
		shareMovies = *in.ShareMovies
	}
	shareTV := true
	if in.ShareTV != nil {
		shareTV = *in.ShareTV
	}
	maxStreams := clampStreams(in.MaxStreams)

	var returnToken string
	var returnTokenHash string
	var myReturnURL string
	offerMutual := false
	if in.OfferMutual && (shareMovies || shareTV) {
		rawMyURL := strings.TrimSpace(in.MyServerURL)
		if rawMyURL == "" {
			rawMyURL = ident.PublicURL
		}
		// Checked before the redeem call, so a bad address does not spend the single-use pass.
		u, err := validatePeerURLInternal(rawMyURL, true, s.allowLoopbackForTests)
		if err != nil {
			return Peer{}, fmt.Errorf("enter the address your friend can reach your server at, or untick Mutual Exchange: %w", err)
		}
		myReturnURL = u.String()
		if myReturnURL != ident.PublicURL {
			_ = s.writeSettingString(ctx, "public_url", myReturnURL)
		}
		returnToken, err = randomToken(TokenPrefix)
		if err != nil {
			return Peer{}, err
		}
		returnTokenHash = hashToken(returnToken)
		offerMutual = true
	}

	reqBody, err := json.Marshal(RedeemRequest{
		Token:           payload.Token,
		PeerUUID:        ident.ServerID,
		PeerName:        myName,
		ProtocolVersion: ProtocolVersion,
		OfferMutual:     offerMutual,
		ReturnURL:       myReturnURL,
		ReturnToken:     returnToken,
	})
	if err != nil {
		return Peer{}, err
	}

	// The other server spends the pass when it answers, so from here the connect runs to the end
	// even if the owner's request goes away; the call below has its own timeout.
	ctx = context.WithoutCancel(ctx)
	endpoint := peerURL.String() + "/api/v1/exchange/v1/redeem"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return Peer{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	client := newSafeHTTPClient(15*time.Second, in.AllowPrivateNet, peerURL.Scheme == "http", s.allowLoopbackForTests)
	t0 := time.Now()
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return Peer{}, fmt.Errorf("could not reach peer server: %w", err)
	}
	defer httpResp.Body.Close()
	latencyMs := time.Since(t0).Milliseconds()

	rawResp, err := io.ReadAll(io.LimitReader(httpResp.Body, maxControlResponseBytes+1))
	if err != nil {
		return Peer{}, fmt.Errorf("read peer redeem response: %w", err)
	}
	if httpResp.StatusCode != http.StatusOK {
		var errObj struct {
			Detail string `json:"detail"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(rawResp, &errObj)
		msg := sanitizeLabel(errObj.Detail, 160)
		if msg == "" {
			msg = sanitizeLabel(errObj.Error, 160)
		}
		if msg == "" {
			msg = fmt.Sprintf("peer rejected pass (HTTP %d)", httpResp.StatusCode)
		}
		return Peer{}, errors.New(msg)
	}

	var redeemResp RedeemResponse
	if err := json.Unmarshal(rawResp, &redeemResp); err != nil {
		return Peer{}, errors.New("peer returned invalid redeem response")
	}
	if !strings.HasPrefix(redeemResp.AccessToken, TokenPrefix) || strings.TrimSpace(redeemResp.ServerID) == "" {
		return Peer{}, errors.New("peer returned incomplete credentials")
	}
	if redeemResp.ServerID != payload.ServerID {
		return Peer{}, errors.New("peer server identity did not match the exchange pass")
	}
	if redeemResp.ServerID == ident.ServerID {
		return Peer{}, ErrSelfConnect
	}

	peerName := sanitizeLabel(redeemResp.ServerName, 64)
	if peerName == "" {
		peerName = sanitizeLabel(payload.ServerName, 64)
	}
	if peerName == "" {
		peerName = peerURL.Host
	}
	verCode := sanitizeLabel(redeemResp.VerificationCode, 24)
	if verCode == "" {
		verCode = sanitizeLabel(payload.Code, 24)
	}

	outEnc := s.db.EncryptSecret(aadOutboundToken, redeemResp.AccessToken)
	now := nowRFC3339()
	direction := "outbound"
	mutualStatus := "none"
	if offerMutual {
		direction = "bidirectional"
		mutualStatus = "active"
	}

	var peerID int64
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var existingID int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM exchange_peers WHERE peer_uuid = ?", redeemResp.ServerID).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) {
			var peerCount int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM exchange_peers").Scan(&peerCount); err != nil {
				return err
			}
			if peerCount >= maxConnectedPeers {
				return fmt.Errorf("maximum of %d connected servers reached", maxConnectedPeers)
			}
			res, err := tx.ExecContext(ctx, `
				INSERT INTO exchange_peers (
					peer_uuid, name, base_url, allow_private_net, verification_code,
					direction, share_movies, share_tv, share_paused, remote_allow_downloads, max_streams,
					inbound_token_hash, outbound_token, mutual_status,
					last_status, last_ping_ms, last_seen_at, last_error, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, 'online', ?, ?, '', ?, ?)`,
				redeemResp.ServerID, peerName, peerURL.String(), boolToInt(in.AllowPrivateNet), verCode,
				direction, boolToInt(shareMovies), boolToInt(shareTV), boolToInt(redeemResp.AllowDownloads), maxStreams,
				returnTokenHash, outEnc, mutualStatus,
				latencyMs, now, now, now,
			)
			if err != nil {
				return err
			}
			peerID, err = res.LastInsertId()
			return err
		} else if err != nil {
			return err
		}
		return ErrPeerAlreadyExists
	}); err != nil {
		// The other server already holds a link for us that we could not save: ask it to drop
		// the link, so it does not refuse the next pass as already paired.
		_ = s.notifyPeerDisconnectWithCreds(ctx, Peer{BaseURL: peerURL.String(), AllowPrivateNet: in.AllowPrivateNet}, redeemResp.AccessToken)
		return Peer{}, fmt.Errorf("the other server accepted the pass but the connection could not be saved here (%w); ask its owner for a new pass and try again", err)
	}

	_ = s.deleteCachedCatalog(ctx, peerID)
	return s.GetPeer(ctx, peerID)
}

// ApproveMutualPeer activates a pending mutual exchange offer from a peer that redeemed one of our passes.
func (s *Service) ApproveMutualPeer(ctx context.Context, peerID int64, allowPrivateNet bool) (Peer, error) {
	var (
		pendingURL    string
		pendingTokEnc string
		mutualStatus  string
	)
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT pending_mutual_url, pending_mutual_token, mutual_status FROM exchange_peers WHERE id = ?",
		peerID,
	).Scan(&pendingURL, &pendingTokEnc, &mutualStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, ErrPeerNotFound
	}
	if err != nil {
		return Peer{}, err
	}
	if mutualStatus != "offered" || strings.TrimSpace(pendingURL) == "" || strings.TrimSpace(pendingTokEnc) == "" {
		return Peer{}, ErrNoMutualOffer
	}
	plainTok, err := s.db.DecryptSecret(aadPendingMutual, pendingTokEnc)
	if err != nil || !strings.HasPrefix(plainTok, TokenPrefix) {
		return Peer{}, errors.New("could not decrypt pending mutual exchange credential")
	}
	parsedURL, err := validatePeerURLInternal(pendingURL, allowPrivateNet, s.allowLoopbackForTests)
	if err != nil {
		return Peer{}, err
	}

	// Verify the peer is reachable and accepts the token before promoting it.
	pingRes := s.pingRaw(ctx, parsedURL.String(), plainTok, allowPrivateNet)
	if !pingRes.Online && !pingRes.Paused {
		return Peer{}, fmt.Errorf("could not verify mutual server: %s", pingRes.Error)
	}

	outEnc := s.db.EncryptSecret(aadOutboundToken, plainTok)
	now := nowRFC3339()
	status := "online"
	if pingRes.Paused {
		status = "paused"
	}
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE exchange_peers
			SET base_url = ?, allow_private_net = ?, outbound_token = ?,
			    direction = 'bidirectional', mutual_status = 'active',
			    pending_mutual_url = '', pending_mutual_token = '',
			    remote_allow_downloads = ?,
			    last_status = ?, last_ping_ms = ?, last_seen_at = ?, last_error = '', updated_at = ?
			WHERE id = ?`,
			parsedURL.String(), boolToInt(allowPrivateNet), outEnc,
			boolToInt(pingRes.AllowDownloads),
			status, pingRes.LatencyMs, now, now, peerID,
		)
		return err
	}); err != nil {
		return Peer{}, err
	}
	_ = s.deleteCachedCatalog(ctx, peerID)
	return s.GetPeer(ctx, peerID)
}

func (s *Service) peerOutboundCreds(ctx context.Context, peerID int64) (Peer, string, error) {
	row := s.db.ReadMain().QueryRowContext(ctx, `
		SELECT id, peer_uuid, name, base_url, allow_private_net, verification_code,
		       direction, share_movies, share_tv, share_paused, allow_downloads, remote_allow_downloads, max_streams,
		       inbound_token_hash, outbound_token, mutual_status, pending_mutual_url,
		       last_status, last_ping_ms, last_seen_at, last_error,
		       remote_movies_count, remote_tv_count, created_at, updated_at
		FROM exchange_peers
		WHERE id = ?`, peerID)
	p, _, outEnc, err := scanPeerRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, "", ErrPeerNotFound
	}
	if err != nil {
		return Peer{}, "", err
	}
	if strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(outEnc) == "" {
		return p, "", errors.New("this server only watches your library and has not shared its library back")
	}
	tok, err := s.db.DecryptSecret(aadOutboundToken, outEnc)
	if err != nil || strings.TrimSpace(tok) == "" {
		return p, "", errors.New("stored peer token could not be decrypted")
	}
	if _, err := validatePeerURLInternal(p.BaseURL, p.AllowPrivateNet, s.allowLoopbackForTests); err != nil {
		return p, "", err
	}
	return p, tok, nil
}

func (s *Service) pingRaw(ctx context.Context, baseURL, token string, allowPrivate bool) PingResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/v1/exchange/v1/ping", nil)
	if err != nil {
		return PingResult{Error: err.Error()}
	}
	req.Header.Set("X-Vibarr-Peer-Token", token)
	req.Header.Set("Accept", "application/json")

	isHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(baseURL)), "http://")
	client := newSafeHTTPClient(10*time.Second, allowPrivate, isHTTP, s.allowLoopbackForTests)
	t0 := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(t0).Milliseconds()
	if err != nil {
		return PingResult{LatencyMs: latency, Error: err.Error()}
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseBytes))
	if resp.StatusCode == http.StatusUnauthorized {
		return PingResult{LatencyMs: latency, Error: "access revoked by peer server"}
	}
	if resp.StatusCode != http.StatusOK {
		return PingResult{LatencyMs: latency, Error: fmt.Sprintf("peer returned HTTP %d", resp.StatusCode)}
	}
	var payload struct {
		OK             bool   `json:"ok"`
		ServerName     string `json:"server_name"`
		Version        string `json:"version"`
		Paused         bool   `json:"paused"`
		AllowDownloads bool   `json:"allow_downloads"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || (!payload.OK && payload.ServerName == "" && payload.Version == "") {
		return PingResult{LatencyMs: latency, Error: "peer did not return a valid Vibarr ping response"}
	}
	return PingResult{
		Online:         !payload.Paused,
		Paused:         payload.Paused,
		AllowDownloads: payload.AllowDownloads,
		LatencyMs:      latency,
		ServerName:     payload.ServerName,
		Version:        payload.Version,
	}
}

func (s *Service) PingPeer(ctx context.Context, peerID int64) (PingResult, error) {
	p, tok, err := s.peerOutboundCreds(ctx, peerID)
	if err != nil {
		return PingResult{}, err
	}
	res := s.pingRaw(ctx, p.BaseURL, tok, p.AllowPrivateNet)
	status := "offline"
	if res.Online {
		status = "online"
	} else if res.Paused {
		status = "paused"
	} else if strings.Contains(strings.ToLower(res.Error), "revoked") {
		status = "revoked"
	}
	now := nowRFC3339()
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE exchange_peers
			SET last_status = ?, last_ping_ms = ?,
			    last_seen_at = CASE WHEN ? IN ('online', 'paused') THEN ? ELSE last_seen_at END,
			    remote_allow_downloads = CASE WHEN ? IN ('online', 'paused') THEN ? ELSE remote_allow_downloads END,
			    last_error = ?, updated_at = ?
			WHERE id = ?`,
			status, res.LatencyMs, status, now, status, boolToInt(res.AllowDownloads), sanitizeLabel(res.Error, 240), now, peerID,
		)
		return err
	})
	if status == "paused" || status == "revoked" {
		_ = s.deleteCachedCatalog(ctx, peerID)
		_ = s.purgePeerWatchIndex(ctx, peerID)
	}
	return res, nil
}

func (s *Service) readCachedCatalog(ctx context.Context, peerID int64) (RemoteCatalog, bool, bool) {
	if s.db == nil || s.db.Cache == nil {
		return RemoteCatalog{}, false, false
	}
	var raw, fetchedAt, expiresAt string
	err := s.db.Cache.QueryRowContext(ctx,
		"SELECT payload_json, fetched_at, expires_at FROM exchange_catalog_cache WHERE peer_id = ?",
		peerID,
	).Scan(&raw, &fetchedAt, &expiresAt)
	if err != nil || raw == "" {
		return RemoteCatalog{}, false, false
	}
	var cat RemoteCatalog
	if json.Unmarshal([]byte(raw), &cat) != nil {
		return RemoteCatalog{}, false, false
	}
	cat.PeerID = peerID
	cat.FetchedAt = fetchedAt
	cat.FromCache = true
	fresh := expiresAt > nowRFC3339()
	cat.Stale = !fresh
	return cat, true, fresh
}

func (s *Service) writeCachedCatalog(ctx context.Context, peerID int64, cat RemoteCatalog) {
	if s.db == nil || s.db.Cache == nil {
		return
	}
	raw, err := json.Marshal(cat)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	fetched := now.Format(time.RFC3339)
	expires := now.Add(catalogCacheTTL).Format(time.RFC3339)
	_ = s.db.WriteCache(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_catalog_cache (peer_id, payload_json, item_count, fetched_at, expires_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(peer_id) DO UPDATE SET
				payload_json = excluded.payload_json,
				item_count = excluded.item_count,
				fetched_at = excluded.fetched_at,
				expires_at = excluded.expires_at`,
			peerID, string(raw), len(cat.Items), fetched, expires,
		)
		return err
	})
}

func (s *Service) deleteCachedCatalog(ctx context.Context, peerID int64) error {
	if s.db == nil || s.db.Cache == nil {
		return nil
	}
	return s.db.WriteCache(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM exchange_catalog_cache WHERE peer_id = ?", peerID)
		return err
	})
}

// purgePeerWatchIndex atomically removes a revoked or paused peer's indexed Watch rows and
// refreshes the cached 'peers' counter so neither catalog route can leak stale peer metadata.
func (s *Service) purgePeerWatchIndex(ctx context.Context, peerID int64) error {
	if s.db == nil || peerID <= 0 {
		return nil
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM watch_peer_index WHERE peer_id = ?", peerID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index")
		return err
	})
}

type boundedSubtitleTracks []SubtitleTrack

func (b *boundedSubtitleTracks) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		*b = nil
		return nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return errors.New("subtitles must be a JSON array")
	}
	out := make([]SubtitleTrack, 0, 8)
	seen := 0
	for dec.More() {
		seen++
		if seen > maxRemoteSubtitlesPerItem*4 {
			return fmt.Errorf("peer item exceeds %d subtitle limit", maxRemoteSubtitlesPerItem)
		}
		if len(out) >= maxRemoteSubtitlesPerItem {
			// Skip modest excess tracks without allocating unbounded structs.
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return err
			}
			continue
		}
		var sub SubtitleTrack
		if err := dec.Decode(&sub); err != nil {
			return err
		}
		out = append(out, sub)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	*b = out
	return nil
}

type boundedRemoteItems []RemoteItem

func (b *boundedRemoteItems) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		*b = nil
		return nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return errors.New("items must be a JSON array")
	}
	out := make([]RemoteItem, 0, 64)
	for dec.More() {
		if len(out) >= maxRemoteCatalogItems {
			return fmt.Errorf("peer catalog exceeds %d item limit", maxRemoteCatalogItems)
		}
		var wire struct {
			ItemID      string                `json:"item_id"`
			Name        string                `json:"name"`
			SizeBytes   int64                 `json:"size_bytes"`
			Ext         string                `json:"ext"`
			Subtitles   boundedSubtitleTracks `json:"subtitles"`
			TitleID     int64                 `json:"title_id,omitempty"`
			MediaType   string                `json:"media_type"`
			Title       string                `json:"title"`
			Year        int                   `json:"year,omitempty"`
			PosterURL   string                `json:"poster_url,omitempty"`
			Overview    string                `json:"overview,omitempty"`
			Season      int                   `json:"season,omitempty"`
			Episode     int                   `json:"episode,omitempty"`
			EpisodeName string                `json:"episode_name,omitempty"`
			Variant     string                `json:"variant,omitempty"`
			IsSample    bool                  `json:"is_sample,omitempty"`
		}
		if err := dec.Decode(&wire); err != nil {
			return err
		}
		out = append(out, RemoteItem{
			ItemID:      wire.ItemID,
			Name:        wire.Name,
			SizeBytes:   wire.SizeBytes,
			Ext:         wire.Ext,
			Subtitles:   []SubtitleTrack(wire.Subtitles),
			TitleID:     wire.TitleID,
			MediaType:   wire.MediaType,
			Title:       wire.Title,
			Year:        wire.Year,
			PosterURL:   wire.PosterURL,
			Overview:    wire.Overview,
			Season:      wire.Season,
			Episode:     wire.Episode,
			EpisodeName: wire.EpisodeName,
			Variant:     wire.Variant,
			IsSample:    wire.IsSample,
		})
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	*b = out
	return nil
}

func decodeBoundedRemoteCatalog(raw []byte) (RemoteCatalog, error) {
	var wire struct {
		ServerID        string             `json:"server_id"`
		ServerName      string             `json:"server_name"`
		ProtocolVersion int                `json:"protocol_version"`
		ShareMovies     bool               `json:"share_movies"`
		ShareTV         bool               `json:"share_tv"`
		AllowDownloads  bool               `json:"allow_downloads"`
		MoviesCount     int                `json:"movies_count"`
		TVCount         int                `json:"tv_count"`
		Items           boundedRemoteItems `json:"items"`
		Truncated       bool               `json:"truncated"`
		TotalItems      int                `json:"total_items"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return RemoteCatalog{}, err
	}
	// The counts are distinct titles in the whole shared library, so fewer titles here means the list was cut.
	movies, shows := map[string]bool{}, map[string]bool{}
	for _, it := range wire.Items {
		if it.MediaType == "tv" {
			shows[strings.ToLower(it.Title)] = true
		} else {
			movies[strings.ToLower(it.Title)] = true
		}
	}
	truncated := wire.Truncated || wire.MoviesCount > len(movies) || wire.TVCount > len(shows)
	totalItems := max(wire.TotalItems, 0)
	return RemoteCatalog{
		ServerID:        wire.ServerID,
		ServerName:      wire.ServerName,
		ProtocolVersion: wire.ProtocolVersion,
		ShareMovies:     wire.ShareMovies,
		ShareTV:         wire.ShareTV,
		AllowDownloads:  wire.AllowDownloads,
		MoviesCount:     wire.MoviesCount,
		TVCount:         wire.TVCount,
		Items:           []RemoteItem(wire.Items),
		Truncated:       truncated,
		TotalItems:      totalItems,
	}, nil
}

// FetchPeerCatalog retrieves a peer server's shared movies & TV catalog (cached in cache.db for 5 minutes).
func (s *Service) FetchPeerCatalog(ctx context.Context, peerID int64, forceRefresh bool) (RemoteCatalog, error) {
	p, tok, err := s.peerOutboundCreds(ctx, peerID)
	if err != nil {
		return RemoteCatalog{}, err
	}
	cached, hasCached, isFresh := s.readCachedCatalog(ctx, peerID)
	if hasCached && isFresh && !forceRefresh && p.LastStatus != "paused" && p.LastStatus != "revoked" {
		return cached, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/api/v1/exchange/v1/catalog", nil)
	if err != nil {
		return RemoteCatalog{}, err
	}
	req.Header.Set("X-Vibarr-Peer-Token", tok)
	req.Header.Set("Accept", "application/json")

	isHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.BaseURL)), "http://")
	client := newSafeHTTPClient(20*time.Second, p.AllowPrivateNet, isHTTP, s.allowLoopbackForTests)
	t0 := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(t0).Milliseconds()
	if err != nil {
		s.recordPeerFetchResult(ctx, peerID, "offline", latency, err.Error(), -1, -1, -1)
		if hasCached && p.LastStatus != "paused" && p.LastStatus != "revoked" {
			cached.Stale = true
			return cached, nil
		}
		return RemoteCatalog{}, fmt.Errorf("peer server is unreachable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		s.recordPeerFetchResult(ctx, peerID, "revoked", latency, "access revoked by peer server", -1, -1, -1)
		_ = s.deleteCachedCatalog(ctx, peerID)
		_ = s.purgePeerWatchIndex(ctx, peerID)
		return RemoteCatalog{}, ErrPeerUnauthorized
	}
	if resp.StatusCode == http.StatusForbidden {
		s.recordPeerFetchResult(ctx, peerID, "paused", latency, "sharing paused by peer server", -1, -1, -1)
		_ = s.deleteCachedCatalog(ctx, peerID)
		_ = s.purgePeerWatchIndex(ctx, peerID)
		return RemoteCatalog{}, ErrPeerPaused
	}
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("peer catalog failed (HTTP %d)", resp.StatusCode)
		s.recordPeerFetchResult(ctx, peerID, "offline", latency, msg, -1, -1, -1)
		if hasCached && p.LastStatus != "paused" && p.LastStatus != "revoked" {
			cached.Stale = true
			return cached, nil
		}
		return RemoteCatalog{}, errors.New(msg)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogResponseBytes+1))
	if err != nil {
		return RemoteCatalog{}, err
	}
	if int64(len(raw)) > maxCatalogResponseBytes {
		return RemoteCatalog{}, errors.New("peer catalog exceeds 10 MiB limit")
	}
	cat, err := decodeBoundedRemoteCatalog(raw)
	if err != nil {
		if strings.Contains(err.Error(), "item limit") {
			return RemoteCatalog{}, err
		}
		return RemoteCatalog{}, errors.New("peer returned malformed catalog JSON")
	}
	cat.PeerID = peerID
	cat.ServerName = sanitizeLabel(cat.ServerName, 64)
	if cat.ServerName == "" {
		cat.ServerName = p.Name
	}
	cleanItems := make([]RemoteItem, 0, len(cat.Items))
	for _, it := range cat.Items {
		it.ItemID = strings.TrimSpace(it.ItemID)
		if !isValidRemoteItemID(it.ItemID) {
			continue
		}
		it.Name = sanitizeLabel(it.Name, 256)
		it.Title = sanitizeLabel(it.Title, 256)
		it.Overview = sanitizeLabel(it.Overview, 2000)
		it.EpisodeName = sanitizeLabel(it.EpisodeName, 256)
		it.Variant = sanitizeLabel(it.Variant, 64)
		it.Ext = sanitizeLabel(strings.ToLower(it.Ext), 16)
		it.MediaType = strings.ToLower(strings.TrimSpace(it.MediaType))
		if it.MediaType != "movie" && it.MediaType != "tv" {
			it.MediaType = "movie"
		}
		it.PosterURL = sanitizeRemotePosterURL(it.PosterURL)
		if len(it.Subtitles) > maxRemoteSubtitlesPerItem {
			it.Subtitles = it.Subtitles[:maxRemoteSubtitlesPerItem]
		}
		if len(it.Subtitles) > 0 {
			cleanSubs := make([]SubtitleTrack, 0, len(it.Subtitles))
			for _, sub := range it.Subtitles {
				if sub.Index < 0 || sub.Index > maxRemoteSubtitlesPerItem {
					continue
				}
				cleanSubs = append(cleanSubs, SubtitleTrack{
					Index: sub.Index,
					Label: sanitizeLabel(sub.Label, 128),
					Ext:   sanitizeLabel(strings.ToLower(sub.Ext), 16),
				})
			}
			it.Subtitles = cleanSubs
		} else {
			it.Subtitles = nil
		}
		cleanItems = append(cleanItems, it)
	}
	cat.Items = cleanItems
	cat.FetchedAt = nowRFC3339()
	cat.FromCache = false
	cat.Stale = false

	s.writeCachedCatalog(ctx, peerID, cat)
	s.recordPeerFetchResult(ctx, peerID, "online", latency, "", cat.MoviesCount, cat.TVCount, boolToInt(cat.AllowDownloads))
	return cat, nil
}

func (s *Service) recordPeerFetchResult(ctx context.Context, peerID int64, status string, latencyMs int64, errMsg string, moviesCount, tvCount, remoteAllowDownloads int) {
	now := nowRFC3339()
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if moviesCount >= 0 && tvCount >= 0 {
			if remoteAllowDownloads >= 0 {
				_, err := tx.ExecContext(ctx, `
					UPDATE exchange_peers
					SET last_status = ?, last_ping_ms = ?, last_seen_at = ?, last_error = ?,
					    remote_movies_count = ?, remote_tv_count = ?, remote_allow_downloads = ?, updated_at = ?
					WHERE id = ?`,
					status, latencyMs, now, sanitizeLabel(errMsg, 240), moviesCount, tvCount, remoteAllowDownloads, now, peerID,
				)
				return err
			}
			_, err := tx.ExecContext(ctx, `
				UPDATE exchange_peers
				SET last_status = ?, last_ping_ms = ?, last_seen_at = ?, last_error = ?,
				    remote_movies_count = ?, remote_tv_count = ?, updated_at = ?
				WHERE id = ?`,
				status, latencyMs, now, sanitizeLabel(errMsg, 240), moviesCount, tvCount, now, peerID,
			)
			return err
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE exchange_peers
			SET last_status = ?, last_ping_ms = ?, last_error = ?, updated_at = ?
			WHERE id = ?`,
			status, latencyMs, sanitizeLabel(errMsg, 240), now, peerID,
		)
		return err
	})
}

// OpenPeerDownload opens a download response to a peer's /exchange/v1/download endpoint
// using the SSRF-safe HTTP client with no overall transfer timeout.
func (s *Service) OpenPeerDownload(ctx context.Context, peerID int64, itemID string) (*http.Response, error) {
	p, tok, err := s.peerOutboundCreds(ctx, peerID)
	if err != nil {
		return nil, err
	}
	itemID = strings.TrimSpace(itemID)
	if !isValidRemoteItemID(itemID) {
		return nil, ErrInvalidItem
	}
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/api/v1/exchange/v1/download?item=" + url.QueryEscape(itemID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Vibarr-Peer-Token", tok)

	isHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.BaseURL)), "http://")
	client := newSafeHTTPClientWithHeaderTimeout(0, p.AllowPrivateNet, isHTTP, s.allowLoopbackForTests, true)
	return client.Do(req)
}

// OpenPeerStream opens a streaming HTTP response to a peer's /exchange/v1/stream endpoint,
// forwarding HTTP Range headers with no overall client timeout so full-length movies stream uninterrupted.
func (s *Service) OpenPeerStream(ctx context.Context, peerID int64, itemID, rangeHeader, ifRangeHeader string) (*http.Response, error) {
	p, tok, err := s.peerOutboundCreds(ctx, peerID)
	if err != nil {
		return nil, err
	}
	itemID = strings.TrimSpace(itemID)
	if !isValidRemoteItemID(itemID) {
		return nil, ErrInvalidItem
	}
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/api/v1/exchange/v1/stream?item=" + url.QueryEscape(itemID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Vibarr-Peer-Token", tok)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	if ifRangeHeader != "" {
		req.Header.Set("If-Range", ifRangeHeader)
	}

	isHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.BaseURL)), "http://")
	client := newSafeHTTPClientWithHeaderTimeout(0, p.AllowPrivateNet, isHTTP, s.allowLoopbackForTests, true)
	return client.Do(req)
}

// FetchPeerSubtitle proxies a WebVTT subtitle track from a connected peer server (capped at 10 MiB).
func (s *Service) FetchPeerSubtitle(ctx context.Context, peerID int64, itemID string, subIdx int, offsetMs int64) ([]byte, error) {
	p, tok, err := s.peerOutboundCreds(ctx, peerID)
	if err != nil {
		return nil, err
	}
	itemID = strings.TrimSpace(itemID)
	if !isValidRemoteItemID(itemID) {
		return nil, ErrInvalidItem
	}
	endpoint := fmt.Sprintf("%s/api/v1/exchange/v1/subtitle?item=%s&sub=%d&offset_ms=%s",
		strings.TrimRight(p.BaseURL, "/"),
		url.QueryEscape(itemID),
		subIdx,
		strconv.FormatInt(offsetMs, 10),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Vibarr-Peer-Token", tok)

	isHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.BaseURL)), "http://")
	client := newSafeHTTPClient(15*time.Second, p.AllowPrivateNet, isHTTP, s.allowLoopbackForTests)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("peer subtitle unavailable (HTTP %d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxSubtitleResponseBytes {
		return nil, errors.New("peer subtitle exceeds 10 MiB limit")
	}
	return raw, nil
}

func (s *Service) notifyPeerDisconnectWithCreds(ctx context.Context, p Peer, tok string) error {
	if strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(tok) == "" {
		return nil
	}
	shortCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(shortCtx, http.MethodPost, strings.TrimRight(p.BaseURL, "/")+"/api/v1/exchange/v1/disconnect", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vibarr-Peer-Token", tok)
	isHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.BaseURL)), "http://")
	client := newSafeHTTPClient(3*time.Second, p.AllowPrivateNet, isHTTP, s.allowLoopbackForTests)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}
