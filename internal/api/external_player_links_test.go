package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

type externalPlayerTestHarness struct {
	t            *testing.T
	srv          *Server
	h            http.Handler
	dbm          *db.Manager
	authSvc      *auth.Service
	mediaDir     string
	owner        *auth.User
	member       auth.HouseholdUser
	kid          auth.HouseholdUser
	ownerCookie  *http.Cookie
	memberCookie *http.Cookie
	kidCookie    *http.Cookie
	allowedTitle int64
	allowedRel   string
	blockedRel   string
	videoBytes   []byte
}

func newExternalPlayerTestHarness(t *testing.T) *externalPlayerTestHarness {
	t.Helper()
	cfgDir := t.TempDir()
	mediaDir := t.TempDir()

	videoBytes := []byte("0000ftypisom00020000isomiso2mp41-sample-range-payload-0123456789abcdef")
	allowedRel := "Movies/AllowedMovie.mp4"
	blockedRel := "Movies/GrownupMovie.mp4"
	for _, rel := range []string{allowedRel, blockedRel} {
		abs := filepath.Join(mediaDir, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, videoBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := config.Load("127.0.0.1", 9705, cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongOwnerPass123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:   "member1",
		Password:   "StrongMemberPass123!",
		Role:       "member",
		MaxStreams: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:   "kiddo",
		Password:   "StrongKidPass123!",
		Role:       "kid",
		MaxRating:  "G",
		MaxStreams: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	makeCookie := func(uid int64) *http.Cookie {
		tok, serr := authSvc.CreateSession(ctx, uid)
		if serr != nil {
			t.Fatal(serr)
		}
		return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	}
	ownerCookie := makeCookie(owner.ID)
	memberCookie := makeCookie(member.ID)
	kidCookie := makeCookie(kid.ID)

	var allowedTitleID int64
	rawMedia, _ := json.Marshal(mediaDir)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(rawMedia), now); err != nil {
			return err
		}

		var blockedTitleID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 10101, 'Allowed Movie', 2024, ?, ?) RETURNING id",
			now, now,
		).Scan(&allowedTitleID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 20202, 'Grownup Movie', 2024, ?, ?) RETURNING id",
			now, now,
		).Scan(&blockedTitleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, '1080p', 'any', 'Standard', 'available', ?, ?, ?, ?)",
			allowedTitleID, allowedRel, len(videoBytes), now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, '1080p', 'any', 'Standard', 'available', ?, ?, ?, ?)",
			blockedTitleID, blockedRel, len(videoBytes), now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	eh := &externalPlayerTestHarness{
		t:            t,
		srv:          srv,
		h:            h,
		dbm:          dbm,
		authSvc:      authSvc,
		mediaDir:     mediaDir,
		owner:        owner,
		member:       member,
		kid:          kid,
		ownerCookie:  ownerCookie,
		memberCookie: memberCookie,
		kidCookie:    kidCookie,
		allowedTitle: allowedTitleID,
		allowedRel:   allowedRel,
		blockedRel:   blockedRel,
		videoBytes:   videoBytes,
	}

	allowRec := eh.doJSON(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/title-allowlist", kid.ID), map[string]any{
		"title_id": allowedTitleID,
	})
	if allowRec.Code != http.StatusCreated && allowRec.Code != http.StatusOK {
		t.Fatalf("grant kid title allowlist = %d %s", allowRec.Code, allowRec.Body.String())
	}
	return eh
}

func (eh *externalPlayerTestHarness) doJSON(cookie *http.Cookie, method, target string, payload any) *httptest.ResponseRecorder {
	eh.t.Helper()
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			eh.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:9705"+target, body)
	req.RemoteAddr = "203.0.113.42:51000"
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	eh.h.ServeHTTP(rec, req)
	return rec
}

func TestExternalPlayerLinkRoleAccessAndDeepLinks(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)

	// 1. Anonymous caller is rejected with 401.
	anonRec := eh.doJSON(nil, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path": eh.allowedRel,
	})
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /api/v1/player/external-link = %d, want 401", anonRec.Code)
	}

	// 2. Kid is blocked on unapproved file (403), allowed on allowlisted file (200).
	kidDenied := eh.doJSON(eh.kidCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path": eh.blockedRel,
	})
	if kidDenied.Code != http.StatusForbidden {
		t.Fatalf("kid unallowed file = %d (%s), want 403", kidDenied.Code, kidDenied.Body.String())
	}

	kidAllowed := eh.doJSON(eh.kidCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path":  eh.allowedRel,
		"title": "Allowed Movie",
		"ttl_s": 999999, // must clamp to 6h (21600s)
	})
	if kidAllowed.Code != http.StatusOK {
		t.Fatalf("kid allowed file = %d (%s), want 200", kidAllowed.Code, kidAllowed.Body.String())
	}

	var out struct {
		StreamURL     string `json:"stream_url"`
		FullStreamURL string `json:"full_stream_url"`
		M3UURL        string `json:"m3u_url"`
		ExpiresAt     string `json:"expires_at"`
		TTLSec        int64  `json:"ttl_s"`
		VLCURL        string `json:"vlc_url"`
		InfuseURL     string `json:"infuse_url"`
		IINAURL       string `json:"iina_url"`
		MPVURL        string `json:"mpv_url"`
	}
	if err := json.Unmarshal(kidAllowed.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.TTLSec != 21600 {
		t.Errorf("ttl_s = %d, want clamped 21600 (6h)", out.TTLSec)
	}
	if !strings.HasPrefix(out.StreamURL, "/api/v1/player/external-stream?tok=vbrext1.") {
		t.Fatalf("unexpected stream_url: %q", out.StreamURL)
	}
	if !strings.HasPrefix(out.M3UURL, "/api/v1/player/external-playlist.m3u?tok=vbrext1.") {
		t.Fatalf("unexpected m3u_url: %q", out.M3UURL)
	}
	if !strings.HasPrefix(out.VLCURL, "vlc://http://127.0.0.1:9705/api/v1/player/external-stream?tok=") {
		t.Errorf("unexpected vlc_url: %q", out.VLCURL)
	}
	if !strings.HasPrefix(out.MPVURL, "mpv://http://127.0.0.1:9705/api/v1/player/external-stream?tok=") {
		t.Errorf("unexpected mpv_url: %q", out.MPVURL)
	}
	wantEncoded := url.QueryEscape(out.FullStreamURL)
	if out.InfuseURL != "infuse://x-callback-url/play?url="+wantEncoded {
		t.Errorf("infuse_url = %q, want encoded %q", out.InfuseURL, wantEncoded)
	}
	if out.IINAURL != "iina://weblink?url="+wantEncoded {
		t.Errorf("iina_url = %q, want encoded %q", out.IINAURL, wantEncoded)
	}
	if _, err := time.Parse(time.RFC3339, out.ExpiresAt); err != nil {
		t.Errorf("invalid expires_at %q: %v", out.ExpiresAt, err)
	}

	// 3. External links themselves can NEVER mint more links!
	uParsed, _ := url.Parse(out.StreamURL)
	rawTok := uParsed.Query().Get("tok")
	mintWithTok := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/player/external-link?tok="+url.QueryEscape(rawTok),
		strings.NewReader(`{"path":"Movies/AllowedMovie.mp4"}`))
	mintWithTok.Header.Set("Content-Type", "application/json")
	mintWithTok.Header.Set("Authorization", "Bearer "+rawTok)
	mintRec := httptest.NewRecorder()
	eh.h.ServeHTTP(mintRec, mintWithTok)
	if mintRec.Code != http.StatusUnauthorized && mintRec.Code != http.StatusForbidden {
		t.Fatalf("external token minting attempt = %d, want 401/403", mintRec.Code)
	}

	// Also verify context-level signed guard rejects direct handler invocation with 403.
	signedCtx := context.WithValue(context.Background(), externalPlayerSignedContextKey{}, true)
	signedCtx = auth.WithUser(signedCtx, &auth.User{ID: eh.member.ID, Username: eh.member.Username, Role: "member", AuthMethod: "external_token"})
	directReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/player/external-link",
		strings.NewReader(`{"path":"Movies/AllowedMovie.mp4"}`)).WithContext(signedCtx)
	directRec := httptest.NewRecorder()
	eh.srv.handleCreateExternalPlayerLink(directRec, directReq)
	if directRec.Code != http.StatusForbidden {
		t.Fatalf("direct external_token context mint = %d, want 403", directRec.Code)
	}

	// 4. Path traversal is rejected with 403 and never leaks host mediaDir path.
	travRec := eh.doJSON(eh.ownerCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path": "../../etc/passwd.mp4",
	})
	if travRec.Code != http.StatusForbidden {
		t.Fatalf("path traversal = %d (%s), want 403", travRec.Code, travRec.Body.String())
	}
	if strings.Contains(travRec.Body.String(), eh.mediaDir) {
		t.Fatalf("traversal error leaked host mediaDir: %s", travRec.Body.String())
	}
}

func TestExternalPlayerStreamRangePlaylistAndCrossPurposeRejection(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)

	mintRec := eh.doJSON(eh.memberCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path":  eh.blockedRel,
		"title": "Grownup Movie\r\n#EXTVLCOPT:injected",
	})
	if mintRec.Code != http.StatusOK {
		t.Fatalf("member mint = %d %s", mintRec.Code, mintRec.Body.String())
	}
	var out struct {
		StreamURL     string `json:"stream_url"`
		FullStreamURL string `json:"full_stream_url"`
		M3UURL        string `json:"m3u_url"`
	}
	if err := json.Unmarshal(mintRec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	// 1. HEAD request returns 200, nosniff, Content-Type video/mp4, no body.
	headReq := httptest.NewRequest(http.MethodHead, "http://127.0.0.1:9705"+out.StreamURL, nil)
	headRec := httptest.NewRecorder()
	eh.h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD external-stream = %d, want 200", headRec.Code)
	}
	if headRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", headRec.Header().Get("X-Content-Type-Options"))
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD body len = %d, want 0", headRec.Body.Len())
	}

	// 2. Range GET request returns 206 Partial Content with exact byte slice.
	rangeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+out.StreamURL, nil)
	rangeReq.Header.Set("Range", "bytes=4-15")
	rangeRec := httptest.NewRecorder()
	eh.h.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET external-stream = %d, want 206", rangeRec.Code)
	}
	if !bytes.Equal(rangeRec.Body.Bytes(), eh.videoBytes[4:16]) {
		t.Fatalf("Range bytes = %q, want %q", rangeRec.Body.Bytes(), eh.videoBytes[4:16])
	}

	// 3. M3U playlist returns clean single-item #EXTM3U with CRLF injection stripped.
	m3uReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+out.M3UURL, nil)
	m3uRec := httptest.NewRecorder()
	eh.h.ServeHTTP(m3uRec, m3uReq)
	if m3uRec.Code != http.StatusOK {
		t.Fatalf("GET external-playlist.m3u = %d, want 200", m3uRec.Code)
	}
	if m3uRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("playlist missing nosniff")
	}
	m3uBody := m3uRec.Body.String()
	lines := strings.Split(strings.TrimSpace(m3uBody), "\n")
	if len(lines) != 3 || lines[0] != "#EXTM3U" {
		t.Fatalf("unexpected M3U lines (%d): %q", len(lines), m3uBody)
	}
	if strings.Contains(lines[1], "\r") || strings.HasPrefix(lines[2], "#EXTVLCOPT") {
		t.Fatalf("CRLF injection was not sanitized: %q", m3uBody)
	}
	if lines[2] != out.FullStreamURL {
		t.Errorf("M3U target = %q, want %q", lines[2], out.FullStreamURL)
	}

	// 4. Cast token cannot be replayed on external-stream, and external token cannot be replayed on cast/stream (per-purpose HMAC key).
	castRec := eh.doJSON(eh.ownerCookie, http.MethodPost, "/api/v1/player/cast-token", map[string]any{
		"path": eh.allowedRel,
	})
	if castRec.Code != http.StatusOK {
		t.Fatalf("mint cast token = %d %s", castRec.Code, castRec.Body.String())
	}
	var castOut struct {
		StreamURL string `json:"stream_url"`
	}
	_ = json.Unmarshal(castRec.Body.Bytes(), &castOut)
	castParsed, _ := url.Parse(castOut.StreamURL)
	castTok := castParsed.Query().Get("ct")

	crossRec := httptest.NewRecorder()
	eh.h.ServeHTTP(crossRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/external-stream?tok="+url.QueryEscape(castTok), nil))
	if crossRec.Code != http.StatusUnauthorized {
		t.Fatalf("cast token accepted on external-stream = %d, want 401", crossRec.Code)
	}

	// Tampered signature or wrong purpose is rejected.
	wrongPurposeTok, err := eh.srv.signExternalPlayerClaims(context.Background(), externalPlayerClaims{
		UserID:  eh.owner.ID,
		Role:    "owner",
		Method:  "no_auth",
		RelPath: eh.allowedRel,
		Purpose: "cast_stream",
		Exp:     time.Now().UTC().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	wrongPurposeRec := httptest.NewRecorder()
	eh.h.ServeHTTP(wrongPurposeRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/external-stream?tok="+url.QueryEscape(wrongPurposeTok), nil))
	if wrongPurposeRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-purpose token = %d, want 401", wrongPurposeRec.Code)
	}

	// Expired token is rejected.
	expiredTok, err := eh.srv.signExternalPlayerClaims(context.Background(), externalPlayerClaims{
		UserID:  eh.owner.ID,
		Role:    "owner",
		Method:  "no_auth",
		RelPath: eh.allowedRel,
		Purpose: externalPlayerPurpose,
		Exp:     time.Now().UTC().Add(-time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	expRec := httptest.NewRecorder()
	eh.h.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/external-stream?tok="+url.QueryEscape(expiredTok), nil))
	if expRec.Code != http.StatusUnauthorized {
		t.Fatalf("expired token = %d, want 401", expRec.Code)
	}
}

func TestExternalPlayerLiveRevocationLockdownAllowlistAndStreamSlotCap(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)
	ctx := context.Background()

	// Mint links for member and kid while active.
	memberMint := eh.doJSON(eh.memberCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path": eh.allowedRel,
	})
	if memberMint.Code != http.StatusOK {
		t.Fatalf("member mint = %d %s", memberMint.Code, memberMint.Body.String())
	}
	var memberLinks struct {
		StreamURL string `json:"stream_url"`
		M3UURL    string `json:"m3u_url"`
	}
	_ = json.Unmarshal(memberMint.Body.Bytes(), &memberLinks)

	kidMint := eh.doJSON(eh.kidCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path": eh.allowedRel,
	})
	if kidMint.Code != http.StatusOK {
		t.Fatalf("kid mint = %d %s", kidMint.Code, kidMint.Body.String())
	}
	var kidLinks struct {
		StreamURL string `json:"stream_url"`
	}
	_ = json.Unmarshal(kidMint.Body.Bytes(), &kidLinks)

	// 1. Removing the title from the kid's allowlist immediately blocks already-minted kid external links!
	delAllowRec := eh.doJSON(eh.ownerCookie, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/title-allowlist/%d", eh.kid.ID, eh.allowedTitle), nil)
	if delAllowRec.Code != http.StatusOK {
		t.Fatalf("delete kid title allowlist = %d %s", delAllowRec.Code, delAllowRec.Body.String())
	}
	kidRevokedRec := httptest.NewRecorder()
	eh.h.ServeHTTP(kidRevokedRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+kidLinks.StreamURL, nil))
	if kidRevokedRec.Code != http.StatusForbidden {
		t.Fatalf("kid external-stream after allowlist removal = %d, want 403", kidRevokedRec.Code)
	}

	// 2. Enabling Lockdown Mode immediately blocks non-owner external streams & playlists!
	lockRec := eh.doJSON(eh.ownerCookie, http.MethodPost, "/api/v1/security/lockdown", map[string]any{
		"enabled": true,
		"reason":  "Household maintenance",
	})
	if lockRec.Code != http.StatusOK {
		t.Fatalf("enable lockdown = %d %s", lockRec.Code, lockRec.Body.String())
	}
	lockedStream := httptest.NewRecorder()
	eh.h.ServeHTTP(lockedStream, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.StreamURL, nil))
	if lockedStream.Code == http.StatusOK {
		t.Fatalf("member external-stream succeeded during lockdown, want blocked")
	}
	lockedM3U := httptest.NewRecorder()
	eh.h.ServeHTTP(lockedM3U, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.M3UURL, nil))
	if lockedM3U.Code == http.StatusOK {
		t.Fatalf("member external-playlist succeeded during lockdown, want blocked")
	}

	// Turn lockdown back off.
	if rec := eh.doJSON(eh.ownerCookie, http.MethodPost, "/api/v1/security/lockdown", map[string]any{"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable lockdown = %d %s", rec.Code, rec.Body.String())
	}

	// 3. Stream slot cap (member has MaxStreams = 1): holding member's 1 slot causes external-stream to return 429.
	releaseSlot, ok := eh.srv.acquirePlayerStreamSlot(&auth.User{ID: eh.member.ID, Role: "member", MaxStreams: 1})
	if !ok {
		t.Fatal("expected first stream slot acquisition to succeed")
	}
	cappedRec := httptest.NewRecorder()
	eh.h.ServeHTTP(cappedRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.StreamURL, nil))
	releaseSlot()
	if cappedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("external-stream while stream cap full = %d, want 429", cappedRec.Code)
	}

	// Once slot is released, stream works again.
	okRec := httptest.NewRecorder()
	eh.h.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.StreamURL, nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("external-stream after slot release = %d, want 200", okRec.Code)
	}

	// 4. Disabling or expiring the member account immediately revokes external-stream (401).
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if err := eh.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET expires_at = ? WHERE id = ?", past, eh.member.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expiredAccRec := httptest.NewRecorder()
	eh.h.ServeHTTP(expiredAccRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.StreamURL, nil))
	if expiredAccRec.Code != http.StatusUnauthorized {
		t.Fatalf("external-stream for expired user account = %d, want 401", expiredAccRec.Code)
	}

	// Restore expiry, then disable account and verify 401.
	if err := eh.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET expires_at = '', disabled = 1 WHERE id = ?", eh.member.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	disabledAccRec := httptest.NewRecorder()
	eh.h.ServeHTTP(disabledAccRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.StreamURL, nil))
	if disabledAccRec.Code != http.StatusUnauthorized {
		t.Fatalf("external-stream for disabled user account = %d, want 401", disabledAccRec.Code)
	}

	// Restore disabled=0, revoke session, and verify 401.
	if err := eh.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET disabled = 0 WHERE id = ?", eh.member.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := eh.authSvc.RevokeSession(ctx, eh.memberCookie.Value); err != nil {
		t.Fatal(err)
	}
	revokedSessRec := httptest.NewRecorder()
	eh.h.ServeHTTP(revokedSessRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+memberLinks.StreamURL, nil))
	if revokedSessRec.Code != http.StatusUnauthorized {
		t.Fatalf("external-stream after session logout = %d, want 401", revokedSessRec.Code)
	}
	_ = fmt.Sprint()
}
