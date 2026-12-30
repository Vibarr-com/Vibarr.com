package iptv

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Windows line ends, a byte order mark, commas and quotes inside attributes and titles, repeated ids
// and directives between a title and its link all parse into the right fields.
func TestParseM3UQuirks(t *testing.T) {
	in := "\xEF\xBB\xBF#EXTM3U url-tvg=\"http://epg.example/g.xml\"\r\n" +
		"#EXTINF:-1 tvg-id=\"a.one\" tvg-name=\"News, World \"HD\"\" group-title=\"News, Intl\",News, World\r\n" +
		"http://tv.example/1.ts\r\n" +
		"#EXTINF:-1 tvg-id=\"dup\" group-title='Single, Quoted',Dup One\r\n" +
		"http://tv.example/2.ts\r\n" +
		"#EXTINF:-1 tvg-id=\"dup\",Dup Two\r\n" +
		"#EXTVLCOPT:http-user-agent=X\r\n" +
		"http://tv.example/3.ts\r\n" +
		"#EXTINF:-1,Plain: \"quoted\" title, with comma\r\n" +
		"http://tv.example/4.ts\r\n" +
		"#EXTINF:-1 tvg-id=a tvg-logo=http://l.example/a.png group-title=Sport,Bare Attrs\r\n" +
		"http://tv.example/5.ts\r\n" +
		"#EXTINF:0 tvg-chno=\"7\" tvg-id=\"\",\r\n" +
		"http://tv.example/live/six.m3u8?token=abc\r\n"
	chans, err := ParseM3U(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(chans) != 6 {
		t.Fatalf("got %d channels", len(chans))
	}
	if chans[0].Name != "News, World" || chans[0].GroupTitle != "News, Intl" {
		t.Errorf("0: %+v", chans[0])
	}
	if chans[1].GroupTitle != "Single, Quoted" || chans[1].Name != "Dup One" {
		t.Errorf("1: %+v", chans[1])
	}
	if chans[3].Name != "Plain: \"quoted\" title, with comma" {
		t.Errorf("3: %+v", chans[3])
	}
	if chans[4].Name != "Bare Attrs" || chans[4].GroupTitle != "Sport" {
		t.Errorf("4: %+v", chans[4])
	}
	if strings.Contains(chans[5].Name, "token") || chans[5].Number != "7" {
		t.Errorf("5: %+v", chans[5])
	}
}

// A playlist may list streams and logos as paths next to itself.
func TestSyncPlaylistResolvesRelativeLinks(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\r\n"+
			"#EXTINF:-1 tvg-id=\"a\" tvg-logo=\"logos/a.png\",Alpha\r\nlive/a.m3u8\r\n"+
			"#EXTINF:-1 tvg-id=\"b\" tvg-logo=\"/img/b.png\",Bravo\r\n/streams/b.ts?x=1\r\n"+
			"#EXTINF:-1 tvg-id=\"c\",Charlie\r\n../c.ts\r\n")
	}))
	defer up.Close()
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "rel", URL: up.URL + "/lists/tv/playlist.m3u?token=secret"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("relative playlist must sync: %v", err)
	}
	if res.Count != 3 || res.Skipped != 0 {
		t.Fatalf("got %+v", res)
	}
	want := map[string]string{
		"Alpha":   up.URL + "/lists/tv/live/a.m3u8",
		"Bravo":   up.URL + "/streams/b.ts?x=1",
		"Charlie": up.URL + "/lists/c.ts",
	}
	wantLogos := map[string]string{
		"Alpha": up.URL + "/lists/tv/logos/a.png",
		"Bravo": up.URL + "/img/b.png",
	}
	chans, _ := svc.ListChannels(ctx, ChannelFilter{})
	for _, c := range chans {
		target, err := svc.GetChannelForStream(ctx, c.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		if target.URL != want[c.Name] {
			t.Errorf("%s: stream %q, want %q", c.Name, target.URL, want[c.Name])
		}
		if strings.Contains(target.URL, "secret") || strings.Contains(c.LogoURL, "secret") {
			t.Errorf("%s: playlist token carried into a channel link", c.Name)
		}
		if wantLogo, ok := wantLogos[c.Name]; ok && c.LogoURL != wantLogo {
			t.Errorf("%s: logo %q, want %q", c.Name, c.LogoURL, wantLogo)
		}
	}
}
