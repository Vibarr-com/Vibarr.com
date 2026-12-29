package iptv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A provider that serves the playlist as raw gzip bytes (playlist.m3u.gz, no Content-Encoding header)
// must sync like a plain one; XMLTV guides already accept gzip.
func TestSyncPlaylistAcceptsRawGzip(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		for i := 0; i < 200; i++ {
			fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"ch%d\" group-title=\"News\",Channel %d\nhttp://tv.example/live/%d.ts\n", i, i, i)
		}
		_, _ = w.Write(gz(b.String()))
	}))
	defer up.Close()
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "gz", URL: up.URL + "/playlist.m3u.gz"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	res, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("gzip playlist must sync, got: %v", err)
	}
	if res.Count != 200 || res.Added != 200 || res.Skipped != 0 {
		t.Fatalf("expected 200 channels from gzip playlist, got %+v", res)
	}
}

// Providers answer expired accounts / blocked IPs with an HTML page and HTTP 200. That page must never be
// parsed as a playlist: on a re-sync it would replace every channel (and its favourite/hidden flags)
// with whatever link happens to sit on a line of its own.
func TestSyncPlaylistRejectsHTMLPageAndKeepsChannels(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	var body atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer up.Close()
	body.Store("#EXTM3U\n#EXTINF:-1 tvg-id=\"a\",Alpha\n" + up.URL + "/a.ts\n#EXTINF:-1 tvg-id=\"b\",Bravo\n" + up.URL + "/b.ts\n")
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/get.php"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	chans, _ := svc.ListChannels(ctx, ChannelFilter{})
	if len(chans) != 2 {
		t.Fatalf("expected 2 channels, got %d", len(chans))
	}
	if _, err := svc.UpdateChannel(ctx, chans[0].ID, ChannelUpdate{IsFavorite: boolPtr(true)}); err != nil {
		t.Fatalf("favorite: %v", err)
	}

	for name, page := range map[string]string{
		"doctype": "<!DOCTYPE html>\n<html><head><title>Expired</title></head>\n<body>\nRenew here:\n" + up.URL + "/renew?now=1\n</body></html>\n",
		"bare":    "\xEF\xBB\xBF  \n<html>\n<body>\n" + up.URL + "/renew\n</body></html>",
		"xml":     "<?xml version=\"1.0\"?>\n<error>\n" + up.URL + "/x\n</error>\n",
	} {
		body.Store(page)
		_, err := svc.SyncPlaylist(ctx, pl.ID)
		var se *SyncError
		if !errors.As(err, &se) {
			t.Fatalf("%s: an HTML/XML page must fail the sync, got err=%v", name, err)
		}
		if !strings.Contains(se.Msg, "web page") {
			t.Errorf("%s: error should tell the user a web page came back, got %q", name, se.Msg)
		}
		after, _ := svc.ListChannels(ctx, ChannelFilter{})
		if len(after) != 2 || !after[0].IsFavorite {
			t.Fatalf("%s: channels and favourites must survive a failed sync, got %+v", name, after)
		}
	}
}

// A provider that renames a channel ("Alpha" -> "Alpha HD") or changes its tvg-id, while keeping the
// rest of the entry, must not reset the owner's favourite / hidden / kid-safe choices.
func TestSyncPlaylistKeepsFlagsAcrossRenameAndTvgIDChange(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	var body atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer up.Close()
	type ch struct{ id, name, url string }
	render := func(list []ch) string {
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		for _, c := range list {
			fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=%q group-title=\"G\",%s\n%s%s\n", c.id, c.name, up.URL, c.url)
		}
		return b.String()
	}
	base := []ch{
		{"a.tv", "Alpha", "/a.ts"},
		{"b.tv", "Bravo", "/b.ts"},
		{"", "NoId Charlie", "/c.ts"},
		{"dup", "Dup One", "/d1.ts"},
		{"dup", "Dup Two", "/d2.ts"},
		{"e.tv", "Echo", "/e.ts"},
	}
	body.Store(render(base))
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/list.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	byName := func() map[string]Channel {
		t.Helper()
		list, err := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true})
		if err != nil {
			t.Fatalf("ListChannels: %v", err)
		}
		out := map[string]Channel{}
		for _, c := range list {
			out[c.Name] = c
		}
		return out
	}
	first := byName()
	mustUpdate := func(name string, u ChannelUpdate) {
		t.Helper()
		if _, err := svc.UpdateChannel(ctx, first[name].ID, u); err != nil {
			t.Fatalf("update %s: %v", name, err)
		}
	}
	mustUpdate("Alpha", ChannelUpdate{IsFavorite: boolPtr(true)})
	mustUpdate("Bravo", ChannelUpdate{Enabled: boolPtr(false)})
	mustUpdate("NoId Charlie", ChannelUpdate{IsFavorite: boolPtr(true), KidSafe: boolPtr(true)})
	mustUpdate("Dup Two", ChannelUpdate{IsFavorite: boolPtr(true)})
	mustUpdate("Echo", ChannelUpdate{KidSafe: boolPtr(true)})

	// Renames (same tvg-id and/or same stream URL), one tvg-id change, and a stream URL rotation at once.
	next := []ch{
		{"a.tv", "Alpha HD", "/a.ts?token=rotated"}, // renamed + new URL, unique tvg-id
		{"b.tv", "Bravo FHD", "/b.ts"},              // renamed
		{"", "NoId Charlie 4K", "/c.ts"},            // renamed, no tvg-id: matched by stream URL
		{"dup", "Dup One", "/d1.ts"},
		{"dup", "Dup 2 (renamed)", "/d2.ts"}, // shared tvg-id: matched by stream URL
		{"echo.uk", "Echo", "/e.ts"},         // tvg-id changed, name + URL kept
	}
	body.Store(render(next))
	res, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if res.Added != 0 || res.Removed != 0 || res.Updated != 6 {
		t.Fatalf("renames must update in place, got %+v", res)
	}
	got := byName()
	check := func(name, oldName string, fav, enabled, kid bool) {
		t.Helper()
		c, ok := got[name]
		if !ok {
			t.Fatalf("channel %q missing after re-sync: %v", name, got)
		}
		if c.ID != first[oldName].ID {
			t.Errorf("%s: expected the same row (id %d), got id %d", name, first[oldName].ID, c.ID)
		}
		if c.IsFavorite != fav || c.Enabled != enabled || c.KidSafe != kid {
			t.Errorf("%s: flags lost: favorite=%v enabled=%v kid_safe=%v, want %v/%v/%v", name, c.IsFavorite, c.Enabled, c.KidSafe, fav, enabled, kid)
		}
	}
	check("Alpha HD", "Alpha", true, true, false)
	check("Bravo FHD", "Bravo", false, false, false)
	check("NoId Charlie 4K", "NoId Charlie", true, true, true)
	check("Dup One", "Dup One", false, true, false)
	check("Dup 2 (renamed)", "Dup Two", true, true, false)
	check("Echo", "Echo", false, true, true)

	// A genuinely new channel is still added and a removed one still removed.
	body.Store(render(append(next[:5:5], ch{"z.tv", "Zulu", "/z.ts"})))
	res, err = svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("third sync: %v", err)
	}
	if res.Added != 1 || res.Removed != 1 || res.Updated != 5 {
		t.Fatalf("add/remove accounting wrong: %+v", res)
	}
	if z := byName()["Zulu"]; z.IsFavorite || z.KidSafe || !z.Enabled {
		t.Fatalf("a new channel must start with default flags, got %+v", z)
	}
}

// lineupServer serves a playlist of the channel numbers currently stored in list.
func lineupServer(t *testing.T, list *atomic.Value) *httptest.Server {
	t.Helper()
	var up *httptest.Server
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		for _, n := range list.Load().([]int) {
			fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"ch%d\" group-title=\"G\",Channel %d\n%s/live/%d.ts\n", n, n, up.URL, n)
		}
		_, _ = io.WriteString(w, b.String())
	}))
	t.Cleanup(up.Close)
	return up
}

func seq(from, to int) []int {
	out := make([]int, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

// A provider that answers a refresh with a fraction of its lineup (outage, short reply, expired plan)
// must not wipe the saved channels; the owner can still accept a genuinely smaller list.
func TestSyncPlaylistRefusesSuddenShrinkUnlessConfirmed(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	var list atomic.Value
	list.Store(seq(1, 40))
	up := lineupServer(t, &list)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/list.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	find := func(name string) (Channel, bool) {
		t.Helper()
		chans, err := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true})
		if err != nil {
			t.Fatalf("ListChannels: %v", err)
		}
		for _, c := range chans {
			if c.Name == name {
				return c, true
			}
		}
		return Channel{}, false
	}
	fav, _ := find("Channel 30")
	if _, err := svc.UpdateChannel(ctx, fav.ID, ChannelUpdate{IsFavorite: boolPtr(true)}); err != nil {
		t.Fatalf("favorite: %v", err)
	}

	list.Store(seq(1, 2)) // 5% of the lineup
	_, err = svc.SyncPlaylist(ctx, pl.ID)
	var shrink *ShrinkError
	if !errors.As(err, &shrink) {
		t.Fatalf("a 95%% smaller lineup must be refused, got err=%v", err)
	}
	if shrink.Saved != 40 || shrink.Received != 2 || shrink.WouldRemove != 38 {
		t.Fatalf("shrink details wrong: %+v", shrink)
	}
	if chans, _ := svc.ListChannels(ctx, ChannelFilter{}); len(chans) != 40 {
		t.Fatalf("refused refresh must leave all 40 channels, got %d", len(chans))
	}
	if got, _ := svc.GetPlaylist(ctx, pl.ID); got.LastError == "" || got.ChannelCount != 40 {
		t.Fatalf("refused refresh must be reported on the source and keep its count: %+v", got)
	}

	// Losing a minority of channels is normal churn and applies without confirmation.
	list.Store(seq(1, 25))
	if res, err := svc.SyncPlaylist(ctx, pl.ID); err != nil || res.Removed != 15 || res.Count != 25 {
		t.Fatalf("minor shrink must apply: res=%+v err=%v", res, err)
	}

	list.Store(seq(1, 2))
	res, err := svc.SyncPlaylistConfirmed(ctx, pl.ID)
	if err != nil || res.Count != 2 || res.Removed != 23 {
		t.Fatalf("confirmed shrink must apply: res=%+v err=%v", res, err)
	}
	if chans, _ := svc.ListChannels(ctx, ChannelFilter{}); len(chans) != 2 {
		t.Fatalf("expected 2 channels after confirmed shrink, got %d", len(chans))
	}
}

// Channels that drop out of a refresh keep their favourite / hidden / kid-safe flags for a grace
// period, so a truncated download followed by a good one restores them exactly.
func TestSyncPlaylistRestoresFlagsOfChannelsThatReturnWithinGrace(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	now := testNow
	svc.Now = func() time.Time { return now }
	var list atomic.Value
	list.Store(seq(1, 40))
	up := lineupServer(t, &list)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/list.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	byName := func() map[string]Channel {
		t.Helper()
		chans, err := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true})
		if err != nil {
			t.Fatalf("ListChannels: %v", err)
		}
		out := map[string]Channel{}
		for _, c := range chans {
			out[c.Name] = c
		}
		return out
	}
	first := byName()
	for name, u := range map[string]ChannelUpdate{
		"Channel 35": {IsFavorite: boolPtr(true)},
		"Channel 36": {Enabled: boolPtr(false)},
		"Channel 37": {KidSafe: boolPtr(true)},
	} {
		if _, err := svc.UpdateChannel(ctx, first[name].ID, u); err != nil {
			t.Fatalf("update %s: %v", name, err)
		}
	}
	rowCount := func() int {
		t.Helper()
		var n int
		if err := svc.db.Main.QueryRowContext(ctx, `SELECT COUNT(*) FROM iptv_channels WHERE playlist_id = ?`, pl.ID).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	list.Store(seq(1, 30)) // truncated reply: the last 10 channels are gone
	res, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil || res.Removed != 10 {
		t.Fatalf("truncated sync: res=%+v err=%v", res, err)
	}
	if got := byName(); len(got) != 30 {
		t.Fatalf("vanished channels must not be listed, got %d", len(got))
	}
	if _, err := svc.GetChannelForStream(ctx, first["Channel 35"].ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a vanished channel must not be playable, got %v", err)
	}
	if n := rowCount(); n != 33 {
		t.Fatalf("only the 3 channels with owner choices are parked, expected 33 rows, got %d", n)
	}

	now = now.Add(48 * time.Hour)
	list.Store(seq(1, 40))
	if res, err := svc.SyncPlaylist(ctx, pl.ID); err != nil || res.Added != 7 || res.Count != 40 {
		t.Fatalf("recovery sync: res=%+v err=%v", res, err)
	}
	got := byName()
	if c := got["Channel 35"]; c.ID != first["Channel 35"].ID || !c.IsFavorite {
		t.Errorf("favourite lost across a provider hiccup: %+v", c)
	}
	if c := got["Channel 36"]; c.ID != first["Channel 36"].ID || c.Enabled {
		t.Errorf("hidden channel became visible again after a provider hiccup: %+v", c)
	}
	if c := got["Channel 37"]; c.ID != first["Channel 37"].ID || !c.KidSafe {
		t.Errorf("kid-safe flag lost across a provider hiccup: %+v", c)
	}

	// Past the grace period a parked channel is dropped for good.
	list.Store(seq(1, 30))
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("second truncated sync: %v", err)
	}
	now = now.Add(missingChannelGrace + time.Hour)
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("sync after grace: %v", err)
	}
	if n := rowCount(); n != 30 {
		t.Fatalf("parked channels must be purged after the grace period, expected 30 rows, got %d", n)
	}
}

// A guide refresh that comes back with no current programmes (outage, expired plan) keeps the saved guide.
func TestSyncEPGKeepsGuideWhenRefreshIsEmpty(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	var empty atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if empty.Load() {
			_, _ = io.WriteString(w, `<?xml version="1.0"?><tv></tv>`)
			return
		}
		st := testNow.Add(-10 * time.Minute)
		fmt.Fprintf(w, `<?xml version="1.0"?><tv><channel id="a"/><programme start="%s +0000" stop="%s +0000" channel="a"><title>Evening News</title></programme></tv>`,
			st.Format("20060102150405"), st.Add(time.Hour).Format("20060102150405"))
	}))
	defer up.Close()
	src, err := svc.CreateEPGSource(ctx, SourceInput{Name: "g", URL: up.URL + "/guide.xml"})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	if res, err := svc.SyncEPG(ctx, src.ID); err != nil || res.Count != 1 {
		t.Fatalf("first sync: %+v %v", res, err)
	}
	empty.Store(true)
	if _, err := svc.SyncEPG(ctx, src.ID); err == nil {
		t.Fatal("an empty guide refresh must be reported, not applied")
	}
	got, err := svc.GetEPGSource(ctx, src.ID)
	if err != nil || got.ProgramCount != 1 || got.LastError == "" {
		t.Fatalf("saved guide must be kept and the problem shown: %+v %v", got, err)
	}
	var rows int
	if err := svc.db.Cache.QueryRowContext(ctx, `SELECT COUNT(*) FROM iptv_epg_programs WHERE source_id = ?`, src.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("programme rows after empty refresh: %d %v", rows, err)
	}
	empty.Store(false)
	if res, err := svc.SyncEPG(ctx, src.ID); err != nil || res.Count != 1 {
		t.Fatalf("recovery sync: %+v %v", res, err)
	}
}
