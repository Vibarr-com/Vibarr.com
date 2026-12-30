package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestGuestMediaDownloads(t *testing.T) {
	s := newInternalTestServer(t)
	ctx := context.Background()

	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir mediaDir: %v", err)
	}
	if err := s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("set media_dir: %v", err)
	}
	movieRel := "Movies/Big Buck Bunny (2008)/Big Buck Bunny (2008).mp4"
	otherRel := "Movies/Adult Thriller (2024)/Adult Thriller (2024).mp4"
	moviePayload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	otherPayload := []byte("restricted-movie-bytes-for-non-allowlisted-title")

	for rel, data := range map[string][]byte{
		movieRel: moviePayload,
		otherRel: otherPayload,
	} {
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	// Place a file outside mediaDir to confirm path traversal cannot escape.
	outsideFile := filepath.Join(filepath.Dir(mediaDir), "outside-secret.mp4")
	if err := os.WriteFile(outsideFile, []byte("secret-outside-media-root"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	owner, err := s.auth.CreateOwner(ctx, "owneradmin", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	if !owner.CanDownload {
		t.Fatal("expected owner to have CanDownload=true")
	}

	memberDefault, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "memberdefault",
		Password: "MemberPass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("create memberdefault: %v", err)
	}
	if memberDefault.CanDownload {
		t.Fatal("expected default member CanDownload=false")
	}

	kidUser, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "kidviewer",
		Password:    "KidPass123!",
		Role:        "kid",
		CanDownload: true,
	})
	if err != nil {
		t.Fatalf("create kidviewer: %v", err)
	}
	if !kidUser.CanDownload {
		t.Fatal("expected kidviewer created with CanDownload=true to retain CanDownload=true")
	}

	// Register both movies in titles/slots and allowlist only movieRel for kidviewer.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res1, err := tx.ExecContext(ctx,
			`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
			 VALUES (10101, 'movie', 'Big Buck Bunny', 2008, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		allowedTitleID, _ := res1.LastInsertId()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', ?, ?, ?, ?)`,
			allowedTitleID, movieRel, len(moviePayload), now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kids_title_allowlist (kid_user_id, title_id, added_by, created_at)
			 VALUES (?, ?, ?, ?)`, kidUser.ID, allowedTitleID, owner.ID, now); err != nil {
			return err
		}

		res2, err := tx.ExecContext(ctx,
			`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
			 VALUES (20202, 'movie', 'Adult Thriller', 2024, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		blockedTitleID, _ := res2.LastInsertId()
		_, err = tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', ?, ?, ?, ?)`,
			blockedTitleID, otherRel, len(otherPayload), now, now)
		return err
	}); err != nil {
		t.Fatalf("seed titles/allowlist: %v", err)
	}

	makeCookie := func(userID int64) *http.Cookie {
		t.Helper()
		tok, err := s.auth.CreateSession(ctx, userID)
		if err != nil {
			t.Fatalf("CreateSession(%d): %v", userID, err)
		}
		return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	}

	ownerCookie := makeCookie(owner.ID)
	memberCookie := makeCookie(memberDefault.ID)
	kidCookie := makeCookie(kidUser.ID)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/player/download", s.auth.Require(s.handlePlayerDownload))
	mux.HandleFunc("GET /api/v1/player/library", s.auth.Require(s.handlePlayerLibrary))
	mux.HandleFunc("POST /api/v1/users", s.auth.RequireOwner(s.handleCreateUser))
	mux.HandleFunc("PATCH /api/v1/users/{id}", s.auth.RequireOwner(s.handleUpdateUser))

	doDownload := func(cookie *http.Cookie, rel string, rangeHdr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/player/download?path="+url.QueryEscape(rel), nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if rangeHdr != "" {
			req.Header.Set("Range", rangeHdr)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 0. Anonymous caller is rejected with 401 by auth middleware, and nil user is 403 directly.
	if rec := doDownload(nil, movieRel, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous download via Require = %d, want 401", rec.Code)
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/player/download?path="+url.QueryEscape(movieRel), nil)
		rec := httptest.NewRecorder()
		s.handlePlayerDownload(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("nil-user handlePlayerDownload = %d, want 403", rec.Code)
		}
	}

	// 1. Default member (can_download=false) gets 403.
	if rec := doDownload(memberCookie, movieRel, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("default member download = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Library payload reports can_download=false for default member and true for owner.
	checkLibraryCanDownload := func(cookie *http.Cookie, want bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/player/library", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("library = %d %s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode library: %v", err)
		}
		if body["can_download"] != want {
			t.Fatalf("library can_download = %v, want %v", body["can_download"], want)
		}
	}
	checkLibraryCanDownload(memberCookie, false)
	checkLibraryCanDownload(ownerCookie, true)

	// 2. Enable can_download for member via PATCH /api/v1/users/{id}; verify 200, headers, and Range support.
	{
		allow := true
		if err := s.auth.UpdateHouseholdUser(ctx, memberDefault.ID, auth.UpdateUserInput{CanDownload: &allow}); err != nil {
			t.Fatalf("enable can_download: %v", err)
		}
	}
	checkLibraryCanDownload(memberCookie, true)

	rec := doDownload(memberCookie, movieRel, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("enabled member download = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), moviePayload) {
		t.Fatalf("download body mismatch: got %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", got)
	}
	disp := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disp, "attachment;") || !strings.Contains(disp, "Big Buck Bunny (2008).mp4") {
		t.Fatalf("unexpected Content-Disposition = %q", disp)
	}

	// Range / resume support.
	rangeRec := doDownload(memberCookie, movieRel, "bytes=0-9")
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("range download = %d %s, want 206", rangeRec.Code, rangeRec.Body.String())
	}
	if !bytes.Equal(rangeRec.Body.Bytes(), moviePayload[:10]) {
		t.Fatalf("range body = %q, want %q", rangeRec.Body.String(), string(moviePayload[:10]))
	}
	if cr := rangeRec.Header().Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-9/") {
		t.Fatalf("Content-Range = %q, want bytes 0-9/...", cr)
	}

	// Also verify POST /api/v1/users plumbs can_download=true.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users",
			strings.NewReader(`{"username":"downloader","password":"StrongPass123!","role":"member","can_download":true}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		createRec := httptest.NewRecorder()
		mux.ServeHTTP(createRec, req)
		if createRec.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/users = %d %s, want 201", createRec.Code, createRec.Body.String())
		}
		var created map[string]any
		if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode created user: %v", err)
		}
		if created["can_download"] != true {
			t.Fatalf("expected created user can_download=true, got %v", created["can_download"])
		}
	}

	// 3. Kid with can_download=true can download allowlisted title and gets 403 for non-allowlisted title.
	if rec := doDownload(kidCookie, movieRel, ""); rec.Code != http.StatusOK {
		t.Fatalf("kid allowlisted download = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := doDownload(kidCookie, otherRel, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("kid non-allowlisted download = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 4. Owner always succeeds.
	if rec := doDownload(ownerCookie, otherRel, ""); rec.Code != http.StatusOK {
		t.Fatalf("owner download = %d %s, want 200", rec.Code, rec.Body.String())
	}

	// 5. Path traversal is rejected.
	if rec := doDownload(ownerCookie, "../outside-secret.mp4", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("path traversal download = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := doDownload(memberCookie, "../../etc/passwd.mp4", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("deep path traversal download = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 6. Maintenance middleware recognizes /api/v1/player/download as a player stream.
	if !isPlayerStream(httptest.NewRequest(http.MethodGet, "/api/v1/player/download?path=a.mp4", nil)) {
		t.Fatal("expected isPlayerStream to return true for GET /api/v1/player/download")
	}
	if isPlayerStream(httptest.NewRequest(http.MethodPost, "/api/v1/player/download?path=a.mp4", nil)) {
		t.Fatal("expected isPlayerStream to return false for POST /api/v1/player/download")
	}
}

type pausingResponseWriter struct {
	*httptest.ResponseRecorder
	once    sync.Once
	started chan struct{}
	proceed chan struct{}
}

func (p *pausingResponseWriter) Write(b []byte) (int, error) {
	n, err := p.ResponseRecorder.Write(b)
	p.once.Do(func() {
		close(p.started)
		<-p.proceed
	})
	return n, err
}

func TestGuestMediaDownloadsCancelOnRevokeOrDisable(t *testing.T) {
	s := newInternalTestServer(t)
	ctx := context.Background()

	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir mediaDir: %v", err)
	}
	if err := s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("set media_dir: %v", err)
	}
	movieRel := "Movies/Large Sample (2024)/Large Sample (2024).mp4"
	// Larger than io.Copy's 32 KiB buffer so ServeContent requires multiple reads.
	moviePayload := bytes.Repeat([]byte("vibarr-download-chunk-"), 16384)
	full := filepath.Join(mediaDir, filepath.FromSlash(movieRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir movie dir: %v", err)
	}
	if err := os.WriteFile(full, moviePayload, 0o644); err != nil {
		t.Fatalf("write movie: %v", err)
	}

	owner, err := s.auth.CreateOwner(ctx, "owneradmin", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	member, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "memberdl",
		Password:    "MemberPass123!",
		Role:        "member",
		CanDownload: true,
	})
	if err != nil {
		t.Fatalf("create memberdl: %v", err)
	}
	other, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "othermember",
		Password:    "OtherPass123!",
		Role:        "member",
		CanDownload: true,
	})
	if err != nil {
		t.Fatalf("create othermember: %v", err)
	}

	makeCookie := func(userID int64) *http.Cookie {
		t.Helper()
		tok, err := s.auth.CreateSession(ctx, userID)
		if err != nil {
			t.Fatalf("CreateSession(%d): %v", userID, err)
		}
		return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	}
	ownerCookie := makeCookie(owner.ID)
	memberCookie := makeCookie(member.ID)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/player/download", s.auth.Require(s.handlePlayerDownload))
	mux.HandleFunc("PATCH /api/v1/users/{id}", s.auth.RequireOwner(s.handleUpdateUser))
	mux.HandleFunc("POST /api/v1/users/{id}/revoke-sessions", s.auth.RequireOwner(s.handleRevokeUserSessions))
	mux.HandleFunc("DELETE /api/v1/users/{id}", s.auth.RequireOwner(s.handleDeleteUser))

	// 1. Turning off can_download aborts an in-flight download before completion.
	otherCtx, otherCancel := context.WithCancel(ctx)
	defer otherCancel()
	defer s.registerUserDownloadCancel(other.ID, otherCancel)()

	pw := &pausingResponseWriter{
		ResponseRecorder: httptest.NewRecorder(),
		started:          make(chan struct{}),
		proceed:          make(chan struct{}),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/player/download?path="+url.QueryEscape(movieRel), nil)
		req.AddCookie(memberCookie)
		mux.ServeHTTP(pw, req)
	}()

	select {
	case <-pw.started:
	case <-time.After(5 * time.Second):
		close(pw.proceed)
		t.Fatal("timed out waiting for active download to start streaming")
	}

	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/users/"+strconv.FormatInt(member.ID, 10),
		strings.NewReader(`{"can_download":false}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.AddCookie(ownerCookie)
	patchRec := httptest.NewRecorder()
	mux.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		close(pw.proceed)
		t.Fatalf("PATCH disable can_download = %d %s, want 200", patchRec.Code, patchRec.Body.String())
	}

	close(pw.proceed)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled download handler to return")
	}
	if pw.Body.Len() >= len(moviePayload) {
		t.Fatalf("expected active download to abort early after can_download disabled, got %d/%d bytes", pw.Body.Len(), len(moviePayload))
	}
	if otherCtx.Err() != nil {
		t.Fatalf("other user's download context was unexpectedly cancelled: %v", otherCtx.Err())
	}

	// 2. Revoking another user's sessions cancels their registered active downloads.
	revokeCtx, revokeCancel := context.WithCancel(ctx)
	defer revokeCancel()
	unregRevoke := s.registerUserDownloadCancel(member.ID, revokeCancel)
	defer unregRevoke()

	revReq := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+strconv.FormatInt(member.ID, 10)+"/revoke-sessions", nil)
	revReq.AddCookie(ownerCookie)
	revRec := httptest.NewRecorder()
	mux.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("POST revoke-sessions = %d %s, want 200", revRec.Code, revRec.Body.String())
	}
	if revokeCtx.Err() == nil {
		t.Fatal("expected active download context to be cancelled on session revocation")
	}

	// 3. Deleting a user cancels their registered active downloads.
	delCtx, delCancel := context.WithCancel(ctx)
	defer delCancel()
	unregDel := s.registerUserDownloadCancel(member.ID, delCancel)
	defer unregDel()

	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/users/"+strconv.FormatInt(member.ID, 10), nil)
	delReq.AddCookie(ownerCookie)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE user = %d %s, want 200", delRec.Code, delRec.Body.String())
	}
	if delCtx.Err() == nil {
		t.Fatal("expected active download context to be cancelled on user deletion")
	}
}
