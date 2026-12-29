package logring

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each line is the kind of text a failing flow produces; the canary is the secret inside it.
var canaryLines = []struct{ name, line, canary string }{
	{"setup token line", "[auth] One-time Setup Token for first-run setup through a reverse proxy or from outside your network: 5f2a9c1e7b3d4a6f8e0c1b2d3a4f5e6c", "5f2a9c1e7b3d4a6f8e0c1b2d3a4f5e6c"},
	{"setup token short form", "Setup Token: 5f2a9c1e7b3d4a6f8e0c1b2d3a4f5e6d", "5f2a9c1e7b3d4a6f8e0c1b2d3a4f5e6d"},
	{"provider password in nntps url", "dial nntps://reader:CANARYnntp01@news.example:563: i/o timeout", "CANARYnntp01"},
	{"proxy password", "proxyconnect socks5://vpnuser:CANARYproxy02@10.8.0.1:1080: refused", "CANARYproxy02"},
	{"smtp password", "send mail smtp://me%40example.org:CANARYsmtp03@smtp.example:587 failed", "CANARYsmtp03"},
	{"indexer key in url", `Get "https://indexer.example/api?t=search&q=x&apikey=CANARYindexer04": EOF`, "CANARYindexer04"},
	{"prefixed token param", "GET http://media.example:32400/library?X-Media-Token=CANARYqry05 500", "CANARYqry05"},
	{"form body first param", "body: password=CANARYform06&username=bob", "CANARYform06"},
	{"key value text", "login failed user=bob password=CANARYkv07", "CANARYkv07"},
	{"playlist login", "sync http://tv.example/get.php?username=CANARYxtuser08&password=CANARYxtpass08&type=m3u_plus failed", "CANARYxtpass08"},
	{"playlist login name", "sync http://tv.example/get.php?username=CANARYxtuser09&password=p&type=m3u_plus failed", "CANARYxtuser09"},
	{"stream path login", "GET http://tv.example:8080/live/CANARYxtuser10/CANARYxtpass10/55.ts 403", "CANARYxtpass10"},
	{"bare stream path login", "GET http://tv.example:8080/CANARYxtuser11/CANARYxtpass11/55.ts 403", "CANARYxtpass11"},
	{"bare stream path m3u8", "open http://tv.example/CANARYxtuser12/CANARYxtpass12/7001.m3u8: 404", "CANARYxtuser12"},
	{"session cookie", "request had vibarr_session=CANARYsession13abcdef and failed", "CANARYsession13abcdef"},
	{"tracker passkey path", "announce https://tracker.example/a/0123456789abcdefCANARY14abcdef0123/announce: 502", "0123456789abcdefCANARY14abcdef0123"},
	{"tracker passkey after announce", "announce https://tracker.example/announce/0123456789abcdefCANARY15abcdef0123 failed", "0123456789abcdefCANARY15abcdef0123"},
	{"tracker in magnet", "add magnet:?xt=urn:btih:aa&tr=https%3A%2F%2Ftracker.example%2F0123456789abcdefCANARY16abcdef0123%2Fannounce failed", "0123456789abcdefCANARY16abcdef0123"},
	{"json refresh token", `reply {"refresh_token":"CANARYjson17","expires":3600}`, "CANARYjson17"},
	{"json client secret", `config {"client_secret":"CANARYjson18"}`, "CANARYjson18"},
	{"json recovery key", `{"recovery_key":"CANARY-JSON-19AB-CDEF"}`, "CANARY-JSON-19AB-CDEF"},
	{"json setup token", `{"setup_token":"CANARYjson20abcdef"}`, "CANARYjson20abcdef"},
	{"json new password", `{"username":"bob","new_password":"CANARYjson21"}`, "CANARYjson21"},
	{"recovery key text", "recovery key: CANARY-RECO-22AB-CDEF-0123 accepted", "CANARY-RECO-22AB-CDEF-0123"},
	{"metadata key", "GET https://api.metadata.example/3/movie/1?api_key=CANARYmeta23&language=en 401", "CANARYmeta23"},
	{"webhook token path", "POST https://discord.com/api/webhooks/123456789/CANARYhook24abcdefghij 404", "CANARYhook24abcdefghij"},
	{"gotify style token", "POST https://push.example/message?token=CANARYpush25 403", "CANARYpush25"},
	{"token header", "header X-Auth-Token: CANARYhdr26abc rejected", "CANARYhdr26abc"},
	{"nntp authinfo user echo", "nntp: AUTHINFO PASS CANARYnntp27 -> 481", "CANARYnntp27"},
	{"push user key", "POST https://push.example/1/messages.json?token=t&user=CANARYpushuser29 400", "CANARYpushuser29"},
	{"automation hook id", "POST http://ha.example:8123/api/webhook/CANARYhookid30abcdef 404", "CANARYhookid30abcdef"},
	{"push topic", "POST https://ntfy.sh/CANARY31 429", "CANARY31"},
	{"notify key path", "POST http://relay.example:8000/notify/CANARYnotify32 502", "CANARYnotify32"},
	{"otpauth secret", "otpauth://totp/Vibarr:bob?secret=CANARYTOTP28&issuer=Vibarr", "CANARYTOTP28"},
}

func TestCanarySecretsStayOutOfEverySink(t *testing.T) {
	dir := t.TempDir()
	ring := New(256)
	mgr := NewManager(nil, ring, dir)
	defer mgr.Close()
	var console bytes.Buffer
	lg := slog.New(NewSlogHandler(slog.NewTextHandler(&console, nil), ring))

	for _, c := range canaryLines {
		lg.Warn(c.line)
		lg.Error("flow failed: "+c.name, "err", errors.New(c.line), "detail", map[string]any{"cause": c.line})
	}

	disk, err := os.ReadFile(filepath.Join(dir, "logs", "vibarr.log"))
	if err != nil {
		t.Fatal(err)
	}
	var mem strings.Builder
	for _, e := range ring.List("", "", 0, 256) {
		mem.WriteString(e.Msg)
		for k, v := range e.Attrs {
			mem.WriteString(" " + k + "=")
			mem.WriteString(fmt.Sprint(v))
		}
		mem.WriteByte('\n')
	}
	sinks := map[string]string{"console": console.String(), "ring": mem.String(), "file": string(disk)}
	for _, c := range canaryLines {
		for sink, text := range sinks {
			if strings.Contains(text, c.canary) {
				t.Errorf("%s: %s sink holds %q", c.name, sink, c.canary)
			}
		}
	}
	if !strings.Contains(sinks["ring"], "i/o timeout") || !strings.Contains(sinks["file"], "news.example") {
		t.Fatal("scrubbing removed the useful part of the line")
	}
}

func TestScrubTwiceChangesNothingMore(t *testing.T) {
	for _, c := range canaryLines {
		once := ScrubString(c.line)
		if twice := ScrubString(once); twice != once {
			t.Errorf("%s: second pass changed the line\n 1: %s\n 2: %s", c.name, once, twice)
		}
	}
}

// Ordinary lines keep the words that make them useful.
func TestScrubKeepsOrdinaryText(t *testing.T) {
	for _, s := range []string{
		"imported /media/Movies/Some Film (2020)/Some.Film.2020.1080p.mkv",
		"GET https://indexer.example/api?t=search&q=some+film&cat=2000 200",
		"queue item 42 finished in 3m12s speed=11MB/s",
		"poster https://images.example/t/p/w500/abcdefghijklmnopqrstuvwxyz0123.jpg cached",
		"open http://tv.example/hls/news/index.m3u8: 404",
		"release Some.Show.S01E02.1080p.WEB.h264-GROUP rejected: size",
		"first-run setup pending: to create the owner account, use the one-time setup token shown in the server console output (for Docker: docker logs) or set VIBARR_SETUP_TOKEN",
		"ignoring VIBARR_SETUP_TOKEN shorter than 16 characters; generating a random one-time setup token",
		"cache key=movie:603 refreshed, tokens=3 left, user=bob",
		"tracker https://tracker.example/announce answered 200",
		"POST https://discord.com/api/webhooks/123456789/[redacted] 204",
		"could not notify the owner: no address set",
	} {
		if got := ScrubString(s); got != s {
			t.Errorf("changed ordinary line\n in: %s\nout: %s", s, got)
		}
	}
}
