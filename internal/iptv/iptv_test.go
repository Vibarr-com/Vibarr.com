package iptv

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// ── M3U ──────────────────────────────────────────────────────────────────────

const sampleM3U = "\uFEFF#EXTM3U x-tvg-url=\"http://epg.example/guide.xml\"\r\n" +
	`#EXTINF:-1 tvg-id="news.one" tvg-name="News One" tvg-logo="http://logo.example/n1.png" tvg-chno="101" group-title="News, Weather",News One HD` + "\r\n" +
	"#EXTVLCOPT:http-user-agent=Foo\r\n" +
	"http://stream.example/live/alice/s3cret/101.ts\r\n" +
	"\r\n" +
	`#EXTINF:0 tvg-id='kids.fun' channel-number=7 group-title='Kids',Fun, Cartoons & More` + "\n" +
	"https://stream.example/kids/fun.m3u8\n" +
	"#EXTINF:-1,Bare Title\n" +
	"#EXTGRP:Sports\n" +
	"http://stream.example/sports.ts\n" +
	"http://stream.example/no-extinf/channel9.ts\n"

func TestParseM3U(t *testing.T) {
	chans, err := ParseM3U(strings.NewReader(sampleM3U))
	if err != nil {
		t.Fatalf("ParseM3U: %v", err)
	}
	if len(chans) != 4 {
		t.Fatalf("expected 4 channels, got %d: %+v", len(chans), chans)
	}
	c := chans[0]
	if c.TvgID != "news.one" || c.TvgName != "News One" || c.Name != "News One HD" || c.Number != "101" ||
		c.GroupTitle != "News, Weather" || c.LogoURL != "http://logo.example/n1.png" ||
		c.StreamURL != "http://stream.example/live/alice/s3cret/101.ts" {
		t.Fatalf("channel 0 mismatch: %+v", c)
	}
	if chans[1].TvgID != "kids.fun" || chans[1].Number != "7" || chans[1].GroupTitle != "Kids" || chans[1].Name != "Fun, Cartoons & More" {
		t.Fatalf("channel 1 mismatch: %+v", chans[1])
	}
	if chans[2].Name != "Bare Title" || chans[2].GroupTitle != "Sports" {
		t.Fatalf("channel 2 mismatch (EXTGRP fallback): %+v", chans[2])
	}
	if chans[3].Name != "channel9.ts" || chans[3].StreamURL != "http://stream.example/no-extinf/channel9.ts" {
		t.Fatalf("channel 3 mismatch (no EXTINF): %+v", chans[3])
	}
}

func TestParseM3UEmpty(t *testing.T) {
	if _, err := ParseM3U(strings.NewReader("#EXTM3U\n#EXTINF:-1,Only metadata\n")); !errors.Is(err, ErrNotM3U) {
		t.Fatalf("expected ErrNotM3U, got %v", err)
	}
}

// ── XMLTV ────────────────────────────────────────────────────────────────────

var testNow = time.Date(2026, 12, 11, 12, 10, 0, 0, time.UTC)

func sampleXMLTV() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE tv SYSTEM "xmltv.dtd">
<tv generator-info-name="test">
  <channel id="news.one"><display-name lang="fr">Nouvelles Un</display-name><display-name lang="en">News One</display-name></channel>
  <channel id="kids.fun"><display-name>Fun Cartoons</display-name></channel>
  <channel id="other.id"><display-name>Sports Central HD</display-name></channel>
  <programme start="20261211110000 +0000" stop="20261211123000 +0000" channel="news.one">
    <title lang="en">Midday News</title><sub-title>Top stories</sub-title><desc>Headlines &amp; weather.</desc><category>News</category>
  </programme>
  <programme start="20261211083000 -0500" stop="20261211093000 -0500" channel="news.one">
    <title>Afternoon Report</title>
  </programme>
  <programme start="20261211153000+0100" stop="20261211163000+0100" channel="news.one">
    <title>Evening Desk</title>
  </programme>
  <programme start="20261201000000 +0000" stop="20261201010000 +0000" channel="news.one"><title>Ancient</title></programme>
  <programme start="20261220000000 +0000" stop="20261220010000 +0000" channel="news.one"><title>Far Future</title></programme>
  <programme start="20261211120000" channel="kids.fun"><title>Open Ended</title></programme>
  <programme start="20261211124500" stop="20261211131500" channel="kids.fun"><title>Next Toon</title></programme>
  <programme start="20261211120000 +0000" stop="20261211130000 +0000" channel="other.id"><title>Match Day</title></programme>
</tv>`
}

func TestParseXMLTVPlain(t *testing.T) {
	progs, err := ParseXMLTV(strings.NewReader(sampleXMLTV()), testNow)
	if err != nil {
		t.Fatalf("ParseXMLTV: %v", err)
	}
	titles := map[string]ParsedProgram{}
	for _, p := range progs {
		titles[p.Title] = p
	}
	for _, gone := range []string{"Ancient", "Far Future"} {
		if _, ok := titles[gone]; ok {
			t.Errorf("%q should be outside the [now-2h, now+48h] window", gone)
		}
	}
	mid := titles["Midday News"]
	if mid.ChannelName != "News One" || mid.Subtitle != "Top stories" || mid.Description != "Headlines & weather." || mid.Category != "News" {
		t.Fatalf("Midday News fields wrong: %+v", mid)
	}
	if want := time.Date(2026, 12, 11, 13, 30, 0, 0, time.UTC); !titles["Afternoon Report"].Start.Equal(want) {
		t.Fatalf("-0500 offset: got %v want %v", titles["Afternoon Report"].Start, want)
	}
	if want := time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC); !titles["Evening Desk"].Start.Equal(want) {
		t.Fatalf("+0100 offset: got %v want %v", titles["Evening Desk"].Start, want)
	}
	oe := titles["Open Ended"]
	if want := time.Date(2026, 12, 11, 12, 45, 0, 0, time.UTC); !oe.End.Equal(want) {
		t.Fatalf("missing stop should end at next program start: got %v", oe.End)
	}
	if len(progs) != 6 {
		t.Fatalf("expected 6 programs in window, got %d", len(progs))
	}
}

func TestParseXMLTVGzipAndCaps(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(sampleXMLTV()))
	_ = zw.Close()
	progs, err := ParseXMLTV(bytes.NewReader(buf.Bytes()), testNow)
	if err != nil {
		t.Fatalf("gzip ParseXMLTV: %v", err)
	}
	if len(progs) != 6 {
		t.Fatalf("expected 6 programs from gzip, got %d", len(progs))
	}
	// Decompressed cap is enforced (gzip bomb guard).
	if _, err := parseXMLTVCapped(bytes.NewReader(buf.Bytes()), testNow, 100); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge for capped decompression, got %v", err)
	}
	if _, err := ParseXMLTV(strings.NewReader(`<html><body>nope</body></html>`), testNow); err == nil {
		t.Fatalf("expected error for non-XMLTV document")
	}
}

func TestParseXMLTVLatin1(t *testing.T) {
	doc := []byte("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><tv><programme start=\"20261211120000 +0000\" stop=\"20261211130000 +0000\" channel=\"c\"><title>Caf\xe9</title></programme></tv>")
	progs, err := ParseXMLTV(bytes.NewReader(doc), testNow)
	if err != nil || len(progs) != 1 || progs[0].Title != "Café" {
		t.Fatalf("latin1 decode failed: %v %+v", err, progs)
	}
}

func TestParseXMLTVTime(t *testing.T) {
	cases := []struct {
		in   string
		want time.Time
		ok   bool
	}{
		{"20261211143000 +0000", time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), true},
		{"20261211143000 -0500", time.Date(2026, 12, 11, 19, 30, 0, 0, time.UTC), true},
		{"20261211143000+0530", time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), true},
		{"20261211143000 +01:00", time.Date(2026, 12, 11, 13, 30, 0, 0, time.UTC), true},
		{"202612111430 +0000", time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), true},
		{"20261211143000", time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), true},
		{"20261211", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), true},
		{"20261211143000 Z", time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), true},
		{"", time.Time{}, false},
		{"2026-12-11", time.Time{}, false},
		{"20261211143000 +9999", time.Time{}, false},
	}
	for _, c := range cases {
		got, err := ParseXMLTVTime(c.in)
		if c.ok && (err != nil || !got.Equal(c.want)) {
			t.Errorf("%q: got %v, %v; want %v", c.in, got, err, c.want)
		}
		if !c.ok && err == nil {
			t.Errorf("%q: expected error, got %v", c.in, got)
		}
	}
}

// ── Redaction & sanitizing ───────────────────────────────────────────────────

func TestRedactURL(t *testing.T) {
	cases := []struct {
		in       string
		mustNot  []string
		contains []string
	}{
		{"http://alice:s3cret@iptv.example:8080/get.php?username=alice&password=s3cret&type=m3u_plus",
			[]string{"alice", "s3cret"}, []string{"iptv.example:8080", "type=m3u_plus", "username=" + maskToken}},
		{"http://iptv.example/live/bob/hunter2/12345.ts", []string{"bob", "hunter2"}, []string{"/live/", "12345.ts"}},
		{"http://iptv.example:8000/bob/hunter2/12345", []string{"bob", "hunter2"}, []string{"12345"}},
		{"https://cdn.example/hls/abcdef0123456789abcdef0123456789/index.m3u8?token=xyz&tz=1",
			[]string{"abcdef0123456789abcdef0123456789", "xyz"}, []string{"index.m3u8", "tz=1"}},
		{"https://epg.example/guide.xml.gz", nil, []string{"https://epg.example/guide.xml.gz"}},
	}
	for _, c := range cases {
		got := RedactURL(c.in)
		for _, bad := range c.mustNot {
			if strings.Contains(got, bad) {
				t.Errorf("RedactURL(%q) = %q still contains %q", c.in, got, bad)
			}
		}
		for _, want := range c.contains {
			if !strings.Contains(got, want) {
				t.Errorf("RedactURL(%q) = %q missing %q", c.in, got, want)
			}
		}
	}
	if RedactURL("") != "" || RedactURL("not a url") != maskToken {
		t.Fatalf("empty/invalid redaction wrong")
	}
}

func TestValidateURLAndSanitize(t *testing.T) {
	for _, bad := range []string{"file:///etc/passwd", "javascript:alert(1)", "ftp://x/y", "http://", "//host/x", "http://a b/"} {
		if _, err := ValidateURL(bad); err == nil {
			t.Errorf("ValidateURL(%q) should fail", bad)
		}
	}
	for _, good := range []string{"http://host/x.m3u", "HTTPS://host:8443/a?b=c"} {
		if _, err := ValidateURL(good); err != nil {
			t.Errorf("ValidateURL(%q): %v", good, err)
		}
	}
	cases := map[string]string{
		"../../etc/passwd":    "passwd",
		`..\..\windows\x.m3u`: "x.m3u",
		".hidden.xml":         "hidden.xml",
		"my list (1).m3u8":    "my_list__1_.m3u8",
		"":                    "upload",
		"/":                   "upload",
		"guide\x00.xml.gz":    "guide_.xml.gz",
	}
	for in, want := range cases {
		if got := SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

// ── Service (SQLite) ─────────────────────────────────────────────────────────

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm, dir)
	svc.Now = func() time.Time { return testNow }
	svc.FFmpegPath = func() string { return "" }
	return svc, dir
}

func gz(s string) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return buf.Bytes()
}

func newUpstream(t *testing.T, playlist *atomic.Value) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/get.php", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("password") != "s3cret" {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, playlist.Load().(string))
	})
	mux.HandleFunc("/epg.xml.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz(sampleXMLTV()))
	})
	mux.HandleFunc("/huge.m3u", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\n")
		chunk := bytes.Repeat([]byte("#EXTVLCOPT:padding-padding-padding-padding-padding-padding\n"), 1024)
		for written := 0; written <= int(MaxPlaylistBytes); written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func playlistBody(host string) string {
	return "#EXTM3U\n" +
		`#EXTINF:-1 tvg-id="news.one" group-title="News",News One HD` + "\n" + host + "/live/alice/s3cret/101.ts\n" +
		`#EXTINF:-1 tvg-id="kids.fun" group-title="Kids",Fun Cartoons` + "\n" + host + "/kids/fun.m3u8\n" +
		`#EXTINF:-1 group-title="Sports",Sports Central` + "\n" + host + "/sports.ts\n" +
		`#EXTINF:-1 group-title="Bad",Local File` + "\n" + "file:///etc/passwd\n"
}

func boolPtr(b bool) *bool    { return &b }
func strPtr(s string) *string { return &s }

func TestServiceSyncChannelsEPGAndKids(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	var body atomic.Value
	up := newUpstream(t, &body)
	body.Store(playlistBody(up.URL))

	srcURL := up.URL + "/get.php?username=alice&password=s3cret&type=m3u_plus"
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Home", URL: srcURL})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if strings.Contains(pl.RedactedURL, "s3cret") || !pl.HasURL || pl.SourceType != "url" {
		t.Fatalf("playlist view leaks or is wrong: %+v", pl)
	}
	raw, _ := json.Marshal(pl)
	if strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), `"url":`) {
		t.Fatalf("playlist JSON leaks raw URL: %s", raw)
	}

	res, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	if res.Count != 3 || res.Added != 3 || res.Skipped != 1 {
		t.Fatalf("unexpected sync result: %+v", res)
	}

	epg, err := svc.CreateEPGSource(ctx, SourceInput{Name: "Guide", URL: up.URL + "/epg.xml.gz"})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	eres, err := svc.SyncEPG(ctx, epg.ID)
	if err != nil {
		t.Fatalf("SyncEPG: %v", err)
	}
	if eres.Count != 6 {
		t.Fatalf("expected 6 programs, got %+v", eres)
	}

	all, err := svc.ListChannels(ctx, ChannelFilter{ShowSource: true})
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 channels, got %d", len(all))
	}
	byName := map[string]Channel{}
	for _, c := range all {
		byName[c.Name] = c
		if strings.Contains(c.RedactedURL, "s3cret") {
			t.Fatalf("channel redacted_url leaks credential: %s", c.RedactedURL)
		}
		js, _ := json.Marshal(c)
		if strings.Contains(string(js), "s3cret") || strings.Contains(string(js), "stream_url") {
			t.Fatalf("channel JSON leaks upstream: %s", js)
		}
	}
	news := byName["News One HD"]
	if news.OnNow == nil || news.OnNow.Title != "Midday News" {
		t.Fatalf("OnNow by tvg-id wrong: %+v", news.OnNow)
	}
	if news.UpNext == nil || news.UpNext.Title != "Afternoon Report" {
		t.Fatalf("UpNext wrong: %+v", news.UpNext)
	}
	kids := byName["Fun Cartoons"]
	if kids.OnNow == nil || kids.OnNow.Title != "Open Ended" || kids.UpNext == nil || kids.UpNext.Title != "Next Toon" {
		t.Fatalf("kids now/next wrong: %+v / %+v", kids.OnNow, kids.UpNext)
	}
	sports := byName["Sports Central"]
	if sports.OnNow == nil || sports.OnNow.Title != "Match Day" {
		t.Fatalf("OnNow by normalized display-name wrong: %+v", sports.OnNow)
	}

	// Filters.
	if got, _ := svc.ListChannels(ctx, ChannelFilter{Group: "news"}); len(got) != 1 || got[0].Name != "News One HD" {
		t.Fatalf("group filter wrong: %+v", got)
	}
	if got, _ := svc.ListChannels(ctx, ChannelFilter{Query: "cartoon"}); len(got) != 1 {
		t.Fatalf("query filter wrong: %+v", got)
	}
	if got, _ := svc.ListChannels(ctx, ChannelFilter{Query: "%"}); len(got) != 0 {
		t.Fatalf("LIKE wildcard must be escaped, got %d", len(got))
	}

	// Kids see nothing until a channel is flagged kid_safe.
	if got, _ := svc.ListChannels(ctx, ChannelFilter{KidsOnly: true}); len(got) != 0 {
		t.Fatalf("kids should see 0 channels by default, got %d", len(got))
	}
	if _, err := svc.GetChannelForStream(ctx, kids.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("kid stream of non kid-safe channel must be hidden, got %v", err)
	}
	upd, err := svc.UpdateChannel(ctx, kids.ID, ChannelUpdate{KidSafe: boolPtr(true)})
	if err != nil || !upd.KidSafe {
		t.Fatalf("UpdateChannel kid_safe: %v %+v", err, upd)
	}
	kidList, _ := svc.ListChannels(ctx, ChannelFilter{KidsOnly: true, IncludeDisabled: true})
	if len(kidList) != 1 || kidList[0].ID != kids.ID {
		t.Fatalf("kids should see exactly the kid-safe channel: %+v", kidList)
	}
	if tgt, err := svc.GetChannelForStream(ctx, kids.ID, true); err != nil || !strings.HasSuffix(tgt.URL, "/kids/fun.m3u8") {
		t.Fatalf("kid stream target: %v %+v", err, tgt)
	}

	// Disabled channels are hidden from playback (and from kids even with IncludeDisabled).
	if _, err := svc.UpdateChannel(ctx, kids.ID, ChannelUpdate{Enabled: boolPtr(false)}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := svc.GetChannelForStream(ctx, kids.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled channel must not stream, got %v", err)
	}
	if got, _ := svc.ListChannels(ctx, ChannelFilter{KidsOnly: true, IncludeDisabled: true}); len(got) != 0 {
		t.Fatalf("kids must never see disabled channels")
	}
	if got, _ := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true}); len(got) != 3 {
		t.Fatalf("owner management view should include disabled, got %d", len(got))
	}
	if _, err := svc.UpdateChannel(ctx, 99999, ChannelUpdate{Enabled: boolPtr(true)}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing channel, got %v", err)
	}

	// Re-sync keeps per-channel choices and removes vanished entries.
	body.Store(strings.Replace(playlistBody(up.URL), `#EXTINF:-1 group-title="Sports",Sports Central`+"\n"+up.URL+"/sports.ts\n", "", 1))
	res2, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil || res2.Removed != 1 || res2.Updated != 2 || res2.Added != 0 {
		t.Fatalf("re-sync: %v %+v", err, res2)
	}
	again, _ := svc.GetChannel(ctx, kids.ID, ChannelFilter{IncludeDisabled: true})
	if !again.KidSafe || again.Enabled {
		t.Fatalf("re-sync must preserve kid_safe/enabled: %+v", again)
	}

	// Guide.
	g, err := svc.ListGuide(ctx, ChannelFilter{}, 4)
	if err != nil {
		t.Fatalf("ListGuide: %v", err)
	}
	if g.Hours != 4 || g.Start != "2026-12-11T12:00:00Z" || g.End != "2026-12-11T16:00:00Z" || len(g.Channels) != 1 {
		t.Fatalf("guide window/channels wrong: %+v", g)
	}
	if n := len(g.Channels[0].Programs); n != 3 {
		t.Fatalf("expected 3 guide programs for News One, got %d", n)
	}
	if g2, _ := svc.ListGuide(ctx, ChannelFilter{}, 500); g2.Hours != 48 {
		t.Fatalf("hours must clamp to 48, got %d", g2.Hours)
	}

	// PATCH: blank or masked URL keeps the saved secret; a bad scheme is rejected.
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: strPtr("")}); err != nil {
		t.Fatalf("blank url patch: %v", err)
	}
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: strPtr(pl.RedactedURL), Name: strPtr("Renamed")}); err != nil {
		t.Fatalf("masked url patch: %v", err)
	}
	row, _ := svc.getSource(ctx, playlistKind, pl.ID)
	if row.URL != srcURL || row.Name != "Renamed" {
		t.Fatalf("saved URL must be unchanged after blank/masked patch: %+v", row)
	}
	var inErr *InputError
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: strPtr("file:///etc/passwd")}); !errors.As(err, &inErr) {
		t.Fatalf("file:// must be rejected, got %v", err)
	}

	// Failed sync records a redacted error.
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: strPtr(up.URL + "/get.php?username=alice&password=wrongpass")}); err != nil {
		t.Fatalf("patch url: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err == nil {
		t.Fatalf("expected sync failure")
	}
	failed, _ := svc.GetPlaylist(ctx, pl.ID)
	if failed.LastError == "" || strings.Contains(failed.LastError, "wrongpass") {
		t.Fatalf("last_error must be set and redacted: %q", failed.LastError)
	}

	// Deleting cascades channels and programs.
	if err := svc.DeletePlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("DeletePlaylist: %v", err)
	}
	if got, _ := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true}); len(got) != 0 {
		t.Fatalf("channels should cascade-delete")
	}
	if err := svc.DeleteEPGSource(ctx, epg.ID); err != nil {
		t.Fatalf("DeleteEPGSource: %v", err)
	}
	var n int
	_ = svc.db.Cache.QueryRow(`SELECT COUNT(*) FROM iptv_epg_programs`).Scan(&n)
	if n != 0 {
		t.Fatalf("programs should cascade-delete, %d left", n)
	}
}

func TestServiceUploadsAndLimits(t *testing.T) {
	ctx := context.Background()
	svc, dir := newTestService(t)

	// Plain M3U upload with a hostile filename lands inside configDir/iptv.
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Content: "#EXTM3U\n#EXTINF:-1,One\nhttp://h/1.ts\n", Filename: "../../evil.m3u8"})
	if err != nil {
		t.Fatalf("upload playlist: %v", err)
	}
	if pl.SourceType != "upload" || !pl.HasFile || pl.Name != "evil" {
		t.Fatalf("upload view wrong: %+v", pl)
	}
	stored := filepath.Join(dir, "iptv", fmt.Sprintf("playlist-%d.m3u8", pl.ID))
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("expected stored upload at %s: %v", stored, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "evil.m3u8")); err == nil {
		t.Fatalf("upload escaped the config dir")
	}
	if res, err := svc.SyncPlaylist(ctx, pl.ID); err != nil || res.Count != 1 {
		t.Fatalf("sync uploaded playlist: %v %+v", err, res)
	}

	// Base64 gzip XMLTV upload.
	b64 := base64.StdEncoding.EncodeToString(gz(sampleXMLTV()))
	epg, err := svc.CreateEPGSource(ctx, SourceInput{Name: "Up", Content: b64, ContentEncoding: "base64", Filename: "guide.xml.gz"})
	if err != nil {
		t.Fatalf("upload epg: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "iptv", fmt.Sprintf("epg-%d.xml.gz", epg.ID))); err != nil {
		t.Fatalf("expected stored gz epg: %v", err)
	}
	if res, err := svc.SyncEPG(ctx, epg.ID); err != nil || res.Count != 6 {
		t.Fatalf("sync uploaded epg: %v %+v", err, res)
	}
	// Auto-detected base64 (no encoding given) and plain XML both work.
	if _, err := svc.CreateEPGSource(ctx, SourceInput{Content: base64.StdEncoding.EncodeToString([]byte(sampleXMLTV()))}); err != nil {
		t.Fatalf("auto base64 epg: %v", err)
	}
	if _, err := svc.CreateEPGSource(ctx, SourceInput{Content: sampleXMLTV()}); err != nil {
		t.Fatalf("plain epg: %v", err)
	}

	// Replace the upload with a URL: the old file is removed.
	if _, err := svc.UpdateEPGSource(ctx, epg.ID, SourcePatch{URL: strPtr("https://epg.example/g.xml")}); err != nil {
		t.Fatalf("switch to url: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "iptv", fmt.Sprintf("epg-%d.xml.gz", epg.ID))); !os.IsNotExist(err) {
		t.Fatalf("old upload should be removed, stat err=%v", err)
	}

	// Validation.
	var inErr *InputError
	for _, in := range []SourceInput{
		{},
		{URL: "http://a/x.m3u", Content: "#EXTM3U"},
		{URL: "gopher://a/x"},
		{Content: "!!!", ContentEncoding: "base64"},
		{URL: "http://a/x", AutoRefreshHours: func() *int { v := -1; return &v }()},
	} {
		if _, err := svc.CreatePlaylist(ctx, in); !errors.As(err, &inErr) {
			t.Errorf("expected InputError for %+v, got %v", in, err)
		}
	}
	big := strings.Repeat("a", int(MaxPlaylistBytes)+1)
	if _, err := svc.CreatePlaylist(ctx, SourceInput{Content: "#" + big, ContentEncoding: "plain"}); !errors.As(err, &inErr) {
		t.Fatalf("oversized upload must be rejected, got %v", err)
	}

	// Fetched playlists are capped at 25 MiB.
	var body atomic.Value
	body.Store("")
	up := newUpstream(t, &body)
	huge, err := svc.CreatePlaylist(ctx, SourceInput{URL: up.URL + "/huge.m3u"})
	if err != nil {
		t.Fatalf("create huge: %v", err)
	}
	_, err = svc.SyncPlaylist(ctx, huge.ID)
	if err == nil || !strings.Contains(err.Error(), ErrTooLarge.Error()) {
		t.Fatalf("expected size-limit failure, got %v", err)
	}

	// Deleting removes the stored file.
	if err := svc.DeletePlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(stored); !os.IsNotExist(err) {
		t.Fatalf("stored upload should be deleted")
	}
}

func TestCapReader(t *testing.T) {
	data, err := io.ReadAll(newCapReader(strings.NewReader("12345"), 5))
	if err != nil || string(data) != "12345" {
		t.Fatalf("exact-size read should pass: %v %q", err, data)
	}
	if _, err := io.ReadAll(newCapReader(strings.NewReader("123456"), 5)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}

func TestNormalizeAndNowNext(t *testing.T) {
	for in, want := range map[string]string{"CNN HD": "cnn", "C.N.N.": "cnn", "BBC One FHD": "bbcone", "HD": "hd", "Sports 4K": "sports"} {
		if got := NormalizeChannelName(in); got != want {
			t.Errorf("NormalizeChannelName(%q) = %q want %q", in, got, want)
		}
	}
	mk := func(title string, s, e int) *Program {
		st := testNow.Add(time.Duration(s) * time.Minute)
		en := testNow.Add(time.Duration(e) * time.Minute)
		return &Program{Title: title, start: st, end: en}
	}
	cur, next := pickNowNext([]*Program{mk("past", -60, -10), mk("now", -10, 20), mk("next", 20, 50), mk("later", 50, 80)}, testNow)
	if cur == nil || cur.Title != "now" || next == nil || next.Title != "next" {
		t.Fatalf("now/next wrong: %+v %+v", cur, next)
	}
	cur, next = pickNowNext([]*Program{mk("gap-next", 30, 60)}, testNow)
	if cur != nil || next == nil || next.Title != "gap-next" {
		t.Fatalf("gap now/next wrong: %+v %+v", cur, next)
	}
}

// ── Streaming ────────────────────────────────────────────────────────────────

func TestServeStreamHLSRewriteAndSegments(t *testing.T) {
	svc, _ := newTestService(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/live/alice/s3cret/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin?token=abc\"\n#EXTINF:6.0,\nseg1.ts\n#EXTINF:6.0,\nhttps://cdn.example/abs/seg2.ts\n#EXTINF:6.0,\nfile:///etc/passwd\n")
	})
	mux.HandleFunc("/live/alice/s3cret/seg1.ts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = io.WriteString(w, "TSDATA")
	})
	up := httptest.NewServer(mux)
	defer up.Close()

	target := StreamTarget{ID: 7, URL: up.URL + "/live/alice/s3cret/master.m3u8"}
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/api/v1/player/iptv/stream/7", nil), target)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "mpegurl") {
		t.Fatalf("playlist proxy: %d %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	for _, leak := range []string{"s3cret", "alice", "cdn.example", up.Listener.Addr().String(), "file://", "token=abc"} {
		if strings.Contains(out, leak) {
			t.Fatalf("rewritten playlist leaks %q:\n%s", leak, out)
		}
	}
	var segLine string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "7?seg=") {
			segLine = line
			break
		}
	}
	if segLine == "" || !strings.Contains(out, `URI="7?seg=`) {
		t.Fatalf("expected relative proxied URIs:\n%s", out)
	}

	// Follow the first segment token.
	rec2 := httptest.NewRecorder()
	svc.ServeStream(rec2, httptest.NewRequest("GET", "/api/v1/player/iptv/stream/"+segLine, nil), target)
	if rec2.Code != 200 || rec2.Body.String() != "TSDATA" {
		t.Fatalf("segment proxy: %d %q", rec2.Code, rec2.Body.String())
	}
	// Tokens are bound to their channel and tamper-proof.
	rec3 := httptest.NewRecorder()
	svc.ServeStream(rec3, httptest.NewRequest("GET", "/x?"+strings.TrimPrefix(segLine, "7?"), nil), StreamTarget{ID: 8, URL: target.URL})
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("cross-channel token must be rejected, got %d", rec3.Code)
	}
	rec4 := httptest.NewRecorder()
	svc.ServeStream(rec4, httptest.NewRequest("GET", "/x?seg=AAAA"+strings.TrimPrefix(segLine, "7?seg="), nil), target)
	if rec4.Code != http.StatusForbidden {
		t.Fatalf("tampered token must be rejected, got %d", rec4.Code)
	}
}

func TestServeStreamDirectAndRemuxFallback(t *testing.T) {
	svc, _ := newTestService(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-1" {
			w.Header().Set("Content-Range", "bytes 0-1/4")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "MP")
			return
		}
		_, _ = io.WriteString(w, "G\x00LIVE")
	}))
	defer up.Close()

	// ffmpeg unavailable: remux=1 is a clear 503, auto mode falls back to a raw proxy.
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1?remux=1", nil), StreamTarget{ID: 1, URL: up.URL + "/chan.ts"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 without ffmpeg, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1", nil), StreamTarget{ID: 1, URL: up.URL + "/chan.ts"})
	if rec.Code != 200 || rec.Body.String() != "G\x00LIVE" || rec.Header().Get("Content-Type") == "" {
		t.Fatalf("raw proxy: %d %q %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
	}
	// Range requests pass through for MP4.
	req := httptest.NewRequest("GET", "/s/1", nil)
	req.Header.Set("Range", "bytes=0-1")
	rec = httptest.NewRecorder()
	svc.ServeStream(rec, req, StreamTarget{ID: 1, URL: up.URL + "/movie.mp4"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "MP" || rec.Header().Get("Content-Range") != "bytes 0-1/4" {
		t.Fatalf("range proxy: %d %q", rec.Code, rec.Body.String())
	}
	// Invalid schemes never reach the network.
	rec = httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1", nil), StreamTarget{ID: 1, URL: "file:///etc/passwd"})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("file:// stream must be refused, got %d", rec.Code)
	}
}

func TestServeStreamRemuxWithFFmpeg(t *testing.T) {
	ff := defaultFFmpegPath()
	if ff == "" || testing.Short() {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "in.ts")
	gen := execCommand(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=160x120:rate=10", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", "2", "-c:v", "mpeg4", "-c:a", "mp2", "-f", "mpegts", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot generate a test stream: %v %s", err, out)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, src) }))
	defer up.Close()

	svc, _ := newTestService(t)
	svc.FFmpegPath = func() string { return ff }
	rec := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1", nil).WithContext(ctx), StreamTarget{ID: 1, URL: up.URL + "/in.ts"})
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("remux: %d %s", rec.Code, rec.Body.String())
	}
	if b := rec.Body.Bytes(); len(b) < 12 || string(b[4:8]) != "ftyp" {
		t.Fatalf("expected fragmented MP4 output, got %d bytes", len(b))
	}
}

var execCommand = exec.Command

func TestRewriteHLSDropsDanglingTagsForDisallowedURIs(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("https://up.example/live/index.m3u8")
	in := "#EXTM3U\n" +
		"#EXT-X-TARGETDURATION:6\n" +
		"#EXTINF:6.0,\n" +
		"seg1.ts\n" +
		"#EXTINF:6.0,bad\n" +
		"#EXT-X-BYTERANGE:1000@0\n" +
		"\n" +
		"file:///etc/passwd\n" +
		"#EXT-X-DISCONTINUITY\n" +
		"#EXTINF:5.5,\n" +
		"rtmp://evil.example/live\n" +
		"#EXTINF:4.0,\n" +
		"seg3.ts\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=800000\n" +
		"javascript:alert(1)\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1600000\n" +
		"hi/index.m3u8\n" +
		"#EXT-X-ENDLIST\n"
	out := string(svc.rewriteHLS([]byte(in), base, 7))

	for _, bad := range []string{"file://", "rtmp://", "javascript:", "#EXTINF:6.0,bad", "#EXTINF:5.5", "#EXT-X-BYTERANGE", "BANDWIDTH=800000"} {
		if strings.Contains(out, bad) {
			t.Fatalf("rewritten playlist still contains %q:\n%s", bad, out)
		}
	}
	for _, keep := range []string{"#EXTM3U", "#EXT-X-TARGETDURATION:6", "#EXT-X-DISCONTINUITY", "BANDWIDTH=1600000", "#EXT-X-ENDLIST"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("rewritten playlist lost %q:\n%s", keep, out)
		}
	}
	// Every remaining URI-bound tag must be followed (ignoring blank lines) by a proxied URI line.
	lines := strings.Split(out, "\n")
	extinf, uris := 0, 0
	for i, l := range lines {
		if strings.HasPrefix(l, "7?seg=") {
			uris++
		}
		if !isURIBoundTag(l) {
			continue
		}
		if strings.HasPrefix(l, "#EXTINF:") {
			extinf++
		}
		j := i + 1
		for j < len(lines) && (strings.TrimSpace(lines[j]) == "" || isURIBoundTag(lines[j])) {
			j++
		}
		if j >= len(lines) || !strings.HasPrefix(lines[j], "7?seg=") {
			t.Fatalf("dangling %q at line %d:\n%s", l, i, out)
		}
	}
	if extinf != 2 || uris != 3 {
		t.Fatalf("expected 2 #EXTINF and 3 proxied URIs, got %d/%d:\n%s", extinf, uris, out)
	}

	// Trailing tags with no URI after them are passed through untouched.
	tail := string(svc.rewriteHLS([]byte("#EXTM3U\n#EXTINF:6.0,\n"), base, 7))
	if !strings.Contains(tail, "#EXTINF:6.0,") {
		t.Fatalf("trailing tag must be kept:\n%s", tail)
	}
}

func TestChannelFavoritesPersistAndSortFirst(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	m3u := "#EXTM3U\n#EXTINF:-1,Alpha\nhttp://h/a.ts\n#EXTINF:-1,Bravo\nhttp://h/b.ts\n#EXTINF:-1,Charlie\nhttp://h/c.ts\n"
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Fav", Content: m3u, Filename: "fav.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	list, _ := svc.ListChannels(ctx, ChannelFilter{})
	if len(list) != 3 || list[0].Name != "Alpha" || list[0].IsFavorite {
		t.Fatalf("unexpected initial order/favorites: %+v", list)
	}
	var charlie int64
	for _, c := range list {
		if c.Name == "Charlie" {
			charlie = c.ID
		}
	}
	upd, err := svc.UpdateChannel(ctx, charlie, ChannelUpdate{IsFavorite: boolPtr(true)})
	if err != nil || !upd.IsFavorite {
		t.Fatalf("favorite toggle: %v %+v", err, upd)
	}
	list, _ = svc.ListChannels(ctx, ChannelFilter{})
	if list[0].ID != charlie || !list[0].IsFavorite || list[1].Name != "Alpha" {
		t.Fatalf("favorites must sort first: %+v", list)
	}
	if favs, _ := svc.ListChannels(ctx, ChannelFilter{FavoritesOnly: true}); len(favs) != 1 || favs[0].ID != charlie {
		t.Fatalf("favorites filter wrong: %+v", favs)
	}

	// Re-sync (same content) keeps the star on the same channel row.
	res, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil || !res.Unchanged || res.Count != 3 || res.Added != 0 {
		t.Fatalf("re-sync: %v %+v", err, res)
	}
	again, err := svc.GetChannel(ctx, charlie, ChannelFilter{IncludeDisabled: true})
	if err != nil || !again.IsFavorite {
		t.Fatalf("re-sync must preserve is_favorite: %v %+v", err, again)
	}

	// Un-star.
	if upd, err := svc.UpdateChannel(ctx, charlie, ChannelUpdate{IsFavorite: boolPtr(false)}); err != nil || upd.IsFavorite {
		t.Fatalf("unfavorite: %v %+v", err, upd)
	}
	var inErr *InputError
	if _, err := svc.UpdateChannel(ctx, charlie, ChannelUpdate{}); !errors.As(err, &inErr) {
		t.Fatalf("empty update must be an input error, got %v", err)
	}
}
