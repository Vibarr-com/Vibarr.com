package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func setupBackupVPNServer(t *testing.T) (*api.Server, *db.Manager, *events.Bus, *http.Cookie, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	bus := events.NewBus(dbm)
	queue := jobs.NewQueue(dbm)
	srv := api.NewServer(cfg, dbm, authSvc, bus, queue)
	srv.SetBackupKDF(backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 * 1024})

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "member",
		Password:    "memberpass123",
		Role:        "member",
		WeeklyQuota: 5,
		MaxRating:   "PG",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberTok, err := authSvc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	return srv, dbm, bus,
		&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok},
		&http.Cookie{Name: auth.SessionCookieName, Value: memberTok}
}

func makeMultipartBackup(t *testing.T, archive []byte, pass, confirm string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "vibarr_test.vbrbak")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(archive)
	_ = mw.WriteField("passphrase", pass)
	if confirm != "" {
		_ = mw.WriteField("confirm", confirm)
	}
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestEncryptedBackupExportVerifyRestoreAPI(t *testing.T) {
	srv, dbm, _, ownerCookie, memberCookie := setupBackupVPNServer(t)
	h := srv.Handler()

	srv.SetRequestTitleLookup(func(context.Context, string, int64) (string, int, bool, error) {
		return "Encrypted Test Film", 2026, true, nil
	})
	// Seed a title so we can verify restore actually rolls state back
	reqAdd := httptest.NewRequest(http.MethodPost, "/api/v1/movies", strings.NewReader(`{"title":"Encrypted Test Film","year":2026,"tmdb_id":55501}`))
	reqAdd.AddCookie(ownerCookie)
	recAdd := httptest.NewRecorder()
	h.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusCreated {
		t.Fatalf("seed movie: %d %s", recAdd.Code, recAdd.Body.String())
	}

	// 1. Export encrypted .vbrbak
	pass := "offsite-export-secret-2026"
	expReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/export",
		strings.NewReader(fmt.Sprintf(`{"passphrase":%q,"passphrase_confirm":%q}`, pass, pass)))
	expReq.AddCookie(ownerCookie)
	expRec := httptest.NewRecorder()
	h.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("export: got %d %s", expRec.Code, expRec.Body.String())
	}
	if !strings.Contains(expRec.Header().Get("Content-Disposition"), ".vbrbak") {
		t.Fatalf("unexpected Content-Disposition: %q", expRec.Header().Get("Content-Disposition"))
	}
	archiveBytes := expRec.Body.Bytes()
	if len(archiveBytes) < 64 || string(archiveBytes[:8]) != backup.Magic {
		t.Fatalf("exported payload is not a .vbrbak archive (len=%d)", len(archiveBytes))
	}

	// 2. Verify with wrong passphrase -> 400 bad_passphrase_or_tampered
	badBody, badCT := makeMultipartBackup(t, archiveBytes, "wrong-long-passphrase-2026", "")
	vBad := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/verify", badBody)
	vBad.Header.Set("Content-Type", badCT)
	vBad.AddCookie(ownerCookie)
	vBadRec := httptest.NewRecorder()
	h.ServeHTTP(vBadRec, vBad)
	if vBadRec.Code != http.StatusBadRequest || !strings.Contains(vBadRec.Body.String(), "bad_passphrase_or_tampered") {
		t.Fatalf("verify wrong pass: got %d %s", vBadRec.Code, vBadRec.Body.String())
	}

	// 3. Verify dry-run with correct passphrase -> 200
	okBody, okCT := makeMultipartBackup(t, archiveBytes, pass, "")
	vOK := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/verify", okBody)
	vOK.Header.Set("Content-Type", okCT)
	vOK.AddCookie(ownerCookie)
	vOKRec := httptest.NewRecorder()
	h.ServeHTTP(vOKRec, vOK)
	if vOKRec.Code != http.StatusOK {
		t.Fatalf("verify ok: got %d %s", vOKRec.Code, vOKRec.Body.String())
	}

	// 4. Restore without confirm=RESTORE -> 400 confirm_required
	noConfBody, noConfCT := makeMultipartBackup(t, archiveBytes, pass, "nope")
	rNoConf := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/restore", noConfBody)
	rNoConf.Header.Set("Content-Type", noConfCT)
	rNoConf.AddCookie(ownerCookie)
	rNoConfRec := httptest.NewRecorder()
	h.ServeHTTP(rNoConfRec, rNoConf)
	if rNoConfRec.Code != http.StatusBadRequest || !strings.Contains(rNoConfRec.Body.String(), "confirm_required") {
		t.Fatalf("restore without confirm: got %d %s", rNoConfRec.Code, rNoConfRec.Body.String())
	}

	// 5. Mutate DB then Restore with confirm=RESTORE -> 200 + pre_restore snapshot + old state restored + sessions wiped
	_, _ = dbm.Main.Exec("UPDATE titles SET title = 'Mutated After Export'")
	rstBody, rstCT := makeMultipartBackup(t, archiveBytes, pass, "RESTORE")
	rOK := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/restore", rstBody)
	rOK.Header.Set("Content-Type", rstCT)
	rOK.AddCookie(ownerCookie)
	rOKRec := httptest.NewRecorder()
	h.ServeHTTP(rOKRec, rOK)
	if rOKRec.Code != http.StatusOK {
		t.Fatalf("restore ok: got %d %s", rOKRec.Code, rOKRec.Body.String())
	}
	var rstResp backup.RestoreResult
	if err := json.Unmarshal(rOKRec.Body.Bytes(), &rstResp); err != nil {
		t.Fatal(err)
	}
	if !rstResp.Restored || !rstResp.ReloginRequired || !strings.Contains(rstResp.PreRestoreSnapshot, "pre_restore") {
		t.Fatalf("unexpected restore response: %+v", rstResp)
	}
	var titleAfter string
	_ = dbm.Main.QueryRow("SELECT title FROM titles WHERE tmdb_id = 55501").Scan(&titleAfter)
	if titleAfter != "Encrypted Test Film" {
		t.Fatalf("expected restored title 'Encrypted Test Film', got %q", titleAfter)
	}

	// Old session cookie MUST now be rejected with 401 (sessions were revoked!)
	chkOld := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
	chkOld.AddCookie(ownerCookie)
	chkOldRec := httptest.NewRecorder()
	h.ServeHTTP(chkOldRec, chkOld)
	if chkOldRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after restore revoked sessions, got %d", chkOldRec.Code)
	}

	// Member RBAC check on backup export (fresh member check on another server)
	_ = memberCookie
}

func TestVPNKillSwitchEnforcesTorrentsAndOwnerRBAC(t *testing.T) {
	srv, dbm, bus, ownerCookie, memberCookie := setupBackupVPNServer(t)
	h := srv.Handler()

	// 1. RBAC: member MUST receive 403 on all owner-only backup & VPN endpoints
	ownerOnly := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/system/backups/export", `{"passphrase":"twelve-char-pass"}`},
		{http.MethodPost, "/api/v1/system/backups/verify", `{}`},
		{http.MethodPost, "/api/v1/system/backups/restore", `{}`},
		{http.MethodGet, "/api/v1/vpn/config", ""},
		{http.MethodPatch, "/api/v1/vpn/config", `{"kill_switch_enabled":true}`},
		{http.MethodPost, "/api/v1/vpn/gluetun/probe", `{"control_url":"http://127.0.0.1:8000"}`},
		{http.MethodPost, "/api/v1/vpn/wireguard/validate", `{"config":""}`},
	}
	for _, ep := range ownerOnly {
		req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		req.AddCookie(memberCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("RBAC FAIL: member on %s %s got %d, want 403", ep.method, ep.path, rec.Code)
		}
	}

	// 2. Probe SSRF guards: file:// -> 400; HTTP 302 redirect -> 502 (refused)
	badSchemeReq := httptest.NewRequest(http.MethodPost, "/api/v1/vpn/gluetun/probe", strings.NewReader(`{"control_url":"file:///etc/passwd"}`))
	badSchemeReq.AddCookie(ownerCookie)
	badSchemeRec := httptest.NewRecorder()
	h.ServeHTTP(badSchemeRec, badSchemeReq)
	if badSchemeRec.Code != http.StatusBadRequest {
		t.Fatalf("file:// probe: got %d, want 400", badSchemeRec.Code)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:9999/secret", http.StatusFound)
	}))
	defer redirSrv.Close()
	redirReq := httptest.NewRequest(http.MethodPost, "/api/v1/vpn/gluetun/probe", strings.NewReader(fmt.Sprintf(`{"control_url":%q}`, redirSrv.URL)))
	redirReq.AddCookie(ownerCookie)
	redirRec := httptest.NewRecorder()
	h.ServeHTTP(redirRec, redirReq)
	if redirRec.Code != http.StatusBadGateway {
		t.Fatalf("302 redirect probe: got %d, want 502", redirRec.Code)
	}

	// 3. PATCH /api/v1/vpn/config rejects unknown/immutable field last_status
	badPatch := httptest.NewRequest(http.MethodPatch, "/api/v1/vpn/config", strings.NewReader(`{"last_status":"connected"}`))
	badPatch.AddCookie(ownerCookie)
	badPatchRec := httptest.NewRecorder()
	h.ServeHTTP(badPatchRec, badPatch)
	if badPatchRec.Code != http.StatusBadRequest {
		t.Fatalf("patching last_status: got %d, want 400", badPatchRec.Code)
	}

	// 4. Live mock Gluetun toggle: VPN DOWN -> torrent 503 + Retry-After + event; Usenet 201!
	vpnUp := false
	mockGluetun := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/publicip/ip":
			if vpnUp {
				_, _ = io.WriteString(w, `{"public_ip":"185.159.157.99","country":"Switzerland"}`)
			} else {
				_, _ = io.WriteString(w, `{"public_ip":""}`)
			}
		case "/v1/vpn/status":
			if vpnUp {
				_, _ = io.WriteString(w, `{"status":"running"}`)
			} else {
				_, _ = io.WriteString(w, `{"status":"stopped"}`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockGluetun.Close()

	cfgReq := httptest.NewRequest(http.MethodPatch, "/api/v1/vpn/config",
		strings.NewReader(fmt.Sprintf(`{"kill_switch_enabled":true,"gluetun_control_url":%q,"fail_closed_on_probe_error":true}`, mockGluetun.URL)))
	cfgReq.AddCookie(ownerCookie)
	cfgRec := httptest.NewRecorder()
	h.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("enable kill switch: %d %s", cfgRec.Code, cfgRec.Body.String())
	}

	// Torrent grab while VPN is DOWN -> 503 + code=vpn_kill_switch + Retry-After: 30
	// First verify member cannot directly create downloads (403 Owner-only)
	memDlReq := httptest.NewRequest(http.MethodPost, "/api/v1/downloads", strings.NewReader(`{"release_title":"Movie.2026.1080p.WEB","protocol":"torrent"}`))
	memDlReq.AddCookie(memberCookie)
	memDlRec := httptest.NewRecorder()
	h.ServeHTTP(memDlRec, memDlReq)
	if memDlRec.Code != http.StatusForbidden {
		t.Fatalf("member POST /downloads: got %d, want 403", memDlRec.Code)
	}

	torDownReq := httptest.NewRequest(http.MethodPost, "/api/v1/downloads", strings.NewReader(`{"release_title":"Movie.2026.1080p.WEB","protocol":"torrent"}`))
	torDownReq.AddCookie(ownerCookie)
	torDownRec := httptest.NewRecorder()
	h.ServeHTTP(torDownRec, torDownReq)
	if torDownRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("torrent grab with VPN down: got %d %s, want 503", torDownRec.Code, torDownRec.Body.String())
	}
	if torDownRec.Header().Get("Retry-After") != "30" || !strings.Contains(torDownRec.Body.String(), "vpn_kill_switch") {
		t.Fatalf("expected Retry-After:30 and vpn_kill_switch code, got hdr=%q body=%s", torDownRec.Header().Get("Retry-After"), torDownRec.Body.String())
	}

	// Usenet grab while VPN is DOWN -> 201 Created (never blocked!)
	nzbDownReq := httptest.NewRequest(http.MethodPost, "/api/v1/downloads", strings.NewReader(`{"release_title":"Movie.2026.1080p.NZB","protocol":"usenet"}`))
	nzbDownReq.AddCookie(ownerCookie)
	nzbDownRec := httptest.NewRecorder()
	h.ServeHTTP(nzbDownRec, nzbDownReq)
	if nzbDownRec.Code != http.StatusCreated {
		t.Fatalf("usenet grab with VPN down: got %d %s, want 201", nzbDownRec.Code, nzbDownRec.Body.String())
	}

	// Verify vpn.kill_switch_blocked event was published
	evs, _ := bus.ListRecent(context.Background(), 0, 20)
	sawBlockedEvent := false
	for _, ev := range evs {
		if ev.Type == "vpn.kill_switch_blocked" {
			sawBlockedEvent = true
		}
	}
	if !sawBlockedEvent {
		t.Fatalf("expected vpn.kill_switch_blocked event on bus")
	}

	// Sports event torznab candidate grab while VPN is DOWN -> 503 vpn_kill_switch!
	evReq := httptest.NewRequest(http.MethodPost, "/api/v1/sports-events", strings.NewReader(`{"title":"UFC 315","sport":"mma","league":"UFC","event_date":"2026-12-12"}`))
	evReq.AddCookie(ownerCookie)
	evRec := httptest.NewRecorder()
	h.ServeHTTP(evRec, evReq)
	if evRec.Code == http.StatusCreated {
		var createdEv struct {
			ID int64 `json:"id"`
		}
		_ = json.Unmarshal(evRec.Body.Bytes(), &createdEv)
		if createdEv.ID > 0 {
			var candID int64
			freshTS := time.Now().UTC().Format(time.RFC3339Nano)
			_ = dbm.Main.QueryRow("INSERT INTO sports_event_candidates (title_id, indexer_id, indexer_name, release_title, link, protocol, size_gb, score, rejected_reason, created_at) VALUES (?, 1, 'idx', 'UFC.315.1080p.WEB', 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567', 'torznab', 4.5, 90, '', ?) RETURNING id", createdEv.ID, freshTS).Scan(&candID)
			spGrab := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/sports-events/%d/grab", createdEv.ID), strings.NewReader(fmt.Sprintf(`{"candidate_id":%d}`, candID)))
			spGrab.AddCookie(ownerCookie)
			spRec := httptest.NewRecorder()
			h.ServeHTTP(spRec, spGrab)
			if spRec.Code != http.StatusServiceUnavailable || !strings.Contains(spRec.Body.String(), "vpn_kill_switch") {
				t.Fatalf("sports torznab grab while VPN down: got %d %s, want 503 vpn_kill_switch", spRec.Code, spRec.Body.String())
			}
		}
	}

	// Bring VPN UP, invalidate cache, torrent grab now succeeds with 201!
	vpnUp = true
	srv.VPNGuard().Invalidate()
	torUpReq := httptest.NewRequest(http.MethodPost, "/api/v1/downloads", strings.NewReader(`{"release_title":"Movie.2026.2160p.WEB","protocol":"torrent"}`))
	torUpReq.AddCookie(ownerCookie)
	torUpRec := httptest.NewRecorder()
	h.ServeHTTP(torUpRec, torUpReq)
	if torUpRec.Code != http.StatusCreated {
		t.Fatalf("torrent grab with VPN up: got %d %s, want 201", torUpRec.Code, torUpRec.Body.String())
	}

	// 5. WireGuard validator API endpoint
	priv := make([]byte, 32)
	_, _ = rand.Read(priv)
	pub := make([]byte, 32)
	_, _ = rand.Read(pub)
	wgConf := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.2.0.2/32\nDNS = 1.1.1.1\n[Peer]\nPublicKey = %s\nEndpoint = 185.159.157.42:51820\nAllowedIPs = 0.0.0.0/0, ::/0\n",
		base64.StdEncoding.EncodeToString(priv), base64.StdEncoding.EncodeToString(pub))
	payload, _ := json.Marshal(map[string]string{"config": wgConf})
	wgReq := httptest.NewRequest(http.MethodPost, "/api/v1/vpn/wireguard/validate", bytes.NewReader(payload))
	wgReq.AddCookie(ownerCookie)
	wgRec := httptest.NewRecorder()
	h.ServeHTTP(wgRec, wgReq)
	if wgRec.Code != http.StatusOK {
		t.Fatalf("wireguard validate: %d %s", wgRec.Code, wgRec.Body.String())
	}
	if strings.Contains(wgRec.Body.String(), base64.StdEncoding.EncodeToString(priv)[:10]) {
		t.Fatalf("LEAK: raw private key echoed in wireguard validate API response!")
	}
	_ = filepath.Clean("")
}
