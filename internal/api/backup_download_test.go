package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

type downloadHarness struct {
	srv                *Server
	cfg                *config.Config
	owner, member, kid *http.Cookie
}

const downloadPass = "Download-Link-Passphrase-2026"

func newDownloadHarness(t *testing.T) *downloadHarness {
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
	session := func(id int64) *http.Cookie {
		tok, err := authSvc.CreateSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	}
	h := &downloadHarness{srv: srv, cfg: cfg, owner: session(owner.ID)}
	for _, role := range []string{"member", "kid"} {
		u, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: role + "1", Password: "HouseholdPass123!", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if role == "member" {
			h.member = session(u.ID)
		} else {
			h.kid = session(u.ID)
		}
	}
	return h
}

func (h *downloadHarness) do(method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, r)
	return rec
}

func (h *downloadHarness) mintLink(t *testing.T) (url string, size int64) {
	t.Helper()
	rec := h.do(http.MethodPost, "/api/v1/system/backups/export-link", `{"passphrase":"`+downloadPass+`","passphrase_confirm":"`+downloadPass+`"}`, h.owner)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint link: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		DownloadURL string `json:"download_url"`
		Filename    string `json:"filename"`
		SizeBytes   int64  `json:"size_bytes"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.DownloadURL, "/api/v1/system/backups/download?token=") || out.SizeBytes <= 0 || out.ExpiresIn <= 0 {
		t.Fatalf("link answer: %+v", out)
	}
	if strings.Contains(rec.Body.String(), downloadPass) {
		t.Fatal("the passphrase must never be echoed")
	}
	return out.DownloadURL, out.SizeBytes
}

func TestBackupDownloadLinkIsOwnerOnlySingleUseAndStreamsTheArchive(t *testing.T) {
	h := newDownloadHarness(t)
	body := `{"passphrase":"` + downloadPass + `","passphrase_confirm":"` + downloadPass + `"}`
	for name, c := range map[string]*http.Cookie{"anonymous": nil, "member": h.member, "kid": h.kid} {
		want := http.StatusForbidden
		if c == nil {
			want = http.StatusUnauthorized
		}
		if got := h.do(http.MethodPost, "/api/v1/system/backups/export-link", body, c).Code; got != want {
			t.Errorf("%s minting a link: %d, want %d", name, got, want)
		}
	}

	url, size := h.mintLink(t)
	for name, c := range map[string]*http.Cookie{"anonymous": nil, "member": h.member, "kid": h.kid} {
		want := http.StatusForbidden
		if c == nil {
			want = http.StatusUnauthorized
		}
		if got := h.do(http.MethodGet, url, "", c).Code; got != want {
			t.Errorf("%s using the owner's link: %d, want %d", name, got, want)
		}
	}

	head := h.do(http.MethodHead, url, "", h.owner)
	if head.Code != http.StatusOK || head.Header().Get("Content-Length") != strconv.FormatInt(size, 10) {
		t.Fatalf("HEAD probe: %d len=%q", head.Code, head.Header().Get("Content-Length"))
	}

	rec := h.do(http.MethodGet, url, "", h.owner)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner download: %d %s", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, ".vbrbak") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || int64(rec.Body.Len()) != size {
		t.Fatalf("download headers/body: cache=%q body=%d size=%d", rec.Header().Get("Cache-Control"), rec.Body.Len(), size)
	}
	if _, err := backup.VerifyArchive(context.Background(), bytes.NewReader(rec.Body.Bytes()), t.TempDir(), downloadPass); err != nil {
		t.Fatalf("downloaded archive does not verify: %v", err)
	}

	if got := h.do(http.MethodGet, url, "", h.owner).Code; got != http.StatusNotFound {
		t.Fatalf("second use of a link: %d, want 404", got)
	}
	if left, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), ".tmp", "export_*")); len(left) != 0 {
		t.Fatalf("served archive left on disk: %v", left)
	}
}

func TestBackupDownloadLinksAreCappedAndExpire(t *testing.T) {
	h := newDownloadHarness(t)
	first, _ := h.mintLink(t)
	second, _ := h.mintLink(t)
	third, _ := h.mintLink(t)
	if got := h.do(http.MethodGet, first, "", h.owner).Code; got != http.StatusNotFound {
		t.Fatalf("oldest link beyond the cap: %d, want 404", got)
	}
	exports := func() int {
		left, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), ".tmp", "export_*"))
		return len(left)
	}
	if n := exports(); n != maxExportLinks {
		t.Fatalf("archives kept on disk: %d, want %d", n, maxExportLinks)
	}

	h.srv.exportLinks.mu.Lock()
	for _, l := range h.srv.exportLinks.links {
		l.expires = time.Now().Add(-time.Second)
	}
	h.srv.exportLinks.mu.Unlock()
	for _, url := range []string{second, third} {
		if got := h.do(http.MethodHead, url, "", h.owner).Code; got != http.StatusNotFound {
			t.Fatalf("HEAD on an expired link: %d", got)
		}
		if got := h.do(http.MethodGet, url, "", h.owner).Code; got != http.StatusNotFound {
			t.Fatalf("expired link: %d, want 404", got)
		}
	}
	if n := exports(); n != 0 {
		t.Fatalf("expired archives must be deleted, %d left", n)
	}
	if got := h.do(http.MethodGet, "/api/v1/system/backups/download?token=unknown", "", h.owner).Code; got != http.StatusNotFound {
		t.Fatalf("unknown token: %d", got)
	}
}

// droppingWriter fails every body write after the first few bytes, like a connection that closes mid-download.
type droppingWriter struct {
	*httptest.ResponseRecorder
	left int
}

func (d *droppingWriter) Write(p []byte) (int, error) {
	if d.left <= 0 {
		return 0, errors.New("connection closed")
	}
	if len(p) > d.left {
		p = p[:d.left]
	}
	d.left -= len(p)
	n, _ := d.ResponseRecorder.Write(p)
	return n, errors.New("connection closed")
}

func TestBackupDownloadLinkSurvivesAnInterruptedDownload(t *testing.T) {
	h := newDownloadHarness(t)
	url, size := h.mintLink(t)
	exported := func() int {
		t.Helper()
		evs, err := h.srv.events.ListLatest(context.Background(), 200)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ev := range evs {
			if ev.Type == "system.backup_exported" {
				n++
			}
		}
		return n
	}

	r := httptest.NewRequest(http.MethodGet, url, nil)
	r.AddCookie(h.owner)
	broken := &droppingWriter{ResponseRecorder: httptest.NewRecorder(), left: 16}
	h.srv.Handler().ServeHTTP(broken, r)
	if int64(broken.Body.Len()) >= size {
		t.Fatalf("the interrupted download received the whole archive (%d bytes)", broken.Body.Len())
	}
	if n := exported(); n != 0 {
		t.Fatalf("an interrupted download was logged as exported %d times", n)
	}

	head := h.do(http.MethodHead, url, "", h.owner)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD after an interrupted download: %d, want 200", head.Code)
	}
	rec := h.do(http.MethodGet, url, "", h.owner)
	if rec.Code != http.StatusOK || int64(rec.Body.Len()) != size {
		t.Fatalf("retry after an interrupted download: %d body=%d size=%d %s", rec.Code, rec.Body.Len(), size, rec.Header().Get("Content-Type"))
	}
	if _, err := backup.VerifyArchive(context.Background(), bytes.NewReader(rec.Body.Bytes()), t.TempDir(), downloadPass); err != nil {
		t.Fatalf("retried archive does not verify: %v", err)
	}
	if n := exported(); n != 1 {
		t.Fatalf("completed download logged %d times, want 1", n)
	}
	if got := h.do(http.MethodGet, url, "", h.owner).Code; got != http.StatusNotFound {
		t.Fatalf("link after a completed download: %d, want 404", got)
	}
	if left, _ := filepath.Glob(filepath.Join(h.cfg.BackupsDir(), ".tmp", "export_*")); len(left) != 0 {
		t.Fatalf("served archive left on disk: %v", left)
	}
}
