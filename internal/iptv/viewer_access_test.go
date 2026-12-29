package iptv

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The logo relay hands viewers real images only, from this instance, and honours the kids filter.
func TestServeLogoRelaysOnlyImagesAndHonoursKidsFilter(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 32)...)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "provider=1")
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(png)
		case "/page.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("<html><script>alert(1)</script></html>"))
		case "/vector.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		case "/huge.png":
			_, _ = w.Write(png)
			_, _ = w.Write(bytes.Repeat([]byte{0}, maxLogoBytes))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	var m3u strings.Builder
	m3u.WriteString("#EXTM3U\n")
	names := []string{"ok.png", "page.png", "vector.svg", "huge.png", "missing.png"}
	for _, n := range names {
		m3u.WriteString(`#EXTINF:-1 tvg-logo="` + up.URL + "/" + n + `",` + n + "\n" + up.URL + "/" + n + ".ts\n")
	}
	// A channel of a public provider whose logo points at this machine.
	m3u.WriteString(`#EXTINF:-1 tvg-logo="` + up.URL + `/ok.png",inward` + "\nhttp://203.0.113.5/inward.ts\n")
	m3u.WriteString("#EXTINF:-1,nologo\nhttp://tv.example/none.ts\n")
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", Content: m3u.String(), Filename: "p.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	chans, _ := svc.ListChannels(ctx, ChannelFilter{})
	ids := map[string]int64{}
	for _, c := range chans {
		ids[c.Name] = c.ID
	}
	serve := func(id int64, kidsOnly bool) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		svc.ServeLogo(rec, httptest.NewRequest("GET", LogoPath(id), nil), id, kidsOnly)
		return rec
	}
	ok := serve(ids["ok.png"], false)
	if ok.Code != http.StatusOK || ok.Header().Get("Content-Type") != "image/png" || !bytes.Equal(ok.Body.Bytes(), png) {
		t.Fatalf("image relay: %d %q", ok.Code, ok.Header().Get("Content-Type"))
	}
	if ok.Header().Get("Set-Cookie") != "" || ok.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("logo response headers wrong: %v", ok.Header())
	}
	if got := serve(ids["inward"], false); got.Code == http.StatusOK {
		t.Fatalf("a public provider's logo that points at this machine must not be relayed, got %d", got.Code)
	}
	for _, n := range []string{"page.png", "vector.svg", "huge.png", "missing.png", "nologo"} {
		if rec := serve(ids[n], false); rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
			t.Errorf("%s: expected an empty 404, got %d with %d bytes", n, rec.Code, rec.Body.Len())
		}
	}
	if rec := serve(ids["ok.png"], true); rec.Code != http.StatusNotFound {
		t.Errorf("a kid must not fetch the logo of a channel that is not kid-safe, got %d", rec.Code)
	}
}

func TestViewerSlotsLimitConcurrentViewers(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	v := NewViewerSlots()
	v.Now = func() time.Time { return now }

	relA, ok := v.Acquire("a", 1)
	if !ok {
		t.Fatal("first viewer must get a slot")
	}
	if _, ok := v.Acquire("b", 1); ok {
		t.Fatal("second viewer must be refused while the only slot is taken")
	}
	relA2, ok := v.Acquire("a", 1)
	if !ok {
		t.Fatal("a second request of the same viewer shares their slot")
	}
	relA(false)
	relA(false) // releasing twice must not free someone else's request
	if _, ok := v.Acquire("b", 1); ok {
		t.Fatal("slot must stay taken while the viewer still has a request in flight")
	}
	relA2(false)
	relB, ok := v.Acquire("b", 1)
	if !ok {
		t.Fatal("a continuous stream frees its slot as soon as it ends")
	}

	// Segmented playback: the slot lingers between requests, then expires.
	relB(true)
	if _, ok := v.Acquire("c", 1); ok {
		t.Fatal("slot must linger between a viewer's segment requests")
	}
	if v.InUse() != 1 {
		t.Fatalf("InUse = %d, want 1", v.InUse())
	}
	now = now.Add(v.Linger + time.Second)
	if v.InUse() != 0 {
		t.Fatalf("InUse after linger = %d, want 0", v.InUse())
	}
	relC, ok := v.Acquire("c", 1)
	if !ok {
		t.Fatal("slot must free once the linger has passed")
	}
	relC(false)

	if _, ok := v.Acquire("d", 0); ok {
		t.Fatal("a limit of zero admits nobody")
	}
	rel1, ok1 := v.Acquire("e", 2)
	rel2, ok2 := v.Acquire("f", 2)
	if _, ok3 := v.Acquire("g", 2); !ok1 || !ok2 || ok3 {
		t.Fatalf("limit of two: got %v %v %v", ok1, ok2, ok3)
	}
	rel1(false)
	rel2(false)
}
