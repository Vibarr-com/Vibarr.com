package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestMaintenanceGateNeverLetsAWriteSpanASwap(t *testing.T) {
	g := &MaintenanceGate{DrainTimeout: 5 * time.Second}
	var mu sync.Mutex
	generation := 0
	var committed, rejected, spanned atomic.Int64

	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		start := generation
		mu.Unlock()
		time.Sleep(time.Duration(rand.IntN(300)) * time.Microsecond)
		mu.Lock()
		if generation != start {
			spanned.Add(1)
		}
		committed.Add(1)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			methods := []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete, http.MethodGet}
			for {
				select {
				case <-stop:
					return
				default:
				}
				m := methods[i%len(methods)]
				path := "/api/v1/anything"
				if m == http.MethodGet {
					path = "/api/v1/health"
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(m, path, nil))
				switch {
				case m == http.MethodGet && rec.Code != http.StatusOK:
					t.Errorf("health reads must never be blocked, got %d", rec.Code)
				case rec.Code == http.StatusServiceUnavailable:
					if rec.Header().Get("Retry-After") != "5" {
						t.Errorf("503 without Retry-After: 5")
					}
					rejected.Add(1)
				}
			}
		}(i)
	}

	for i := 0; i < 40; i++ {
		release, err := g.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin %d: %v", i, err)
		}
		// A competing restore arriving while exclusive maintenance is already active must be
		// rejected with 503 before authentication can touch the database.
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, restoreRoutePath, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("competing restore during active maintenance = %d, want 503", rec.Code)
		}
		mu.Lock()
		generation++
		mu.Unlock()
		release()
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()

	if spanned.Load() != 0 {
		t.Fatalf("%d writes started before a swap and committed after it", spanned.Load())
	}
	if committed.Load() == 0 || rejected.Load() == 0 {
		t.Fatalf("test did not exercise both paths: committed=%d rejected=%d", committed.Load(), rejected.Load())
	}
}

func TestMaintenanceGateRefusesAndReopensWhenWorkDoesNotStop(t *testing.T) {
	g := &MaintenanceGate{DrainTimeout: 50 * time.Millisecond}
	g.SetQuiesce(func(context.Context) (func(), error) { return nil, errors.New("worker stuck") })
	if _, err := g.Begin(context.Background()); !errors.Is(err, backup.ErrMaintenanceBusy) {
		t.Fatalf("stuck background work: %v", err)
	}
	if g.Active() {
		t.Fatal("gate must reopen after a refused maintenance")
	}

	g.SetQuiesce(nil)
	g.enter()
	_, err := g.Begin(context.Background())
	if !errors.Is(err, backup.ErrMaintenanceBusy) || g.Active() {
		t.Fatalf("undrained request: err=%v active=%v", err, g.Active())
	}
	g.leave()

	release, err := g.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Begin(context.Background()); !errors.Is(err, ErrMaintenanceActive) {
		t.Fatalf("nested maintenance: %v", err)
	}
	release()
	release()
	if g.Active() {
		t.Fatal("release must reopen the gate")
	}
}

type maintenanceHarness struct {
	srv     *Server
	dbm     *db.Manager
	cfg     *config.Config
	cookie  *http.Cookie
	archive []byte
	pass    string
	entered chan struct{}
	proceed chan struct{}
}

const probeKey = "maintenance_probe"

func newMaintenanceHarness(t *testing.T) *maintenanceHarness {
	t.Helper()
	cfg, err := config.Load("127.0.0.1", 9705, t.TempDir())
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
	srv.SetBackupKDF(backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 * 1024})
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := &maintenanceHarness{
		srv: srv, dbm: dbm, cfg: cfg,
		cookie:  &http.Cookie{Name: auth.SessionCookieName, Value: tok},
		pass:    "Maintenance-Passphrase-2026",
		entered: make(chan struct{}),
		proceed: make(chan struct{}),
	}

	exp := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/export",
		strings.NewReader(`{"passphrase":"`+h.pass+`","passphrase_confirm":"`+h.pass+`"}`))
	exp.Header.Set("Content-Type", "application/json")
	exp.AddCookie(h.cookie)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, exp)
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body.String())
	}
	h.archive = rec.Body.Bytes()

	// A deliberately slow mutating route: it writes the probe only after the test lets it go.
	srv.mux.HandleFunc("POST /api/v1/test/slow-write", func(w http.ResponseWriter, r *http.Request) {
		close(h.entered)
		<-h.proceed
		if err := dbm.WriteMain(r.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(r.Context(), "INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, '\"in-flight\"', '2026-01-01T00:00:00Z')", probeKey)
			return err
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return h
}

func (h *maintenanceHarness) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, r)
	return rec
}

func (h *maintenanceHarness) restoreRequest(t *testing.T) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("passphrase", h.pass)
	_ = mw.WriteField("confirm", "RESTORE")
	fw, _ := mw.CreateFormFile("file", "backup.vbrbak")
	_, _ = fw.Write(h.archive)
	_ = mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/restore", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.AddCookie(h.cookie)
	return r
}

func (h *maintenanceHarness) waitExclusive(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !h.srv.maint.Active() {
		if time.Now().After(deadline) {
			t.Fatal("restore never entered exclusive maintenance")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func probeIn(t *testing.T, conn *sql.DB) bool {
	t.Helper()
	var n int
	if err := conn.QueryRow("SELECT COUNT(*) FROM settings WHERE namespace = 'general' AND key = ?", probeKey).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestMaintenanceRestoreDrainsInFlightWriteBeforeSwap(t *testing.T) {
	h := newMaintenanceHarness(t)

	slow := make(chan int, 1)
	go func() {
		slow <- h.serve(httptest.NewRequest(http.MethodPost, "/api/v1/test/slow-write", nil)).Code
	}()
	<-h.entered

	restored := make(chan *httptest.ResponseRecorder, 1)
	go func() { restored <- h.serve(h.restoreRequest(t)) }()
	h.waitExclusive(t)

	patch := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"auth_mode":"login"}`))
	patch.Header.Set("Content-Type", "application/json")
	patch.AddCookie(h.cookie)
	rej := h.serve(patch)
	if rej.Code != http.StatusServiceUnavailable || rej.Header().Get("Retry-After") != "5" {
		t.Fatalf("new write during restore: %d Retry-After=%q", rej.Code, rej.Header().Get("Retry-After"))
	}
	var body map[string]string
	_ = json.Unmarshal(rej.Body.Bytes(), &body)
	if body["code"] != "maintenance" {
		t.Fatalf("rejection body: %s", rej.Body.String())
	}
	if snaps, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), "vibarr_pre_restore_*")); len(snaps) != 0 {
		t.Fatal("the swap must wait for the in-flight write")
	}

	close(h.proceed)
	if code := <-slow; code != http.StatusNoContent {
		t.Fatalf("in-flight write: %d", code)
	}
	rec := <-restored
	if rec.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body.String())
	}

	// The drained write committed before the swap: it is in the safety snapshot, not in the live
	// database, so nothing written against the old data survives into the restored one.
	if probeIn(t, h.dbm.Main) {
		t.Fatal("a write from before the restore leaked into the restored database")
	}
	snaps, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), "vibarr_pre_restore_*.db"))
	if len(snaps) != 1 {
		t.Fatalf("safety snapshots: %v", snaps)
	}
	pre, err := sql.Open("sqlite", db.SQLiteFileURI(snaps[0], true))
	if err != nil {
		t.Fatal(err)
	}
	defer pre.Close()
	if !probeIn(t, pre) {
		t.Fatal("the drained write must have committed before the safety snapshot")
	}

	login := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"nobody","password":"wrong-password-1"}`))
	login.Header.Set("Content-Type", "application/json")
	if got := h.serve(login).Code; got == http.StatusServiceUnavailable {
		t.Fatal("writes must be accepted again after the restore")
	}
	if h.srv.maint.Active() || backup.JournalPresent(h.cfg.ConfigDir) {
		t.Fatal("maintenance or journal left behind")
	}
}

func TestMaintenanceRestoreAbortsWhenWritesDoNotDrain(t *testing.T) {
	h := newMaintenanceHarness(t)
	h.srv.maint.DrainTimeout = 150 * time.Millisecond

	slow := make(chan int, 1)
	go func() {
		slow <- h.serve(httptest.NewRequest(http.MethodPost, "/api/v1/test/slow-write", nil)).Code
	}()
	<-h.entered

	rec := h.serve(h.restoreRequest(t))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("restore with a stuck write: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "maintenance_busy") {
		t.Fatalf("error code: %s", rec.Body.String())
	}
	if snaps, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), "vibarr_pre_restore_*")); len(snaps) != 0 {
		t.Fatal("an aborted restore must not touch anything")
	}
	if h.srv.maint.Active() || backup.JournalPresent(h.cfg.ConfigDir) {
		t.Fatal("aborted restore left maintenance or a journal behind")
	}

	patch := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"auth_mode":"login"}`))
	patch.Header.Set("Content-Type", "application/json")
	patch.AddCookie(h.cookie)
	if got := h.serve(patch).Code; got != http.StatusOK {
		t.Fatalf("writes after an aborted restore: %d", got)
	}
	close(h.proceed)
	if code := <-slow; code != http.StatusNoContent {
		t.Fatalf("in-flight write: %d", code)
	}
	if !probeIn(t, h.dbm.Main) {
		t.Fatal("the in-flight write should commit normally once the restore was refused")
	}
}

func TestMaintenanceGateAccountsForInitialSSEAndCompetingRestoreAuth(t *testing.T) {
	g := &MaintenanceGate{DrainTimeout: 2 * time.Second}
	authEntered := make(chan struct{})
	authRelease := make(chan struct{})
	streamOpened := make(chan struct{})

	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate initial SSE authentication + replay query before releasing the gate op.
		close(authEntered)
		<-authRelease
		releaseGateOp(r.Context())
		close(streamOpened)
		<-g.StreamStopCh()
		w.WriteHeader(http.StatusOK)
	}))

	sseDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/events", nil))
		sseDone <- rec.Code
	}()
	<-authEntered

	// While initial SSE auth is in flight, Begin() MUST wait for it to finish (cannot overlap auth DB writes).
	beginDone := make(chan func(), 1)
	go func() {
		rel, err := g.Begin(context.Background())
		if err != nil {
			t.Errorf("Begin failed: %v", err)
			beginDone <- nil
			return
		}
		beginDone <- rel
	}()
	select {
	case <-beginDone:
		t.Fatal("Begin() completed before initial SSE authentication finished")
	case <-time.After(60 * time.Millisecond):
	}

	// Releasing initial auth calls releaseGateOp(), letting Begin() finish AND closing StreamStopCh().
	close(authRelease)
	<-streamOpened
	release := <-beginDone
	if release == nil {
		t.Fatal("Begin() did not return release func")
	}
	select {
	case code := <-sseDone:
		if code != http.StatusOK {
			t.Fatalf("SSE exited with status %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSE stream did not exit after Begin() closed StreamStopCh")
	}

	// While maintenance is active, BOTH new SSE AND competing restore requests are rejected 503 BEFORE auth.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/events"},
		{http.MethodGet, "/api/v1/system/logs/stream"},
		{http.MethodPost, restoreRoutePath},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s during maintenance = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
	release()
}

func TestCloudflareAPIKeyFallbackBlockedDuringMaintenanceAndRecovery(t *testing.T) {
	h := newMaintenanceHarness(t)
	ctx := context.Background()
	owner, err := h.srv.auth.LookupActiveUserByUsername(ctx, "owner1")
	if err != nil {
		t.Fatal(err)
	}
	_, rawKey, err := h.srv.auth.CreateAPIKey(ctx, owner.ID, "cf-fallback", []string{"read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	h.srv.cloudflare.setConfig(CloudflareConfig{
		Setup:              cfSetupTunnelHost,
		PublicHost:         "vibarr.example.com",
		TeamName:           "exampleteam",
		Audience:           "aud-1234567890",
		RequireAccessToken: true,
		AllowAPIKeys:       true,
	})

	makeExternalReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		r.RemoteAddr = "198.51.100.25:44321"
		r.Header.Set("X-Api-Key", rawKey)
		return r
	}

	// Baseline: outside maintenance, valid API key passes Cloudflare API-key fallback.
	rec := h.serve(makeExternalReq())
	if rec.Code != http.StatusOK {
		t.Fatalf("baseline external API-key request = %d %s, want 200", rec.Code, rec.Body.String())
	}

	// During active maintenance, Cloudflare API-key verification must not touch DB and must return 503 maintenance.
	release, err := h.srv.maint.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec = h.serve(makeExternalReq())
	release()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"maintenance"`) {
		t.Fatalf("external API-key request during maintenance = %d %s, want 503 maintenance", rec.Code, rec.Body.String())
	}

	// During recovery lock, Cloudflare API-key verification must return 503 recovery_required.
	h.srv.maint.LockForRecovery("simulated post-swap failure")
	rec = h.serve(makeExternalReq())
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"recovery_required"`) {
		t.Fatalf("external API-key request during recovery lock = %d %s, want 503 recovery_required", rec.Code, rec.Body.String())
	}
}

func TestBackupMultipartStreamingLimitBoundaryRejectionAndCleanup(t *testing.T) {
	h := newMaintenanceHarness(t)
	prevLimitFn := maxArchiveUploadBytesFn
	t.Cleanup(func() { maxArchiveUploadBytesFn = prevLimitFn })

	// Set the upload cap smaller than the real encrypted archive so http.MaxBytesReader trips mid-stream.
	maxArchiveUploadBytesFn = func() int64 { return 512 }

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	ct := mw.FormDataContentType()
	go func() {
		defer pw.Close()
		_ = mw.WriteField("passphrase", h.pass)
		fw, err := mw.CreateFormFile("file", "oversize.vbrbak")
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_, _ = io.Copy(fw, bytes.NewReader(h.archive))
		_ = mw.Close()
	}()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/verify", pr)
	req.Header.Set("Content-Type", ct)
	req.AddCookie(h.cookie)
	rec := h.serve(req)
	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("oversized multipart /verify = %d %s, want 4xx rejection", rec.Code, rec.Body.String())
	}
	if leftover, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), ".tmp", "*")); len(leftover) != 0 {
		t.Fatalf("leftover temp files after rejected oversized multipart upload: %v", leftover)
	}
}

func TestAutomaticBootRecoveryRejectsHistoricalAuthCredentials(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(dbm, 168)
	owner, err := authSvc.CreateOwner(ctx, "bootowner", "StrongBootPass123!")
	if err != nil {
		t.Fatal(err)
	}
	oldSess, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, oldAPIKey, err := authSvc.CreateAPIKey(ctx, owner.ID, "pre-crash-key", []string{"read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.VerifySession(ctx, oldSess); err != nil {
		t.Fatalf("expected pre-backup session to be valid: %v", err)
	}
	if _, err := authSvc.VerifyAPIKey(ctx, oldAPIKey); err != nil {
		t.Fatalf("expected pre-backup API key to be valid: %v", err)
	}
	if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto"); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(mainPath, []byte("corrupt-before-auth-check"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery: %v", err)
	}
	defer recovered.Close()
	if !rep.MainRecovered {
		t.Fatalf("expected MainRecovered=true, got %+v", rep)
	}

	recAuth := auth.NewService(recovered, 168)
	if u, err := recAuth.VerifySession(ctx, oldSess); err == nil {
		t.Fatalf("historical session remained valid after automatic boot recovery: user=%+v", u)
	}
	if u, err := recAuth.VerifyAPIKey(ctx, oldAPIKey); err == nil {
		t.Fatalf("historical API key remained valid after automatic boot recovery: user=%+v", u)
	}
}
