package iptv

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every short entry of a playlist is completed with the playlist's own address, so a long address
// multiplies the size of a small playlist.
func TestRewriteStopsWhenCompletedAddressesPassTheLimit(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("http://tv.example/" + strings.Repeat("a", 100<<10) + "/index.m3u8")
	const entries = 500
	for name, body := range map[string]string{
		"one tag with many addresses": "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128" + strings.Repeat(`,URI="k"`, entries) + "\n#EXTINF:1,\ns.ts\n",
		"tags held for an address":    "#EXTM3U\n#EXTINF:1,\n" + strings.Repeat("#EXT-X-KEY:METHOD=AES-128,URI=\"k\"\n", entries),
	} {
		calls := 0
		out := svc.rewriteHLSWithMapper([]byte(body), base, 7, base.String(), func(_ *url.URL, sealed string) string {
			calls++
			return sealed
		})
		if out != nil {
			t.Errorf("%s: an oversized playlist was passed on (%d bytes)", name, len(out))
		}
		if calls > entries/2 {
			t.Errorf("%s: %d of %d addresses were built before stopping", name, calls, entries)
		}
	}
}

func TestRecorderRefusesAPlaylistThatGrowsPastTheLimit(t *testing.T) {
	svc, _ := newTestService(t)
	var fetched atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched.Add(1)
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write([]byte("S"))
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL + "/" + strings.Repeat("a", 50<<10) + "/index.m3u8")
	body := "#EXTM3U\n#EXT-X-TARGETDURATION:1\n" + strings.Repeat("#EXTINF:1,\ns.ts\n", 500) + "#EXT-X-ENDLIST\n"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := svc.DVR().pumpHLSPlaylist(ctx, base, []byte(body), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("recording from an oversized playlist: err=%v, want it refused", err)
	}
	if n := fetched.Load(); n != 0 {
		t.Errorf("%d segments of the refused playlist were fetched", n)
	}
}

func TestProviderRepliesWithHugeHeadersAreRefused(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Filler", strings.Repeat("a", 512<<10))
	}))
	defer up.Close()
	resp, err := newHTTPClient(10*time.Second, 5*time.Second).Get(up.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a reply with half a megabyte of headers was accepted")
	}
}
