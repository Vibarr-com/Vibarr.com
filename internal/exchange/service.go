package exchange

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	settingsNS        = "exchange"
	aadOutboundToken  = "exchange_peers.outbound_token"
	aadPendingMutual  = "exchange_peers.pending_mutual_token"
	aadItemHMACKey    = "exchange.item_hmac_key"
	catalogCacheTTL   = 5 * time.Minute
	maxActivePasses   = 20
	maxConnectedPeers = 50
)

type Service struct {
	db                    *db.Manager
	streamMu              sync.Mutex
	activeStreams         map[int64]int
	streamCancels         map[int64]map[uint64]context.CancelFunc
	nextStreamID          uint64
	allowLoopbackForTests bool
}

func NewService(dbm *db.Manager) *Service {
	return &Service{
		db:            dbm,
		activeStreams: make(map[int64]int),
		streamCancels: make(map[int64]map[uint64]context.CancelFunc),
	}
}

// SetAllowLoopbackForTests permits loopback peer URLs in local unit/integration tests only.
func (s *Service) SetAllowLoopbackForTests(v bool) {
	s.allowLoopbackForTests = v
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func randomToken(prefix string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func verificationCodeFor(tokenHash string) string {
	upper := strings.ToUpper(tokenHash)
	if len(upper) < 8 {
		return "0000-0000"
	}
	return upper[:4] + "-" + upper[4:8]
}

func clampStreams(n int) int {
	if n <= 0 {
		return 2
	}
	if n > 8 {
		return 8
	}
	return n
}

func clampExpiresHours(h int) int {
	if h <= 0 {
		return 24
	}
	if h > 168 {
		return 168
	}
	return h
}

func sanitizeLabel(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if maxLen > 0 && len(s) > maxLen {
		var b strings.Builder
		b.Grow(maxLen)
		for _, r := range s {
			if b.Len()+len(string(r)) > maxLen {
				break
			}
			b.WriteRune(r)
		}
		s = b.String()
	}
	return s
}

func (s *Service) readSettingString(ctx context.Context, key string) (string, bool, error) {
	var raw string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		settingsNS, key,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(raw) == "" {
		return "", false, nil
	}
	var out string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return "", false, err
	}
	return out, true, nil
}

func (s *Service) getOrInitSetting(ctx context.Context, key string, genFn func() (string, error), sealedAAD string) (string, error) {
	if val, found, err := s.readSettingString(ctx, key); err != nil {
		return "", err
	} else if found && strings.TrimSpace(val) != "" {
		if sealedAAD != "" {
			return s.db.DecryptSecret(sealedAAD, val)
		}
		return val, nil
	}
	candidate, err := genFn()
	if err != nil {
		return "", err
	}
	toStore := candidate
	if sealedAAD != "" {
		toStore = s.db.EncryptSecret(sealedAAD, candidate)
	}
	raw, err := json.Marshal(toStore)
	if err != nil {
		return "", err
	}
	var winning string
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, ?)`,
			settingsNS, key, string(raw), nowRFC3339(),
		); err != nil {
			return err
		}
		var storedRaw string
		if err := tx.QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
			settingsNS, key,
		).Scan(&storedRaw); err != nil {
			return err
		}
		return json.Unmarshal([]byte(storedRaw), &winning)
	}); err != nil {
		return "", err
	}
	if sealedAAD != "" {
		return s.db.DecryptSecret(sealedAAD, winning)
	}
	return winning, nil
}

func (s *Service) writeSettingString(ctx context.Context, key, val string) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			settingsNS, key, string(raw), nowRFC3339(),
		)
		return err
	})
}

// GetOrCreateIdentity returns this server's stable peer UUID, friendly name, and saved public URL.
func (s *Service) GetOrCreateIdentity(ctx context.Context) (Identity, error) {
	sid, err := s.getOrInitSetting(ctx, "server_id", func() (string, error) {
		gen, err := randomHex(16)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("vbr-%s-%s-%s", gen[:8], gen[8:16], gen[16:24]), nil
	}, "")
	if err != nil {
		return Identity{}, err
	}
	name, _, err := s.readSettingString(ctx, "server_name")
	if err != nil {
		return Identity{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "My Vibarr Server"
	}
	pubURL, _, err := s.readSettingString(ctx, "public_url")
	if err != nil {
		return Identity{}, err
	}
	return Identity{
		ServerID:        sid,
		ServerName:      name,
		PublicURL:       strings.TrimSpace(pubURL),
		ProtocolVersion: ProtocolVersion,
	}, nil
}

// UpdateIdentity updates this server's display name and default reachable URL for Exchange Passes.
func (s *Service) UpdateIdentity(ctx context.Context, name, publicURL string) (Identity, error) {
	id, err := s.GetOrCreateIdentity(ctx)
	if err != nil {
		return Identity{}, err
	}
	if name != "" {
		cleanName := sanitizeLabel(name, 64)
		if cleanName == "" {
			return Identity{}, errors.New("server name cannot be empty")
		}
		if err := s.writeSettingString(ctx, "server_name", cleanName); err != nil {
			return Identity{}, err
		}
		id.ServerName = cleanName
	}
	if publicURL != "" {
		trimmed := strings.TrimSpace(publicURL)
		if trimmed == "-" {
			if err := s.writeSettingString(ctx, "public_url", ""); err != nil {
				return Identity{}, err
			}
			id.PublicURL = ""
		} else {
			u, err := validatePeerURLInternal(trimmed, true, s.allowLoopbackForTests)
			if err != nil {
				return Identity{}, err
			}
			cleanURL := u.String()
			if err := s.writeSettingString(ctx, "public_url", cleanURL); err != nil {
				return Identity{}, err
			}
			id.PublicURL = cleanURL
		}
	}
	return id, nil
}

func (s *Service) itemHMACKey(ctx context.Context) ([]byte, error) {
	raw, err := s.getOrInitSetting(ctx, "item_hmac_key", func() (string, error) {
		return randomHex(32)
	}, aadItemHMACKey)
	if err != nil {
		return nil, err
	}
	b, err := hex.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(b) < 16 {
		return []byte(raw), nil
	}
	return b, nil
}

// NewItemIDHasher loads the server's vault-protected HMAC key once and returns a fast pure hasher
// for mapping local relative paths to opaque 32-hex-char IDs across an entire library scan.
func (s *Service) NewItemIDHasher(ctx context.Context) (func(relPath string) string, error) {
	key, err := s.itemHMACKey(ctx)
	if err != nil {
		return nil, err
	}
	return func(relPath string) string {
		norm := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")), "/")
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("vibarr-exchange-item:v1:"))
		mac.Write([]byte(norm))
		sum := mac.Sum(nil)
		return hex.EncodeToString(sum[:16])
	}, nil
}

// ItemIDForRelPath produces a deterministic, opaque 32-hex-char identifier for a local relative media path
// so remote peers never receive raw host filesystem paths and cannot probe arbitrary files.
func (s *Service) ItemIDForRelPath(ctx context.Context, relPath string) (string, error) {
	h, err := s.NewItemIDHasher(ctx)
	if err != nil {
		return "", err
	}
	return h(relPath), nil
}

// CreatePass generates a single-use cryptographic Exchange Pass that another Vibarr owner can redeem.
func (s *Service) CreatePass(ctx context.Context, in CreatePassInput) (CreatedPass, error) {
	ident, err := s.GetOrCreateIdentity(ctx)
	if err != nil {
		return CreatedPass{}, err
	}
	serverName := sanitizeLabel(in.ServerName, 64)
	if serverName == "" {
		serverName = ident.ServerName
	} else if serverName != ident.ServerName {
		_ = s.writeSettingString(ctx, "server_name", serverName)
	}

	serverURL := strings.TrimSpace(in.ServerURL)
	if serverURL == "" {
		serverURL = ident.PublicURL
	}
	if serverURL == "" {
		return CreatedPass{}, errors.New("server_url is required so the other Vibarr server knows where to connect")
	}
	parsedURL, err := validatePeerURLInternal(serverURL, true, s.allowLoopbackForTests)
	if err != nil {
		return CreatedPass{}, err
	}
	cleanURL := parsedURL.String()
	if cleanURL != ident.PublicURL {
		_ = s.writeSettingString(ctx, "public_url", cleanURL)
	}

	shareMovies := true
	if in.ShareMovies != nil {
		shareMovies = *in.ShareMovies
	}
	shareTV := true
	if in.ShareTV != nil {
		shareTV = *in.ShareTV
	}
	if !shareMovies && !shareTV {
		return CreatedPass{}, errors.New("enable at least Movies or TV Shows to create an exchange pass")
	}
	maxStreams := clampStreams(in.MaxStreams)
	expiresHours := clampExpiresHours(in.ExpiresHours)
	expiresAt := time.Now().UTC().Add(time.Duration(expiresHours) * time.Hour).Format(time.RFC3339)
	createdAt := nowRFC3339()

	rawToken, err := randomToken(PassTokenPrefix)
	if err != nil {
		return CreatedPass{}, err
	}
	tokHash := hashToken(rawToken)
	verCode := verificationCodeFor(tokHash)
	label := sanitizeLabel(in.Label, 80)

	var passID int64
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var activeCount int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM exchange_passes WHERE used_at = '' AND revoked_at = '' AND expires_at > ?",
			createdAt,
		).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount >= maxActivePasses {
			return fmt.Errorf("maximum of %d active exchange passes reached; revoke unused passes first", maxActivePasses)
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_passes (
				token_hash, verification_code, label, server_name, server_url,
				share_movies, share_tv, allow_downloads, max_streams, expires_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			tokHash, verCode, label, serverName, cleanURL,
			boolToInt(shareMovies), boolToInt(shareTV), boolToInt(in.AllowDownloads), maxStreams, expiresAt, createdAt,
		)
		if err != nil {
			return err
		}
		passID, err = res.LastInsertId()
		return err
	}); err != nil {
		return CreatedPass{}, err
	}

	payload := PassPayload{
		V:              ProtocolVersion,
		ServerID:       ident.ServerID,
		ServerName:     serverName,
		URL:            cleanURL,
		Token:          rawToken,
		Code:           verCode,
		ExpiresAt:      expiresAt,
		ShareMovies:    shareMovies,
		ShareTV:        shareTV,
		AllowDownloads: in.AllowDownloads,
	}
	encoded, err := EncodePass(payload)
	if err != nil {
		return CreatedPass{}, err
	}
	return CreatedPass{
		Pass: Pass{
			ID:               passID,
			VerificationCode: verCode,
			Label:            label,
			ServerName:       serverName,
			ServerURL:        cleanURL,
			ShareMovies:      shareMovies,
			ShareTV:          shareTV,
			AllowDownloads:   in.AllowDownloads,
			MaxStreams:       maxStreams,
			ExpiresAt:        expiresAt,
			CreatedAt:        createdAt,
			Active:           true,
		},
		PassCode: encoded,
	}, nil
}

// EncodePass serializes a PassPayload into a compact, copyable vbrx1.<base64url> string.
func EncodePass(p PassPayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return PassPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodePass parses and validates a vbrx1.<base64url> exchange pass string.
func DecodePass(raw string) (PassPayload, error) {
	trimmed := strings.TrimSpace(raw)
	// Allow users to paste passes wrapped in whitespace/newlines from chat apps.
	trimmed = strings.Join(strings.Fields(trimmed), "")
	if !strings.HasPrefix(trimmed, PassPrefix) {
		return PassPayload{}, fmt.Errorf("%w: must start with %s", ErrInvalidPass, PassPrefix)
	}
	b64 := strings.TrimPrefix(trimmed, PassPrefix)
	if len(b64) == 0 || len(b64) > 4096 {
		return PassPayload{}, ErrInvalidPass
	}
	decoded, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil {
		return PassPayload{}, ErrInvalidPass
	}
	var p PassPayload
	if err := json.Unmarshal(decoded, &p); err != nil {
		return PassPayload{}, ErrInvalidPass
	}
	if p.V != ProtocolVersion || strings.TrimSpace(p.URL) == "" || !strings.HasPrefix(p.Token, PassTokenPrefix) || strings.TrimSpace(p.ServerID) == "" {
		return PassPayload{}, ErrInvalidPass
	}
	return p, nil
}

func (s *Service) ListPasses(ctx context.Context) ([]Pass, error) {
	now := nowRFC3339()
	rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT id, verification_code, label, server_name, server_url,
		       share_movies, share_tv, allow_downloads, max_streams, expires_at, used_at, revoked_at, created_at
		FROM exchange_passes
		ORDER BY (used_at = '' AND revoked_at = '' AND expires_at > ?) DESC, id DESC
		LIMIT 30`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Pass, 0)
	for rows.Next() {
		var p Pass
		var sm, st, ad int
		if err := rows.Scan(
			&p.ID, &p.VerificationCode, &p.Label, &p.ServerName, &p.ServerURL,
			&sm, &st, &ad, &p.MaxStreams, &p.ExpiresAt, &p.UsedAt, &p.RevokedAt, &p.CreatedAt,
		); err != nil {
			return nil, err
		}
		p.ShareMovies = sm != 0
		p.ShareTV = st != 0
		p.AllowDownloads = ad != 0
		p.Active = p.UsedAt == "" && p.RevokedAt == "" && p.ExpiresAt > now
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) RevokePass(ctx context.Context, id int64) error {
	now := nowRFC3339()
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE exchange_passes SET revoked_at = ? WHERE id = ? AND used_at = '' AND revoked_at = ''",
			now, id,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// RedeemPass runs on the HOST server when a remote Vibarr owner redeems a single-use Exchange Pass.
// It never dials the remote server synchronously (preventing blind SSRF); if the joiner offers a mutual
// exchange back, the offer is stored encrypted as pending for 1-click host owner approval.
func (s *Service) RedeemPass(ctx context.Context, req RedeemRequest) (RedeemResponse, error) {
	token := strings.TrimSpace(req.Token)
	if !strings.HasPrefix(token, PassTokenPrefix) || len(token) > 128 {
		return RedeemResponse{}, ErrInvalidPass
	}
	peerUUID := sanitizeLabel(req.PeerUUID, 80)
	peerName := sanitizeLabel(req.PeerName, 64)
	if peerUUID == "" || peerName == "" {
		return RedeemResponse{}, ErrInvalidPass
	}

	ident, err := s.GetOrCreateIdentity(ctx)
	if err != nil {
		return RedeemResponse{}, err
	}
	if peerUUID == ident.ServerID {
		return RedeemResponse{}, ErrSelfConnect
	}

	// Validate optional mutual offer syntax without making any outbound network call.
	mutualStatus := "none"
	pendingURL := ""
	pendingTokEnc := ""
	retTok := strings.TrimSpace(req.ReturnToken)
	if req.OfferMutual && strings.TrimSpace(req.ReturnURL) != "" && len(retTok) <= 128 && strings.HasPrefix(retTok, TokenPrefix) {
		u, uerr := validatePeerURLInternal(req.ReturnURL, true, s.allowLoopbackForTests)
		if uerr == nil {
			mutualStatus = "offered"
			pendingURL = u.String()
			pendingTokEnc = s.db.EncryptSecret(aadPendingMutual, retTok)
		}
	}

	tokHash := hashToken(token)
	now := nowRFC3339()

	issuedToken, err := randomToken(TokenPrefix)
	if err != nil {
		return RedeemResponse{}, err
	}
	issuedHash := hashToken(issuedToken)

	var resp RedeemResponse
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			passID         int64
			verCode        string
			serverName     string
			shareMovies    int
			shareTV        int
			allowDownloads int
			maxStreams     int
			expiresAt      string
			usedAt         string
			revokedAt      string
		)
		err := tx.QueryRowContext(ctx, `
			SELECT id, verification_code, server_name, share_movies, share_tv, allow_downloads, max_streams, expires_at, used_at, revoked_at
			FROM exchange_passes
			WHERE token_hash = ?`,
			tokHash,
		).Scan(&passID, &verCode, &serverName, &shareMovies, &shareTV, &allowDownloads, &maxStreams, &expiresAt, &usedAt, &revokedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalidPass
			}
			return err
		}
		if usedAt != "" || revokedAt != "" {
			return ErrPassUsed
		}
		if expiresAt <= now {
			return ErrPassExpired
		}

		// Check peer count cap if inserting a brand-new peer.
		var existingID int64
		var existingInbound, existingOutbound, existingSeen, existingStatus string
		var existingPaused int
		err = tx.QueryRowContext(ctx,
			"SELECT id, inbound_token_hash, outbound_token, last_seen_at, share_paused, last_status FROM exchange_peers WHERE peer_uuid = ?",
			peerUUID,
		).Scan(&existingID, &existingInbound, &existingOutbound, &existingSeen, &existingPaused, &existingStatus)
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
					direction, share_movies, share_tv, share_paused, allow_downloads, max_streams,
					inbound_token_hash, outbound_token, mutual_status, pending_mutual_url, pending_mutual_token,
					last_status, last_seen_at, created_at, updated_at
				) VALUES (?, ?, '', 0, ?, 'inbound', ?, ?, 0, ?, ?, ?, '', ?, ?, ?, 'online', '', ?, ?)`,
				peerUUID, peerName, verCode,
				shareMovies, shareTV, allowDownloads, maxStreams,
				issuedHash, mutualStatus, pendingURL, pendingTokEnc,
				now, now,
			)
			if err != nil {
				return err
			}
			existingID, _ = res.LastInsertId()
		} else if err != nil {
			return err
		} else if (strings.TrimSpace(existingInbound) == "" && existingStatus == "revoked") ||
			(strings.TrimSpace(existingOutbound) == "" &&
				(strings.TrimSpace(existingInbound) == "" || (existingSeen == "" && existingPaused == 0))) {
			// Disconnected, or never used because our answer to the first pass was lost: a fresh owner pass may re-pair it.
			// Whatever the old link could watch is gone on the other server, so its address and token are cleared too.
			if _, err := tx.ExecContext(ctx, `
				UPDATE exchange_peers
				SET name = ?, verification_code = ?, direction = 'inbound',
				    share_movies = ?, share_tv = ?, share_paused = 0, allow_downloads = ?, max_streams = ?,
				    inbound_token_hash = ?, mutual_status = ?, pending_mutual_url = ?, pending_mutual_token = ?,
				    base_url = '', outbound_token = '', remote_allow_downloads = 0,
				    last_status = 'online', last_seen_at = '', last_error = '', updated_at = ?
				WHERE id = ?`,
				peerName, verCode,
				shareMovies, shareTV, allowDownloads, maxStreams,
				issuedHash, mutualStatus, pendingURL, pendingTokEnc,
				now, existingID,
			); err != nil {
				return err
			}
		} else {
			// Refuse silent overwrite of an already-paired peer UUID so unverified callers cannot
			// reset permissions, unpause sharing, or rotate an existing peer's credentials.
			return ErrPeerAlreadyExists
		}

		if _, err := tx.ExecContext(ctx,
			"UPDATE exchange_passes SET used_at = ?, used_by_peer_id = ? WHERE id = ?",
			now, existingID, passID,
		); err != nil {
			return err
		}

		if serverName == "" {
			serverName = ident.ServerName
		}
		resp = RedeemResponse{
			ServerID:         ident.ServerID,
			ServerName:       serverName,
			VerificationCode: verCode,
			AccessToken:      issuedToken,
			ShareMovies:      shareMovies != 0,
			ShareTV:          shareTV != 0,
			AllowDownloads:   allowDownloads != 0,
			MaxStreams:       maxStreams,
			ProtocolVersion:  ProtocolVersion,
		}
		return nil
	}); err != nil {
		return RedeemResponse{}, err
	}

	return resp, nil
}

// AuthenticatePeer verifies an incoming X-Vibarr-Peer-Token / Bearer token in constant time.
func (s *Service) AuthenticatePeer(ctx context.Context, rawToken string) (Peer, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, TokenPrefix) || len(rawToken) > 128 {
		return Peer{}, ErrPeerUnauthorized
	}
	wantHash := hashToken(rawToken)
	row := s.db.ReadMain().QueryRowContext(ctx, `
		SELECT id, peer_uuid, name, base_url, allow_private_net, verification_code,
		       direction, share_movies, share_tv, share_paused, allow_downloads, remote_allow_downloads, max_streams,
		       inbound_token_hash, outbound_token, mutual_status, pending_mutual_url,
		       last_status, last_ping_ms, last_seen_at, last_error,
		       remote_movies_count, remote_tv_count, created_at, updated_at
		FROM exchange_peers
		WHERE inbound_token_hash = ?`,
		wantHash,
	)
	peer, storedHash, _, err := scanPeerRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Peer{}, ErrPeerUnauthorized
		}
		return Peer{}, err
	}
	if storedHash == "" || subtle.ConstantTimeCompare([]byte(storedHash), []byte(wantHash)) != 1 {
		return Peer{}, ErrPeerUnauthorized
	}
	if peer.LastSeenAt == "" {
		// RedeemPass may replace a link that was never used, so the first use has to be on record.
		now := nowRFC3339()
		if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				"UPDATE exchange_peers SET last_seen_at = ? WHERE inbound_token_hash = ? AND last_seen_at = ''",
				now, wantHash,
			)
			return err
		}); err != nil {
			return Peer{}, err
		}
		peer.LastSeenAt = now
	}
	return peer, nil
}

func (s *Service) ListPeers(ctx context.Context) ([]Peer, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT id, peer_uuid, name, base_url, allow_private_net, verification_code,
		       direction, share_movies, share_tv, share_paused, allow_downloads, remote_allow_downloads, max_streams,
		       inbound_token_hash, outbound_token, mutual_status, pending_mutual_url,
		       last_status, last_ping_ms, last_seen_at, last_error,
		       remote_movies_count, remote_tv_count, created_at, updated_at
		FROM exchange_peers
		ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Peer, 0)
	for rows.Next() {
		p, _, _, err := scanPeerRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) GetPeer(ctx context.Context, id int64) (Peer, error) {
	row := s.db.ReadMain().QueryRowContext(ctx, `
		SELECT id, peer_uuid, name, base_url, allow_private_net, verification_code,
		       direction, share_movies, share_tv, share_paused, allow_downloads, remote_allow_downloads, max_streams,
		       inbound_token_hash, outbound_token, mutual_status, pending_mutual_url,
		       last_status, last_ping_ms, last_seen_at, last_error,
		       remote_movies_count, remote_tv_count, created_at, updated_at
		FROM exchange_peers
		WHERE id = ?`, id)
	p, _, _, err := scanPeerRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, ErrPeerNotFound
	}
	return p, err
}

func (s *Service) UpdatePeer(ctx context.Context, id int64, in UpdatePeerInput) (Peer, error) {
	sets := make([]string, 0, 7)
	args := make([]any, 0, 8)
	if in.Name != nil {
		if n := sanitizeLabel(*in.Name, 64); n != "" {
			sets = append(sets, "name = ?")
			args = append(args, n)
		}
	}
	if in.ShareMovies != nil {
		sets = append(sets, "share_movies = ?")
		args = append(args, boolToInt(*in.ShareMovies))
	}
	if in.ShareTV != nil {
		sets = append(sets, "share_tv = ?")
		args = append(args, boolToInt(*in.ShareTV))
	}
	if in.SharePaused != nil {
		sets = append(sets, "share_paused = ?")
		args = append(args, boolToInt(*in.SharePaused))
	}
	if in.AllowDownloads != nil {
		sets = append(sets, "allow_downloads = ?")
		args = append(args, boolToInt(*in.AllowDownloads))
	}
	if in.MaxStreams != nil {
		sets = append(sets, "max_streams = ?")
		args = append(args, clampStreams(*in.MaxStreams))
	}
	if in.AllowPrivateNet != nil {
		sets = append(sets, "allow_private_net = ?")
		args = append(args, boolToInt(*in.AllowPrivateNet))
	}
	if len(sets) == 0 {
		return s.GetPeer(ctx, id)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, nowRFC3339(), id)

	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE exchange_peers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrPeerNotFound
		}
		return nil
	}); err != nil {
		return Peer{}, err
	}
	if (in.SharePaused != nil && *in.SharePaused) ||
		(in.ShareMovies != nil && !*in.ShareMovies) ||
		(in.ShareTV != nil && !*in.ShareTV) ||
		(in.AllowDownloads != nil && !*in.AllowDownloads) {
		s.CancelPeerStreams(id)
	}
	return s.GetPeer(ctx, id)
}

// MarkInboundDisconnected clears a peer's inbound access when that remote server disconnects gracefully.
// Inbound-only peers are deleted so the same server can re-pair cleanly with a fresh pass later;
// bidirectional peers retain their outbound watch credentials.
func (s *Service) MarkInboundDisconnected(ctx context.Context, peerID int64) error {
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var outTok string
		err := tx.QueryRowContext(ctx,
			"SELECT outbound_token FROM exchange_peers WHERE id = ?",
			peerID,
		).Scan(&outTok)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(outTok) == "" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM exchange_peers WHERE id = ?", peerID); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index")
			return err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE exchange_peers
			SET inbound_token_hash = '', direction = 'outbound', mutual_status = 'none',
			    last_status = 'revoked', updated_at = ?
			WHERE id = ?`,
			nowRFC3339(), peerID,
		)
		return err
	})
	// Cancel streams AFTER the DB write commits so no request that authenticated before the write
	// can stay alive after revocation.
	s.CancelPeerStreams(peerID)
	return err
}

func (s *Service) DeletePeer(ctx context.Context, id int64) error {
	// Capture outbound credentials before removing the peer row so we can notify the remote server
	// after inbound access has already been revoked in SQLite.
	outPeer, outTok, credErr := s.peerOutboundCreds(ctx, id)

	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM exchange_peers WHERE id = ?", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrPeerNotFound
		}
		// Keep persisted peer catalog totals synchronized in the same transaction after
		// ON DELETE CASCADE removes watch_peer_index rows.
		if _, cerr := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index"); cerr != nil {
			return cerr
		}
		return nil
	}); err != nil {
		return err
	}
	// Cancel all active streams AFTER the row is gone so a peer cannot open new streams while
	// stalling the disconnect notification.
	s.CancelPeerStreams(id)
	_ = s.deleteCachedCatalog(ctx, id)
	if credErr == nil {
		_ = s.notifyPeerDisconnectWithCreds(ctx, outPeer, outTok)
	}
	return nil
}

// AcquirePeerStreamSlot enforces per-peer concurrent stream limits.
func (s *Service) AcquirePeerStreamSlot(peerID int64, maxStreams int) (func(), bool) {
	_, release, ok := s.AcquirePeerStream(context.Background(), peerID, maxStreams)
	return release, ok
}

// AcquirePeerStream enforces per-peer concurrent stream limits and returns a child context
// that is cancelled immediately if the peer is paused, restricted, disconnected, or deleted.
func (s *Service) AcquirePeerStream(parent context.Context, peerID int64, maxStreams int) (context.Context, func(), bool) {
	limit := clampStreams(maxStreams)
	s.streamMu.Lock()
	if s.activeStreams[peerID] >= limit {
		s.streamMu.Unlock()
		return nil, nil, false
	}
	if parent == nil {
		parent = context.Background()
	}
	streamCtx, cancel := context.WithCancel(parent)
	s.activeStreams[peerID]++
	s.nextStreamID++
	sid := s.nextStreamID
	if s.streamCancels == nil {
		s.streamCancels = make(map[int64]map[uint64]context.CancelFunc)
	}
	if s.streamCancels[peerID] == nil {
		s.streamCancels[peerID] = make(map[uint64]context.CancelFunc)
	}
	s.streamCancels[peerID][sid] = cancel
	s.streamMu.Unlock()
	var once sync.Once
	return streamCtx, func() {
		once.Do(func() {
			cancel()
			s.streamMu.Lock()
			if m := s.streamCancels[peerID]; m != nil {
				delete(m, sid)
				if len(m) == 0 {
					delete(s.streamCancels, peerID)
				}
			}
			if s.activeStreams[peerID] > 1 {
				s.activeStreams[peerID]--
			} else {
				delete(s.activeStreams, peerID)
			}
			s.streamMu.Unlock()
		})
	}, true
}

// CancelPeerStreams immediately cancels all active inbound streams belonging to peerID.
func (s *Service) CancelPeerStreams(peerID int64) {
	s.streamMu.Lock()
	m := s.streamCancels[peerID]
	cancels := make([]context.CancelFunc, 0, len(m))
	for _, c := range m {
		cancels = append(cancels, c)
	}
	delete(s.streamCancels, peerID)
	s.streamMu.Unlock()
	for _, c := range cancels {
		c()
	}
}

// CancelAllPeerStreams immediately cancels the active inbound streams of every peer.
func (s *Service) CancelAllPeerStreams() {
	s.streamMu.Lock()
	ids := make([]int64, 0, len(s.streamCancels))
	for id := range s.streamCancels {
		ids = append(ids, id)
	}
	s.streamMu.Unlock()
	for _, id := range ids {
		s.CancelPeerStreams(id)
	}
}

type peerScanner interface {
	Scan(dest ...any) error
}

func scanPeerRow(row peerScanner) (Peer, string, string, error) {
	var (
		p           Peer
		allowPriv   int
		sm, st, sp  int
		ad, rad     int
		inboundHash string
		outboundEnc string
	)
	err := row.Scan(
		&p.ID, &p.PeerUUID, &p.Name, &p.BaseURL, &allowPriv, &p.VerificationCode,
		&p.Direction, &sm, &st, &sp, &ad, &rad, &p.MaxStreams,
		&inboundHash, &outboundEnc, &p.MutualStatus, &p.PendingMutualURL,
		&p.LastStatus, &p.LastPingMs, &p.LastSeenAt, &p.LastError,
		&p.RemoteMoviesCount, &p.RemoteTVCount, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return Peer{}, "", "", err
	}
	p.AllowPrivateNet = allowPriv != 0
	p.ShareMovies = sm != 0
	p.ShareTV = st != 0
	p.SharePaused = sp != 0
	p.AllowDownloads = ad != 0
	p.RemoteAllowDownloads = rad != 0
	p.CanWatchRemote = strings.TrimSpace(p.BaseURL) != "" && strings.TrimSpace(outboundEnc) != ""
	p.CanServePeer = strings.TrimSpace(inboundHash) != "" && !p.SharePaused && (p.ShareMovies || p.ShareTV)
	return p, inboundHash, outboundEnc, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
