package api

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// useSlowProber puts an ffprobe first in PATH that takes a moment to answer and logs when it starts and ends.
func useSlowProber(t *testing.T) (logPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the prober")
	}
	bin := t.TempDir()
	logPath = filepath.Join(bin, "runs.log")
	script := "#!/bin/sh\necho start >> '" + logPath + "'\nsleep 0.3\n" +
		`echo '{"format":{"duration":"60"},"streams":[{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}'` +
		"\necho end >> '" + logPath + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "ffprobe"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func TestPlayerTracksReadsOnlyAFewFilesAtOnce(t *testing.T) {
	logPath := useSlowProber(t)
	_, ts, memberCookie, mediaDir := newCapTestServer(t)

	const files = 12
	for i := 0; i < files; i++ {
		if err := os.WriteFile(filepath.Join(mediaDir, fmt.Sprintf("movie%d.mkv", i)), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < files; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/player/tracks?path=movie%d.mkv", ts.URL, i), nil)
			req.AddCookie(memberCookie)
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Errorf("tracks request %d: %v", i, err)
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "subrip") {
				t.Errorf("tracks request %d = %d %s, want its subtitle track", i, resp.StatusCode, body)
			}
		}()
	}
	wg.Wait()

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	running, most := 0, 0
	for _, line := range strings.Fields(string(raw)) {
		if line == "start" {
			running++
		} else {
			running--
		}
		most = max(most, running)
	}
	if most > cap(trackProbeSlots) {
		t.Fatalf("%d files were being read at the same time for one member, want at most %d", most, cap(trackProbeSlots))
	}
}

func TestPlayerTracksAsksToRetryWhenBusyAndReturnsItsSlot(t *testing.T) {
	useSlowProber(t)
	_, ts, memberCookie, mediaDir := newCapTestServer(t)
	if err := os.WriteFile(filepath.Join(mediaDir, "movie.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	wait := trackProbeWait
	trackProbeWait = 20 * time.Millisecond
	t.Cleanup(func() { trackProbeWait = wait })

	get := func() *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/tracks?path=movie.mkv", nil)
		req.AddCookie(memberCookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}

	for i := 0; i < cap(trackProbeSlots); i++ {
		trackProbeSlots <- struct{}{}
	}
	busy := get()
	for i := 0; i < cap(trackProbeSlots); i++ {
		<-trackProbeSlots
	}
	if busy.StatusCode != http.StatusTooManyRequests || busy.Header.Get("Retry-After") == "" {
		t.Fatalf("tracks while busy = %d, Retry-After %q; want 429 with a retry time", busy.StatusCode, busy.Header.Get("Retry-After"))
	}

	// One more request than there are slots: each must give its slot back.
	for i := 0; i <= cap(trackProbeSlots); i++ {
		if resp := get(); resp.StatusCode != http.StatusOK {
			t.Fatalf("tracks request %d after the busy spell = %d, want 200", i, resp.StatusCode)
		}
	}
}
