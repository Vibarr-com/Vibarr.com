package api

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/requests"
)

type mediaHealthTestEnv struct {
	t        *testing.T
	s        *Server
	mux      *http.ServeMux
	mediaDir string
	owner    *http.Cookie
	member   *http.Cookie
	kid      *http.Cookie
	ownerID  int64
	memberID int64
	kidID    int64
}

func newMediaHealthTestEnv(t *testing.T) *mediaHealthTestEnv {
	t.Helper()
	s := newInternalTestServer(t)
	t.Cleanup(s.ShutdownLiveTranscodes)
	t.Cleanup(s.shutdownIssueReplaceJobs)

	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("configure media_dir: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/issues/scan", s.auth.RequireOwner(s.handleScanMediaHealth))
	mux.HandleFunc("POST /api/v1/issues/{id}/verify", s.auth.RequireOwner(s.handleVerifyMediaIssue))
	mux.HandleFunc("POST /api/v1/issues/{id}/replace", s.auth.RequireOwner(s.handleReplaceMediaIssue))
	mux.HandleFunc("GET /api/v1/player/speed-test", s.auth.Require(s.handlePlayerSpeedTest))
	mux.HandleFunc("GET /api/v1/player/show-prefs", s.auth.Require(s.handleGetShowPrefs))
	mux.HandleFunc("PUT /api/v1/player/show-prefs", s.auth.Require(s.handlePutShowPrefs))
	mux.Handle("/", s.Handler())

	owner, err := s.auth.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "memberpass123",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:  "junior",
		Password:  "kidpass12345",
		Role:      "kid",
		MaxRating: "G",
	})
	if err != nil {
		t.Fatal(err)
	}

	mkCookie := func(uid int64) *http.Cookie {
		tok, cerr := s.auth.CreateSession(ctx, uid)
		if cerr != nil {
			t.Fatal(cerr)
		}
		return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	}

	return &mediaHealthTestEnv{
		t:        t,
		s:        s,
		mux:      mux,
		mediaDir: mediaDir,
		owner:    mkCookie(owner.ID),
		member:   mkCookie(member.ID),
		kid:      mkCookie(kid.ID),
		ownerID:  owner.ID,
		memberID: member.ID,
		kidID:    kid.ID,
	}
}

func (e *mediaHealthTestEnv) do(method, target, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	e.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.RemoteAddr = "127.0.0.1:54000"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *mediaHealthTestEnv) writeFile(rel string, content []byte) string {
	e.t.Helper()
	full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		e.t.Fatal(err)
	}
	// Backdate mtime by 10s so probeCache behavior is deterministic across runs.
	past := time.Now().Add(-10 * time.Second)
	_ = os.Chtimes(full, past, past)
	return full
}

func installStubFFprobe(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell ffprobe stub skipped on windows")
	}
	binDir := t.TempDir()
	stubPath := filepath.Join(binDir, "ffprobe")
	// Stub ffprobe reads the input file's contents (after stripping "file:" prefix):
	// if the file starts with "CORRUPT", exit 1; otherwise print the JSON stored inside the test file.
	script := `#!/bin/sh
last=""
for arg in "$@"; do
  last="$arg"
done
p="${last#file:}"
if [ ! -f "$p" ]; then
  echo "No such file" >&2
  exit 1
fi
first=$(head -c 7 "$p")
if [ "$first" = "CORRUPT" ] || [ ! -s "$p" ]; then
  echo "Invalid data found when processing input" >&2
  exit 1
fi
cat "$p"
`
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMediaIssuesHealthEnrichedFieldsAndValidation(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()

	// Reject malformed diagnostics_json, non-object JSON, negative/NaN position_sec, and oversized stream_mode.
	badInputs := []requests.CreateIssueInput{
		{TitleName: "Film", Category: "playback", DiagnosticsJSON: `["not-an-object"]`},
		{TitleName: "Film", Category: "playback", DiagnosticsJSON: `null`},
		{TitleName: "Film", Category: "playback", DiagnosticsJSON: `{broken`},
		{TitleName: "Film", Category: "playback", DiagnosticsJSON: `{"pad":"` + strings.Repeat("x", 4100) + `"}`},
		{TitleName: "Film", Category: "playback", PositionSec: -1.5},
		{TitleName: "Film", Category: "playback", PositionSec: math.NaN()},
		{TitleName: "Film", Category: "playback", StreamMode: strings.Repeat("a", 33)},
	}
	for i, in := range badInputs {
		if _, err := e.s.requests.CreateIssue(ctx, e.memberID, "alice", in); err == nil {
			t.Fatalf("case %d: expected validation error for %+v", i, in)
		}
	}

	// Create enriched user issue via POST /api/v1/issues.
	createBody := `{
		"media_type": "movie",
		"title_name": "Solaris",
		"rel_path": "Movies/Solaris (1972)/Solaris (1972).mp4",
		"category": "playback",
		"description": "Stutters during chapter 3",
		"stream_mode": "hls_transcode",
		"position_sec": 742.5,
		"diagnostics_json": "{\"buffer_health_s\":0.2,\"dropped_frames\":48}"
	}`
	rec := e.do(http.MethodPost, "/api/v1/issues", createBody, e.member)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/issues = %d: %s", rec.Code, rec.Body.String())
	}
	var created requests.MediaIssue
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Source != "user" || created.StreamMode != "hls_transcode" || created.PositionSec != 742.5 {
		t.Fatalf("unexpected enriched fields on created issue: %+v", created)
	}
	if !strings.Contains(created.DiagnosticsJSON, `"dropped_frames":48`) {
		t.Fatalf("unexpected diagnostics_json: %s", created.DiagnosticsJSON)
	}

	// Upsert system issue and verify ?source= filter on ListIssues.
	sysIssue, isNew, err := e.s.requests.UpsertSystemIssue(ctx, requests.CreateIssueInput{
		MediaType:       "movie",
		RelPath:         "Movies/Broken/Broken.mkv",
		TitleName:       "Broken",
		Category:        "corrupt_file",
		Description:     "Unreadable container",
		DiagnosticsJSON: `{"healthy":false}`,
	})
	if err != nil || !isNew || sysIssue.Source != "system" || sysIssue.ReportedBy != "system" || sysIssue.ReportedByID != 0 {
		t.Fatalf("UpsertSystemIssue first call = (%+v, %v, %v)", sysIssue, isNew, err)
	}

	// Second upsert on same (rel_path, category) updates diagnostics without creating duplicate spam.
	sysIssue2, isNew2, err := e.s.requests.UpsertSystemIssue(ctx, requests.CreateIssueInput{
		MediaType:       "movie",
		RelPath:         "Movies/Broken/Broken.mkv",
		TitleName:       "Broken",
		Category:        "corrupt_file",
		Description:     "Unreadable container",
		DiagnosticsJSON: `{"healthy":false,"rechecked":true}`,
	})
	if err != nil || isNew2 || sysIssue2.ID != sysIssue.ID || !strings.Contains(sysIssue2.DiagnosticsJSON, `"rechecked":true`) {
		t.Fatalf("UpsertSystemIssue dedup call = (%+v, %v, %v)", sysIssue2, isNew2, err)
	}

	onlySys, err := e.s.requests.ListIssues(ctx, "open", "system")
	if err != nil || len(onlySys) != 1 || onlySys[0].ID != sysIssue.ID {
		t.Fatalf("ListIssues(open, system) = %+v, err=%v", onlySys, err)
	}
	onlyUser, err := e.s.requests.ListIssues(ctx, "open", "user")
	if err != nil || len(onlyUser) != 1 || onlyUser[0].ID != created.ID {
		t.Fatalf("ListIssues(open, user) = %+v, err=%v", onlyUser, err)
	}
	forMember, err := e.s.requests.ListIssuesForUser(ctx, e.memberID)
	if err != nil || len(forMember) != 1 || forMember[0].StreamMode != "hls_transcode" {
		t.Fatalf("ListIssuesForUser = %+v, err=%v", forMember, err)
	}
}

func TestMediaIssuesHealthScannerAutoFlagsAllDefectTypesAndDeduplicates(t *testing.T) {
	installStubFFprobe(t)
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	seedMovie := func(title, rel string, content string) (int64, int64) {
		e.writeFile(rel, []byte(content))
		var tid, sid int64
		if err := e.s.db.Main.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at)
			 VALUES ('movie', ?, 2024, 0, ?, ?) RETURNING id`,
			title, now, now,
		).Scan(&tid); err != nil {
			t.Fatal(err)
		}
		if err := e.s.db.Main.QueryRowContext(ctx,
			`INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, 'Primary', 'any', 'available', ?, 1048576, ?, ?) RETURNING id`,
			tid, rel, now, now,
		).Scan(&sid); err != nil {
			t.Fatal(err)
		}
		return tid, sid
	}

	seedEpisode := func(series, rel, content string) (int64, int64) {
		e.writeFile(rel, []byte(content))
		var tid, eid int64
		if err := e.s.db.Main.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at)
			 VALUES ('tv', ?, 2024, 0, ?, ?) RETURNING id`,
			series, now, now,
		).Scan(&tid); err != nil {
			t.Fatal(err)
		}
		if err := e.s.db.Main.QueryRowContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, name, monitored, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, 1, 1, 'Pilot', 0, 'available', ?, 1048576, ?, ?) RETURNING id`,
			tid, rel, now, now,
		).Scan(&eid); err != nil {
			t.Fatal(err)
		}
		return tid, eid
	}

	// 0. Healthy 1080p movie with video + full-duration audio
	seedMovie("Healthy Film", "Movies/Healthy Film/Healthy.1080p.mp4", `{
		"format": {"format_name": "mov,mp4", "duration": "3600.0", "size": "2000000000"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "pix_fmt": "yuv420p"},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2, "duration": "3600.0", "tags": {"language": "eng"}}
		]
	}`)

	// 1. Corrupt / unreadable container
	corruptTitleID, _ := seedMovie("Corrupt Film", "Movies/Corrupt Film/Corrupt.mkv", "CORRUPT_HEADER_BYTES")

	// 2. Zero duration / no video stream
	seedMovie("Audio Only", "Movies/Audio Only/AudioOnly.mkv", `{
		"format": {"format_name": "matroska,webm", "duration": "0", "size": "50000"},
		"streams": [
			{"index": 0, "codec_type": "audio", "codec_name": "aac", "channels": 2}
		]
	}`)

	// 3. Missing audio track
	seedMovie("Silent Rip", "Movies/Silent Rip/Silent.1080p.mkv", `{
		"format": {"format_name": "matroska,webm", "duration": "5400.0", "size": "3000000000"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "hevc", "width": 1920, "height": 1080, "pix_fmt": "yuv420p"}
		]
	}`)

	// 4. Severe audio/video cutoff mismatch (video 3600s, audio cuts off at 900s < 75%)
	truncTVTitleID, truncEpID := seedEpisode("Cutoff Show", "TV/Cutoff Show/S01E01.mkv", `{
		"format": {"format_name": "matroska,webm", "duration": "3600.0", "size": "1500000000"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "pix_fmt": "yuv420p"},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2, "duration": "900.0", "tags": {"language": "eng"}}
		]
	}`)

	// 5. Fake 2160p claim (!ins.Probe.VerifiedOK -> wrong_media)
	seedMovie("Fake 4K", "Movies/Fake 4K/Fake.2160p.WEB-DL.mkv", `{
		"format": {"format_name": "matroska,webm", "duration": "5000.0", "size": "1200000000"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1280, "height": 720, "pix_fmt": "yuv420p"},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2, "duration": "5000.0", "tags": {"language": "eng"}}
		]
	}`)

	// 6. Dolby Vision Profile 5 without HDR10 fallback -> playback
	seedMovie("DV Profile 5", "Movies/DV Profile 5/DV5.1080p.mp4", `{
		"format": {"format_name": "mov,mp4", "duration": "6000.0", "size": "4000000000"},
		"streams": [
			{
				"index": 0, "codec_type": "video", "codec_name": "hevc", "width": 1920, "height": 1080, "pix_fmt": "yuv420p10le",
				"side_data_list": [{"side_data_type": "DOVI configuration record", "dv_profile": 5}]
			},
			{"index": 1, "codec_type": "audio", "codec_name": "eac3", "channels": 6, "duration": "6000.0", "tags": {"language": "eng"}}
		]
	}`)

	// Also verify direct expectedMinMinutes truncation check via analyzeAndAutoFlagMediaFile.
	shortAbs := e.writeFile("Movies/Short Cut/Short.1080p.mp4", []byte(`{
		"format": {"format_name": "mov,mp4", "duration": "600.0", "size": "200000000"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "pix_fmt": "yuv420p"},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2, "duration": "600.0"}
		]
	}`))
	shortIssue, _, err := e.s.analyzeAndAutoFlagMediaFile(ctx, "movie", 0, 0, "Short Cut", shortAbs, "Movies/Short Cut/Short.1080p.mp4", 90)
	if err != nil || shortIssue == nil || shortIssue.Category != "corrupt_file" {
		t.Fatalf("expected truncated expectedMinMinutes file to auto-flag corrupt_file, got (%+v, %v)", shortIssue, err)
	}

	// Access control on POST /api/v1/issues/scan: anonymous 401, member 403, kid 403.
	if r := e.do(http.MethodPost, "/api/v1/issues/scan", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("anon scan = %d, want 401", r.Code)
	}
	if r := e.do(http.MethodPost, "/api/v1/issues/scan", "", e.member); r.Code != http.StatusForbidden {
		t.Fatalf("member scan = %d, want 403", r.Code)
	}
	if r := e.do(http.MethodPost, "/api/v1/issues/scan", "", e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid scan = %d, want 403", r.Code)
	}

	// First scan flags all 6 catalog defects and marks 1 healthy.
	scan1 := e.do(http.MethodPost, "/api/v1/issues/scan", `{"limit":50}`, e.owner)
	if scan1.Code != http.StatusOK {
		t.Fatalf("owner scan1 = %d: %s", scan1.Code, scan1.Body.String())
	}
	var res1 struct {
		Scanned      int                  `json:"scanned"`
		Healthy      int                  `json:"healthy"`
		NewlyFlagged int                  `json:"newly_flagged"`
		TotalFlagged int                  `json:"total_flagged"`
		Findings     []mediaHealthFinding `json:"findings"`
	}
	if err := json.Unmarshal(scan1.Body.Bytes(), &res1); err != nil {
		t.Fatal(err)
	}
	if res1.Scanned != 7 || res1.Healthy != 1 || res1.NewlyFlagged != 6 || res1.TotalFlagged != 6 {
		t.Fatalf("unexpected scan1 counts: %+v", res1)
	}
	catsByRel := map[string]string{}
	idsByRel := map[string]int64{}
	for _, f := range res1.Findings {
		catsByRel[f.RelPath] = f.Category
		idsByRel[f.RelPath] = f.IssueID
		if strings.Contains(scan1.Body.String(), e.mediaDir) {
			t.Fatalf("scan response leaked host mediaDir path: %s", scan1.Body.String())
		}
	}
	wantCats := map[string]string{
		"Movies/Corrupt Film/Corrupt.mkv":      "corrupt_file",
		"Movies/Audio Only/AudioOnly.mkv":      "corrupt_file",
		"Movies/Silent Rip/Silent.1080p.mkv":   "missing_audio",
		"TV/Cutoff Show/S01E01.mkv":            "corrupt_file",
		"Movies/Fake 4K/Fake.2160p.WEB-DL.mkv": "wrong_media",
		"Movies/DV Profile 5/DV5.1080p.mp4":    "playback",
	}
	for rel, want := range wantCats {
		if got := catsByRel[rel]; got != want {
			t.Fatalf("rel %s flagged category = %q, want %q", rel, got, want)
		}
	}

	// Second scan deduplicates all 6 existing open system issues (newly_flagged == 0).
	scan2 := e.do(http.MethodPost, "/api/v1/issues/scan", `{"limit":50}`, e.owner)
	if scan2.Code != http.StatusOK {
		t.Fatalf("owner scan2 = %d: %s", scan2.Code, scan2.Body.String())
	}
	var res2 struct {
		Scanned      int `json:"scanned"`
		Healthy      int `json:"healthy"`
		NewlyFlagged int `json:"newly_flagged"`
		TotalFlagged int `json:"total_flagged"`
	}
	if err := json.Unmarshal(scan2.Body.Bytes(), &res2); err != nil {
		t.Fatal(err)
	}
	if res2.Scanned != 7 || res2.Healthy != 1 || res2.NewlyFlagged != 0 || res2.TotalFlagged != 6 {
		t.Fatalf("expected scan2 deduplication (newly_flagged=0), got %+v", res2)
	}

	// Verify endpoint: repair the corrupt file on disk and call POST /api/v1/issues/{id}/verify.
	corruptIssueID := idsByRel["Movies/Corrupt Film/Corrupt.mkv"]
	e.writeFile("Movies/Corrupt Film/Corrupt.mkv", []byte(`{
		"format": {"format_name": "matroska,webm", "duration": "4200.0", "size": "2500000000"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "pix_fmt": "yuv420p"},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2, "duration": "4200.0", "tags": {"language": "eng"}}
		]
	}`))
	verRec := e.do(http.MethodPost, fmt.Sprintf("/api/v1/issues/%d/verify", corruptIssueID), "", e.owner)
	if verRec.Code != http.StatusOK {
		t.Fatalf("POST verify = %d: %s", verRec.Code, verRec.Body.String())
	}
	var verPayload struct {
		Healthy bool                `json:"healthy"`
		Issue   requests.MediaIssue `json:"issue"`
	}
	if err := json.Unmarshal(verRec.Body.Bytes(), &verPayload); err != nil {
		t.Fatal(err)
	}
	if !verPayload.Healthy || !strings.Contains(verPayload.Issue.DiagnosticsJSON, `"healthy":true`) {
		t.Fatalf("expected healthy=true after repair, got %+v", verPayload)
	}

	// Replace endpoint on TV episode: NEVER deletes the file on disk, marks issue in_progress, and sets title & episode monitored=1.
	truncIssueID := idsByRel["TV/Cutoff Show/S01E01.mkv"]
	truncDiskPath := filepath.Join(e.mediaDir, "TV", "Cutoff Show", "S01E01.mkv")
	repRec := e.do(http.MethodPost, fmt.Sprintf("/api/v1/issues/%d/replace", truncIssueID), "", e.owner)
	if repRec.Code != http.StatusOK {
		t.Fatalf("POST replace = %d: %s", repRec.Code, repRec.Body.String())
	}
	var repPayload struct {
		OK              bool                `json:"ok"`
		Issue           requests.MediaIssue `json:"issue"`
		SearchTriggered bool                `json:"search_triggered"`
	}
	if err := json.Unmarshal(repRec.Body.Bytes(), &repPayload); err != nil {
		t.Fatal(err)
	}
	if !repPayload.OK || repPayload.Issue.Status != "in_progress" || repPayload.Issue.ResolutionNote != "Replacement search triggered" {
		t.Fatalf("unexpected replace response: %+v", repPayload)
	}
	if _, err := os.Stat(truncDiskPath); err != nil {
		t.Fatalf("replace endpoint deleted existing media file on disk before replacement imported: %v", err)
	}
	var titleMon, epMon int
	if err := e.s.db.ReadMain().QueryRowContext(ctx, "SELECT monitored FROM titles WHERE id = ?", truncTVTitleID).Scan(&titleMon); err != nil || titleMon != 1 {
		t.Fatalf("expected TV title monitored=1, got %d (err=%v)", titleMon, err)
	}
	if err := e.s.db.ReadMain().QueryRowContext(ctx, "SELECT monitored FROM episodes WHERE id = ?", truncEpID).Scan(&epMon); err != nil || epMon != 1 {
		t.Fatalf("expected TV episode monitored=1, got %d (err=%v)", epMon, err)
	}
	_ = corruptTitleID
}

func TestMediaIssuesHealthSpeedTestAndShowPrefs(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	// 1. Speed test access control, clamping, headers, determinism, and non-compressibility.
	if r := e.do(http.MethodGet, "/api/v1/player/speed-test", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("anon speed-test = %d, want 401", r.Code)
	}
	stDefault := e.do(http.MethodGet, "/api/v1/player/speed-test", "", e.member)
	if stDefault.Code != http.StatusOK || stDefault.Body.Len() != 2097152 {
		t.Fatalf("default speed-test status=%d len=%d, want 200 and 2097152", stDefault.Code, stDefault.Body.Len())
	}
	if got := stDefault.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", got)
	}
	if got := stDefault.Header().Get("Cache-Control"); got != "no-store, no-transform" {
		t.Fatalf("Cache-Control = %q, want no-store, no-transform", got)
	}
	if got := stDefault.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	stMin := e.do(http.MethodGet, "/api/v1/player/speed-test?bytes=1024", "", e.member)
	if stMin.Code != http.StatusOK || stMin.Body.Len() != 262144 {
		t.Fatalf("clamped min speed-test len=%d, want 262144", stMin.Body.Len())
	}
	stMin2 := e.do(http.MethodGet, "/api/v1/player/speed-test?bytes=1024", "", e.kid)
	if !bytes.Equal(stMin.Body.Bytes(), stMin2.Body.Bytes()) {
		t.Fatal("expected deterministic pseudo-random stream across calls")
	}
	// Verify stream is non-compressible under DEFLATE.
	var compBuf bytes.Buffer
	zw, err := flate.NewWriter(&compBuf, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = zw.Write(stMin.Body.Bytes())
	_ = zw.Close()
	if compBuf.Len() < (stMin.Body.Len()*98)/100 {
		t.Fatalf("speed-test payload compressed too much (%d < 98%% of %d)", compBuf.Len(), stMin.Body.Len())
	}

	stMax := e.do(http.MethodGet, "/api/v1/player/speed-test?bytes=99999999", "", e.owner)
	if stMax.Code != http.StatusOK || stMax.Body.Len() != 8388608 {
		t.Fatalf("clamped max speed-test len=%d, want 8388608", stMax.Body.Len())
	}

	// 2. Per-show preferences (user_show_prefs) + kid allowlist isolation.
	var adultShowID, kidShowID int64
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at) VALUES ('tv', 'Adult Drama', 2025, 1, ?, ?) RETURNING id`,
		now, now,
	).Scan(&adultShowID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at) VALUES ('tv', 'Kids Cartoon', 2025, 1, ?, ?) RETURNING id`,
		now, now,
	).Scan(&kidShowID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db.Main.ExecContext(ctx,
		`INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) VALUES (?, ?, ?)`,
		e.kidID, kidShowID, now,
	); err != nil {
		t.Fatal(err)
	}

	// Kid blocked from reading or writing prefs on unapproved show, allowed on approved show.
	if r := e.do(http.MethodGet, fmt.Sprintf("/api/v1/player/show-prefs?title_id=%d", adultShowID), "", e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid GET unapproved show-prefs = %d, want 403", r.Code)
	}
	if r := e.do(http.MethodPut, "/api/v1/player/show-prefs", fmt.Sprintf(`{"title_id":%d,"audio_lang":"eng"}`, adultShowID), e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid PUT unapproved show-prefs = %d, want 403", r.Code)
	}
	if r := e.do(http.MethodPut, "/api/v1/player/show-prefs", fmt.Sprintf(`{"title_id":%d,"audio_lang":"jpn","playback_speed":1.25,"audio_boost":"dialogue"}`, kidShowID), e.kid); r.Code != http.StatusOK {
		t.Fatalf("kid PUT approved show-prefs = %d: %s", r.Code, r.Body.String())
	}

	// Member default GET returns exists=false, playback_speed=1.0, audio_boost="off".
	defRec := e.do(http.MethodGet, fmt.Sprintf("/api/v1/player/show-prefs?title_id=%d", adultShowID), "", e.member)
	if defRec.Code != http.StatusOK {
		t.Fatalf("member GET default show-prefs = %d: %s", defRec.Code, defRec.Body.String())
	}
	var defPrefs userShowPrefs
	if err := json.Unmarshal(defRec.Body.Bytes(), &defPrefs); err != nil {
		t.Fatal(err)
	}
	if defPrefs.Exists || defPrefs.PlaybackSpeed != 1.0 || defPrefs.AudioBoost != "off" || defPrefs.AudioTrack != -1 {
		t.Fatalf("unexpected default show prefs: %+v", defPrefs)
	}

	// Upsert with playback_speed > 2.0 clamps to 2.0; < 0.5 clamps to 0.5; invalid audio_boost returns 400.
	if r := e.do(http.MethodPut, "/api/v1/player/show-prefs",
		fmt.Sprintf(`{"title_id":%d,"audio_boost":"loudness_hack"}`, adultShowID), e.member); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid audio_boost = %d, want 400", r.Code)
	}

	putHigh := e.do(http.MethodPut, "/api/v1/player/show-prefs",
		fmt.Sprintf(`{"title_id":%d,"audio_lang":"jpn","audio_track":2,"subtitle_key":"ext:en.srt","subtitle_lang":"eng","playback_speed":3.5,"audio_boost":"night"}`, adultShowID),
		e.member)
	if putHigh.Code != http.StatusOK {
		t.Fatalf("PUT show-prefs = %d: %s", putHigh.Code, putHigh.Body.String())
	}
	var saved userShowPrefs
	if err := json.Unmarshal(putHigh.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Exists || saved.PlaybackSpeed != 2.0 || saved.AudioBoost != "night" || saved.AudioLang != "jpn" || saved.AudioTrack != 2 || saved.SubtitleKey != "ext:en.srt" {
		t.Fatalf("unexpected saved show-prefs: %+v", saved)
	}

	// Update playback_speed < 0.5 clamps to 0.5, and owner's prefs for same show stay isolated.
	putLow := e.do(http.MethodPut, "/api/v1/player/show-prefs",
		fmt.Sprintf(`{"title_id":%d,"audio_lang":"eng","audio_track":0,"playback_speed":0.2,"audio_boost":"dialogue"}`, adultShowID),
		e.member)
	if putLow.Code != http.StatusOK {
		t.Fatalf("PUT clamped low show-prefs = %d: %s", putLow.Code, putLow.Body.String())
	}
	getMember := e.do(http.MethodGet, fmt.Sprintf("/api/v1/player/show-prefs?title_id=%d", adultShowID), "", e.member)
	if err := json.Unmarshal(getMember.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.PlaybackSpeed != 0.5 || saved.AudioBoost != "dialogue" || saved.AudioLang != "eng" {
		t.Fatalf("unexpected updated show-prefs: %+v", saved)
	}

	getOwner := e.do(http.MethodGet, fmt.Sprintf("/api/v1/player/show-prefs?title_id=%d", adultShowID), "", e.owner)
	var ownerPrefs userShowPrefs
	if err := json.Unmarshal(getOwner.Body.Bytes(), &ownerPrefs); err != nil {
		t.Fatal(err)
	}
	if ownerPrefs.Exists {
		t.Fatalf("owner show-prefs should be isolated from member, got %+v", ownerPrefs)
	}
}
