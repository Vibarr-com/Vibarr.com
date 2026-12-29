package iptv

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestPublicProviderCannotReachLocalAddresses(t *testing.T) {
	ctx := withStreamGuard(context.Background(), "http://203.0.113.5/live/stream.m3u8")
	for _, target := range []string{
		"http://127.0.0.1:9705/api/v1/settings",
		"http://[::1]:8080/secret",
		"http://192.168.1.10/admin",
		"http://10.0.0.2:32400/identity",
		"http://100.64.0.9/status",
		"http://[::ffff:127.0.0.1]/x",
	} {
		if err := checkStreamTarget(ctx, mustURL(t, target)); err == nil {
			t.Errorf("a public provider's channel must not fetch %s", target)
		}
	}
	for _, target := range []string{"http://203.0.113.5/live/seg1.ts", "http://198.51.100.20/cdn/seg1.ts"} {
		if err := checkStreamTarget(ctx, mustURL(t, target)); err != nil {
			t.Errorf("public segment %s must stay reachable: %v", target, err)
		}
	}
	for _, address := range []string{"127.0.0.1:80", "[::1]:80", "192.168.1.10:80"} {
		if err := guardDial(ctx, address); err == nil {
			t.Errorf("a connection to %s must be refused for a public provider's channel", address)
		}
	}
	if err := guardDial(ctx, "203.0.113.5:80"); err != nil {
		t.Errorf("a public address must be dialled: %v", err)
	}
}

func TestHomeNetworkChannelKeepsLocalAccess(t *testing.T) {
	ctx := withStreamGuard(context.Background(), "http://192.168.1.50:5004/auto/v5.1")
	if err := checkStreamTarget(ctx, mustURL(t, "http://192.168.1.50:5004/seg.ts")); err != nil {
		t.Errorf("a tuner on the home network must keep working: %v", err)
	}
	if err := guardDial(ctx, "192.168.1.50:5004"); err != nil {
		t.Errorf("a tuner on the home network must be dialled: %v", err)
	}
	if err := guardDial(context.Background(), "127.0.0.1:80"); err != nil {
		t.Errorf("fetches that are not for a channel stream are not affected: %v", err)
	}
}

func TestTextAnswersAreNeverRelayedAsStreams(t *testing.T) {
	text := map[string]bool{
		`{"internal":"secret"}`:           true,
		"<html><body>router admin</body>": true,
		"plain words\nover two lines":     true,
		"café unicode text, cut mid-rune": true,
	}
	for body, want := range text {
		if got := looksLikeText([]byte(body)); got != want {
			t.Errorf("looksLikeText(%q) = %v, want %v", body, got, want)
		}
	}
	ts := make([]byte, 376)
	ts[0], ts[188] = 0x47, 0x47
	if looksLikeText(ts) {
		t.Error("a transport-stream segment is not text")
	}
	if looksLikeText([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p'}) {
		t.Error("an MP4 segment is not text")
	}
	if looksLikeText([]byte("WEBVTT\n\n00:00.000 --> 00:02.000\nHello")) || looksLikeText([]byte("\xEF\xBB\xBFWEBVTT\n")) {
		t.Error("a subtitle segment must be relayed whatever content type it is sent with")
	}
	if looksLikeText(nil) {
		t.Error("an empty body is not text")
	}
	for ct, want := range map[string]bool{
		"video/mp2t": true, "audio/aac": true, "text/vtt; charset=utf-8": true, "application/mp4": true,
		"application/json": false, "text/html": false, "": false, "application/octet-stream": false,
	} {
		if got := relayableType(ct); got != want {
			t.Errorf("relayableType(%q) = %v, want %v", ct, got, want)
		}
	}
}

func TestProxyRefusesTextBodiesAndRelaysMedia(t *testing.T) {
	segment := make([]byte, 376)
	segment[0], segment[188] = 0x47, 0x47
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/secret":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"internal":"LOCAL_ONLY"}`)
		case "/mislabelled.ts":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(segment)
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(segment)
		}
	}))
	defer upstream.Close()

	svc := &Service{streamClient: newHTTPClient(0, 0)}
	target := StreamTarget{ID: 1, URL: upstream.URL + "/live.ts"}
	fetch := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		svc.proxy(rec, httptest.NewRequest(http.MethodGet, "/stream", nil), target, upstream.URL+path)
		return rec.Code, rec.Body.String()
	}

	if code, body := fetch("/secret"); code != http.StatusBadGateway || strings.Contains(body, "LOCAL_ONLY") {
		t.Fatalf("a JSON answer must not be relayed: %d %q", code, body)
	}
	if code, body := fetch("/live.ts"); code != http.StatusOK || len(body) != len(segment) {
		t.Fatalf("a media segment must be relayed: %d (%d bytes)", code, len(body))
	}
	if code, body := fetch("/mislabelled.ts"); code != http.StatusOK || len(body) != len(segment) {
		t.Fatalf("a segment sent with a wrong content type must still play: %d (%d bytes)", code, len(body))
	}
}

func TestLogoThatRepeatsTheProviderLoginIsDropped(t *testing.T) {
	playlist := "http://tv.example.com/get.php?username=alice123&password=s3cretpass&type=m3u"
	stream := "http://tv.example.com/live/alice123/s3cretpass/1001.ts"
	for logo, want := range map[string]bool{
		"http://tv.example.com/logos/alice123/s3cretpass/c1.png":     true,
		"http://tv.example.com/l.png?username=alice123&password=x":   true,
		"http://tv.example.com/images/channel-one.png":               false,
		"https://cdn.other.example/logos/alice123/s3cretpass/c1.png": false,
		"https://cdn.other.example/logo.png?size=64":                 false,
	} {
		if got := logoLeaksCredentials(logo, playlist, stream); got != want {
			t.Errorf("logoLeaksCredentials(%q) = %v, want %v", logo, got, want)
		}
	}
}

func TestPublicOriginChannelBlocksDNSRebindingToLocalAndLAN(t *testing.T) {
	// Even if a channel from a public playlist now resolves to loopback or LAN (DNS rebinding),
	// PublicOrigin=true must keep privateOK=false and loopbackOK=false.
	ctx := withStreamGuardForTarget(context.Background(), "http://127.0.0.1:9705/live.ts", true)
	if err := checkStreamTarget(ctx, mustURL(t, "http://127.0.0.1:9705/live.ts")); err == nil {
		t.Fatalf("public-origin channel rebound to loopback must be blocked")
	}
	if err := guardDial(ctx, "127.0.0.1:9705"); err == nil {
		t.Fatalf("public-origin channel dial to loopback must be blocked")
	}
	if err := guardDial(ctx, "192.168.1.50:80"); err == nil {
		t.Fatalf("public-origin channel dial to LAN must be blocked")
	}
	if err := guardDial(ctx, "203.0.113.5:80"); err != nil {
		t.Fatalf("public-origin channel dial to public IP must still work: %v", err)
	}
}

func TestHTTPClientDisablesAmbientProxy(t *testing.T) {
	cl := newHTTPClient(0, 0)
	tr, ok := cl.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport")
	}
	if tr.Proxy != nil {
		t.Fatalf("expected IPTV transport Proxy to be nil so ambient HTTP_PROXY cannot bypass dial guards")
	}
}

func TestParseXMLTVBoundsProgramFieldLengths(t *testing.T) {
	hugeDesc := strings.Repeat("A", 50000)
	hugeTitle := strings.Repeat("T", 2000)
	now := mustTime(t, "20261220120000 +0000")
	xmlData := `<tv><channel id="c1"><display-name>` + hugeTitle + `</display-name></channel>` +
		`<programme start="20261220120000 +0000" stop="20261220130000 +0000" channel="c1">` +
		`<title>` + hugeTitle + `</title><desc>` + hugeDesc + `</desc></programme></tv>`
	progs, err := ParseXMLTV(strings.NewReader(xmlData), now)
	if err != nil {
		t.Fatalf("ParseXMLTV: %v", err)
	}
	if len(progs) != 1 {
		t.Fatalf("expected 1 programme, got %d", len(progs))
	}
	if len([]rune(progs[0].Title)) > 300 {
		t.Fatalf("expected Title clipped <= 300 runes, got %d", len([]rune(progs[0].Title)))
	}
	if len([]rune(progs[0].Description)) > 16000 {
		t.Fatalf("expected Description clipped <= 16000 runes, got %d", len([]rune(progs[0].Description)))
	}
	if len([]rune(progs[0].ChannelName)) > 200 {
		t.Fatalf("expected ChannelName clipped <= 200 runes, got %d", len([]rune(progs[0].ChannelName)))
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := ParseXMLTVTime(s)
	if err != nil {
		t.Fatalf("ParseXMLTVTime: %v", err)
	}
	return tm
}
