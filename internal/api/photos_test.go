package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

type photoTestHarness struct {
	t         *testing.T
	srv       *api.Server
	h         http.Handler
	authSvc   *auth.Service
	ownerTok  string
	memberID  int64
	memberTok string
	kidID     int64
	kidTok    string
	mainDir   string
	photosDir string
	outside   string
	photoRoot string
}

func newPhotoTestHarness(t *testing.T) *photoTestHarness {
	t.Helper()
	base := t.TempDir()
	cfgDir := filepath.Join(base, "cfg")
	mainDir := filepath.Join(base, "main")
	photosDir := filepath.Join(base, "photos")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{cfgDir, mainDir, photosDir, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: cfgDir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mediaJSON, _ := json.Marshal(mainDir)
	if _, err := dbm.Main.Exec(`INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, datetime('now'))`, string(mediaJSON)); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(dbm, 168)
	srv := api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "member1", Password: "memberpass123", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "kid1", Password: "kidpass1234", Role: "kid", MaxRating: "G"})
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, _ := authSvc.CreateSession(ctx, owner.ID)
	memberTok, _ := authSvc.CreateSession(ctx, member.ID)
	kidTok, _ := authSvc.CreateSession(ctx, kid.ID)

	h := &photoTestHarness{
		t:         t,
		srv:       srv,
		h:         srv.Handler(),
		authSvc:   authSvc,
		ownerTok:  ownerTok,
		memberID:  member.ID,
		memberTok: memberTok,
		kidID:     kid.ID,
		kidTok:    kidTok,
		mainDir:   mainDir,
		photosDir: photosDir,
		outside:   outside,
	}

	body, _ := json.Marshal(map[string]any{
		"path":       photosDir,
		"label":      "Family Photos",
		"media_kind": "photos",
	})
	rec := h.do("POST", "/api/v1/library/roots", string(body), ownerTok)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("add photos root = %d %s", rec.Code, rec.Body.String())
	}
	var rootResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rootResp); err != nil || rootResp.ID == "" {
		t.Fatalf("decode root resp: %v (%s)", err, rec.Body.String())
	}
	h.photoRoot = rootResp.ID
	return h
}

func (h *photoTestHarness) do(method, path, body, token string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	return rec
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 8))
	img.Set(0, 0, color.RGBA{G: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testJPEGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testGIFBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 6, 6), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mustWriteFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPhotoEndpointsPermissionsAndLibrary(t *testing.T) {
	h := newPhotoTestHarness(t)

	// Movie poster in main (KindAny) root must never leak; Photos/ and GIFs/ should appear.
	mustWriteFile(t, filepath.Join(h.mainDir, "Movies", "Matrix", "poster.jpg"), testJPEGBytes(t))
	mustWriteFile(t, filepath.Join(h.mainDir, "Photos", "Summer", "beach.jpg"), testJPEGBytes(t))
	mustWriteFile(t, filepath.Join(h.mainDir, "GIFs", "loop.gif"), testGIFBytes(t))
	mustWriteFile(t, filepath.Join(h.photosDir, "Holidays", "tree.png"), testPNGBytes(t))

	fileURL := "/api/v1/photos/file?root_id=" + url.QueryEscape(h.photoRoot) + "&path=" + url.QueryEscape("Holidays/tree.png")
	routes := []string{"/api/v1/photos/library", "/api/v1/photos/random", fileURL}

	// Anonymous -> 401 on all 3 routes.
	for _, p := range routes {
		if rec := h.do("GET", p, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s = %d, want 401", p, rec.Code)
		}
	}

	// Default member and kid (can_view_photos=false) -> 403 on all 3 routes.
	for _, who := range []struct {
		name string
		tok  string
	}{{"member", h.memberTok}, {"kid", h.kidTok}} {
		for _, p := range routes {
			if rec := h.do("GET", p, "", who.tok); rec.Code != http.StatusForbidden {
				t.Errorf("default %s GET %s = %d, want 403", who.name, p, rec.Code)
			}
		}
	}

	// Owner enables can_view_photos=true for member via PATCH /api/v1/users/{id}.
	patchRec := h.do("PATCH", fmt.Sprintf("/api/v1/users/%d", h.memberID), `{"can_view_photos":true}`, h.ownerTok)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH user can_view_photos = %d %s", patchRec.Code, patchRec.Body.String())
	}

	// Member now gets 200 on library, sees all 3 valid items, can_download=false, and never sees poster.jpg.
	rec := h.do("GET", "/api/v1/photos/library", "", h.memberTok)
	if rec.Code != http.StatusOK {
		t.Fatalf("member library = %d %s", rec.Code, rec.Body.String())
	}
	var libResp struct {
		Total       int  `json:"total"`
		PhotoCount  int  `json:"photo_count"`
		GIFCount    int  `json:"gif_count"`
		CanDownload bool `json:"can_download"`
		Items       []struct {
			RootID  string `json:"root_id"`
			RelPath string `json:"rel_path"`
			Kind    string `json:"kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &libResp); err != nil {
		t.Fatalf("decode library: %v", err)
	}
	if libResp.Total != 3 || libResp.PhotoCount != 2 || libResp.GIFCount != 1 {
		t.Fatalf("unexpected totals: %+v", libResp)
	}
	if libResp.CanDownload {
		t.Fatal("member without can_download should see can_download=false")
	}
	for _, it := range libResp.Items {
		if strings.Contains(it.RelPath, "poster.jpg") {
			t.Fatalf("movie poster leaked into photo library: %+v", it)
		}
	}

	// Member gets 200 on /file (inline view) and deterministic /random, but 403 on download=1 until can_download=true.
	if recFile := h.do("GET", fileURL, "", h.memberTok); recFile.Code != http.StatusOK {
		t.Fatalf("member view photo = %d %s", recFile.Code, recFile.Body.String())
	}
	if recDL := h.do("GET", fileURL+"&download=1", "", h.memberTok); recDL.Code != http.StatusForbidden {
		t.Fatalf("member download=1 without can_download = %d, want 403", recDL.Code)
	}

	r1 := h.do("GET", "/api/v1/photos/random?count=2&seed=42", "", h.ownerTok)
	r2 := h.do("GET", "/api/v1/photos/random?count=2&seed=42", "", h.memberTok)
	if r1.Code != http.StatusOK || r2.Code != http.StatusOK {
		t.Fatalf("random status = %d / %d", r1.Code, r2.Code)
	}
	if r1.Body.String() != r2.Body.String() {
		t.Fatalf("deterministic random mismatch:\n%s\nvs\n%s", r1.Body.String(), r2.Body.String())
	}

	// Owner enables can_download=true -> member gets can_download=true and 200 on download=1.
	patchDL := h.do("PATCH", fmt.Sprintf("/api/v1/users/%d", h.memberID), `{"can_download":true}`, h.ownerTok)
	if patchDL.Code != http.StatusOK {
		t.Fatalf("PATCH user can_download = %d %s", patchDL.Code, patchDL.Body.String())
	}
	recDLAllowed := h.do("GET", fileURL+"&download=1", "", h.memberTok)
	if recDLAllowed.Code != http.StatusOK {
		t.Fatalf("member download=1 with can_download = %d %s", recDLAllowed.Code, recDLAllowed.Body.String())
	}
	if disp := recDLAllowed.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", disp)
	}

	// Owner library reports can_download=true.
	ownerLib := h.do("GET", "/api/v1/photos/library", "", h.ownerTok)
	if ownerLib.Code != http.StatusOK {
		t.Fatalf("owner library = %d", ownerLib.Code)
	}
	var ownerResp struct {
		CanDownload bool `json:"can_download"`
	}
	if err := json.Unmarshal(ownerLib.Body.Bytes(), &ownerResp); err != nil || !ownerResp.CanDownload {
		t.Fatalf("owner library can_download = %v (err=%v), want true", ownerResp.CanDownload, err)
	}
}

func TestPhotoInvitePermissionFlow(t *testing.T) {
	h := newPhotoTestHarness(t)
	mustWriteFile(t, filepath.Join(h.photosDir, "Events", "cake.png"), testPNGBytes(t))

	invRec := h.do("POST", "/api/v1/users/invites", `{"label":"Photo Guest","role":"member","can_view_photos":true}`, h.ownerTok)
	if invRec.Code != http.StatusCreated && invRec.Code != http.StatusOK {
		t.Fatalf("create invite = %d %s", invRec.Code, invRec.Body.String())
	}
	var invResp struct {
		Code   string `json:"code"`
		Invite struct {
			CanViewPhotos bool `json:"can_view_photos"`
		} `json:"invite"`
	}
	if err := json.Unmarshal(invRec.Body.Bytes(), &invResp); err != nil {
		t.Fatalf("decode invite: %v", err)
	}
	if !invResp.Invite.CanViewPhotos || invResp.Code == "" {
		t.Fatalf("invite response missing can_view_photos or code: %+v", invResp)
	}

	acceptBody, _ := json.Marshal(map[string]string{
		"code":     invResp.Code,
		"username": "photoguest",
		"password": "GuestPassword123!",
	})
	accRec := h.do("POST", "/api/v1/auth/invite/accept", string(acceptBody), "")
	if accRec.Code != http.StatusCreated && accRec.Code != http.StatusOK {
		t.Fatalf("accept invite = %d %s", accRec.Code, accRec.Body.String())
	}

	// Authenticate the invited user and verify can_view_photos=true works immediately.
	u, err := h.authSvc.Authenticate(context.Background(), "photoguest", "GuestPassword123!")
	if err != nil {
		t.Fatalf("Authenticate photoguest: %v", err)
	}
	if !u.CanViewPhotos {
		t.Fatal("invited user should have CanViewPhotos=true")
	}
	guestTok, err := h.authSvc.CreateSession(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := h.do("GET", "/api/v1/photos/library", "", guestTok); rec.Code != http.StatusOK {
		t.Fatalf("invited guest GET /api/v1/photos/library = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPhotoFileSecurityAndHeaders(t *testing.T) {
	h := newPhotoTestHarness(t)

	pngBytes := testPNGBytes(t)
	mustWriteFile(t, filepath.Join(h.photosDir, "Trips", "view.png"), pngBytes)
	mustWriteFile(t, filepath.Join(h.photosDir, "Trips", "fake.jpg"), []byte("<html><script>alert(1)</script></html>"))
	mustWriteFile(t, filepath.Join(h.photosDir, "Trips", "icon.svg"), []byte("<svg onload=alert(1)></svg>"))
	mustWriteFile(t, filepath.Join(h.mainDir, "Movies", "Film", "poster.jpg"), testJPEGBytes(t))

	outsideFile := filepath.Join(h.outside, "secret.png")
	mustWriteFile(t, outsideFile, pngBytes)
	if err := os.Symlink(outsideFile, filepath.Join(h.photosDir, "Trips", "escape.png")); err != nil {
		t.Fatal(err)
	}

	// Valid photo file returns 200 with security headers + ETag + Content-Type.
	u := "/api/v1/photos/file?root_id=" + url.QueryEscape(h.photoRoot) + "&path=" + url.QueryEscape("Trips/view.png")
	rec := h.do("GET", u, "", h.ownerTok)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid photo = %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; img-src 'self'" {
		t.Errorf("CSP = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, max-age=3600" {
		t.Errorf("Cache-Control = %q", got)
	}
	if rec.Header().Get("ETag") == "" {
		t.Error("expected non-empty ETag")
	}

	// Optional download=1 sets Content-Disposition attachment for owner.
	recDL := h.do("GET", u+"&download=1", "", h.ownerTok)
	if recDL.Code != http.StatusOK {
		t.Fatalf("download=1 = %d", recDL.Code)
	}
	if disp := recDL.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", disp)
	}

	// SVG rejected with 400.
	recSVG := h.do("GET", "/api/v1/photos/file?root_id="+url.QueryEscape(h.photoRoot)+"&path=Trips/icon.svg", "", h.ownerTok)
	if recSVG.Code != http.StatusBadRequest {
		t.Errorf("svg = %d, want 400", recSVG.Code)
	}

	// Disguised HTML with .jpg extension rejected with 415.
	recFake := h.do("GET", "/api/v1/photos/file?root_id="+url.QueryEscape(h.photoRoot)+"&path=Trips/fake.jpg", "", h.ownerTok)
	if recFake.Code != http.StatusUnsupportedMediaType {
		t.Errorf("disguised html = %d, want 415", recFake.Code)
	}

	// Symlink escaping root rejected with 403.
	recSym := h.do("GET", "/api/v1/photos/file?root_id="+url.QueryEscape(h.photoRoot)+"&path=Trips/escape.png", "", h.ownerTok)
	if recSym.Code != http.StatusForbidden {
		t.Errorf("symlink escape = %d, want 403", recSym.Code)
	}

	// Path traversal rejected with 403.
	recTrav := h.do("GET", "/api/v1/photos/file?root_id="+url.QueryEscape(h.photoRoot)+"&path=../outside/secret.png", "", h.ownerTok)
	if recTrav.Code != http.StatusForbidden {
		t.Errorf("traversal = %d, want 403", recTrav.Code)
	}

	// Movie poster in KindAny main root rejected with 403.
	recPoster := h.do("GET", "/api/v1/photos/file?path=Movies/Film/poster.jpg", "", h.ownerTok)
	if recPoster.Code != http.StatusForbidden {
		t.Errorf("movie poster in any root = %d, want 403", recPoster.Code)
	}
}
