package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeMediaTools puts small stand-ins for ffprobe and ffmpeg first on PATH.
func fakeMediaTools(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ffprobe", `cat <<'EOF'
{"format":{"format_name":"matroska,webm","duration":"60","bit_rate":"1000000"},
"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":640,"height":360,"pix_fmt":"yuv420p","profile":"High","level":30,"avg_frame_rate":"24/1","r_frame_rate":"24/1"},
{"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"sample_rate":"48000"}]}
EOF
`)
	write("ffmpeg", `for last; do :; done
case "$last" in
*.m3u8)
	d=$(dirname "$last")
	for f in init.mp4 seg_00000.m4s seg_00001.m4s seg_00000.ts seg_00001.ts; do echo data > "$d/$f"; done
	printf '#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n#EXT-X-MAP:URI="init.mp4"\n#EXTINF:4.0,\nseg_00000.m4s\n#EXTINF:4.0,\nseg_00001.m4s\n#EXT-X-ENDLIST\n' > "$last"
	;;
*) echo moviebytes ;;
esac
`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func (e *mediaHealthTestEnv) addFilm(rel string) {
	e.t.Helper()
	full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("film"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *mediaHealthTestEnv) setMemberBedtime(start, end time.Time) {
	e.t.Helper()
	cfg := fmt.Sprintf(`{"enabled":true,"start_hhmm":"%s","end_hhmm":"%s","tz":"UTC"}`,
		start.UTC().Format("15:04"), end.UTC().Format("15:04"))
	if _, err := e.s.db.Main.Exec("UPDATE users SET curfew_json = ? WHERE username = 'alice'", cfg); err != nil {
		e.t.Fatal(err)
	}
}

func TestHLSSegmentsStopAtBedtime(t *testing.T) {
	fakeMediaTools(t)
	e := newMediaHealthTestEnv(t)
	e.addFilm("Movies/Film (2020)/Film.mkv")

	rec := e.do(http.MethodPost, "/api/v1/player/hls/start", `{"path":"Movies/Film (2020)/Film.mkv"}`, e.member)
	if rec.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	var started struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.Session.ID == "" {
		t.Fatalf("session: %v %s", err, rec.Body.String())
	}
	seg := "/api/v1/player/hls/" + started.Session.ID + "/seg_00001.m4s"
	if rec := e.do(http.MethodGet, seg, "", e.member); rec.Code != http.StatusOK {
		t.Fatalf("segment before bedtime = %d %s", rec.Code, rec.Body.String())
	}

	now := time.Now()
	e.setMemberBedtime(now.Add(-time.Hour), now.Add(2*time.Hour))
	if rec := e.do(http.MethodGet, seg, "", e.member); rec.Code != http.StatusForbidden {
		t.Fatalf("segment after bedtime = %d, want 403", rec.Code)
	}
	if n := len(e.s.liveTranscode.ListActiveSessions()); n != 0 {
		t.Fatalf("%d sessions still running after bedtime", n)
	}
}

// bedtimeClock reads as before bedtime once, then as past bedtime.
type bedtimeClock struct {
	context.Context
	before, after time.Time
	reads         *atomic.Int32
}

func (c bedtimeClock) Value(key any) any {
	if key == (curfewClockKey{}) {
		if c.reads.Add(1) == 1 {
			return c.before
		}
		return c.after
	}
	return c.Context.Value(key)
}

func TestLiveStreamStopsAtBedtime(t *testing.T) {
	fakeMediaTools(t)
	e := newMediaHealthTestEnv(t)
	e.addFilm("Movies/Film (2020)/Film.mkv")
	bedtime := time.Date(2026, 1, 5, 20, 0, 0, 0, time.UTC)
	e.setMemberBedtime(bedtime, bedtime.Add(10*time.Hour))

	stream := func(after time.Time) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/player/transcode?force=1&path="+url.QueryEscape("Movies/Film (2020)/Film.mkv"), nil)
		req.AddCookie(e.member)
		req = req.WithContext(bedtimeClock{Context: req.Context(), before: bedtime.Add(-time.Minute), after: after, reads: new(atomic.Int32)})
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := stream(bedtime.Add(-time.Minute)); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("before bedtime = %d with %d bytes, want the film: %s", rec.Code, rec.Body.Len(), rec.Body.String())
	}
	if rec := stream(bedtime.Add(time.Minute)); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "moviebytes") {
		t.Fatalf("film kept playing past bedtime: %d %q", rec.Code, rec.Body.String())
	}
}
