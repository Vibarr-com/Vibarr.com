package logring

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestScrubStringAndAttrs(t *testing.T) {
	raw := `Get "https://user:superpass@api.nzbgeek.info/api?t=caps&apikey=SECRET123": Bearer eyJhbGciOiJIUzI1NiJ9 vbr_abcdef123456`
	clean := ScrubString(raw)
	for _, leaked := range []string{"superpass", "SECRET123", "eyJhbGciOiJIUzI1NiJ9", "vbr_abcdef123456"} {
		if strings.Contains(clean, leaked) {
			t.Fatalf("secret %q leaked in %q", leaked, clean)
		}
	}
	// Go error must serialize as string, never "{}"
	errVal := ScrubAttr("err", errors.New("dial failed?token=ABC999"))
	if s, ok := errVal.(string); !ok || strings.Contains(s, "ABC999") || !strings.Contains(s, "dial failed") {
		t.Fatalf("unexpected scrubbed error attr: %#v", errVal)
	}
	if got := ScrubAttr("api_key", "TOPSECRET"); got != "[redacted]" {
		t.Fatalf("expected sensitive key redacted, got %#v", got)
	}
}

func TestBoundedRotationClearAndSSRFGuard(t *testing.T) {
	dir := t.TempDir()
	ring := New(100)
	mgr := NewManager(nil, ring, dir)
	defer mgr.Close()

	// Clamp test: absurd values strictly clamped so logs can never grow rampant
	clamped := ClampConfig(Config{MaxFileMB: 99999, MaxBackups: 999, RetentionDays: 999})
	if clamped.MaxFileMB != 50 || clamped.MaxBackups != 10 || clamped.RetentionDays != 30 {
		t.Fatalf("unexpected clamp: %+v", clamped)
	}

	// Write lines & verify ClearLogs truncates cleanly
	ring.Append("info", "test", "hello bounded disk", nil)
	if st := mgr.Status(); st.DiskBytes == 0 {
		t.Fatal("expected disk log file to be written")
	}
	mgr.ClearLogs()
	if st := mgr.Status(); st.RingCount != 0 || st.DiskBytes != 0 {
		t.Fatalf("expected cleared logs, got %+v", st)
	}

	// SSRF guard: cloud metadata IP 169.254.169.254 must be blocked
	res := mgr.TestSink(context.Background(), "http_json", "http://169.254.169.254/latest/meta-data", "")
	if res.OK {
		t.Fatalf("expected metadata IP sink to be blocked, got %+v", res)
	}

	// Valid local Loki / HTTP sink works cleanly and does not cause recursion on failure
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	okRes := mgr.TestSink(context.Background(), "loki", srv.URL+"/loki/api/v1/push", "my-token")
	if !okRes.OK || hits.Load() != 1 {
		t.Fatalf("expected loki test sink success, got %+v hits=%d", okRes, hits.Load())
	}

	// Verify log directory stays confined under configDir/logs
	if _, err := os.Stat(filepath.Join(dir, "logs", "vibarr.log")); err != nil {
		t.Fatalf("expected vibarr.log under configDir/logs: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
}

func TestCycle41ScrubbingClearTokenAndSeqCLEF(t *testing.T) {
	// 1. Recursive map scrubbing + Discord/Slack/Telegram/JSON token redaction
	scrubbed := ScrubAttr("payload", map[string]any{
		"url":      "https://discord.com/api/webhooks/123456789/SuperSecretWebhookToken999",
		"telegram": "https://api.telegram.org/bot998877:AAHsecretBotToken12345/sendMessage",
		"password": "hidden-pw",
		"raw_json": `{"apiKey":"leak999","ok":true}`,
	})
	m := scrubbed.(map[string]any)
	for _, secret := range []string{"SuperSecretWebhookToken999", "AAHsecretBotToken12345", "hidden-pw", "leak999"} {
		for _, v := range m {
			if s, ok := v.(string); ok && strings.Contains(s, secret) {
				t.Fatalf("secret %q leaked in scrubbed attr %+v", secret, m)
			}
		}
	}

	// 2. UTF-8 boundary truncation never cuts mid-rune
	multi := strings.Repeat("🎬", 300) // 1200 bytes (4 bytes each)
	cut := truncateUTF8(multi, 947)
	if len(cut) > 947 || len(cut)%4 != 0 {
		t.Fatalf("expected clean UTF-8 boundary cut, len=%d", len(cut))
	}

	// 3. Seq CLEF delivery sends X-Seq-ApiKey and CLEF Content-Type, and ClearSinkToken clears saved token.
	var gotCT, gotKey, gotBody string
	seqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		gotKey = r.Header.Get("X-Seq-ApiKey")
		b := make([]byte, 2048)
		n, _ := r.Body.Read(b)
		gotBody = string(b[:n])
		w.WriteHeader(http.StatusCreated)
	}))
	defer seqSrv.Close()

	dir := t.TempDir()
	mgr := NewManager(nil, New(50), dir)
	defer mgr.Close()

	res := mgr.TestSink(context.Background(), "seq", seqSrv.URL+"/api/events/raw", "seq-api-key-42")
	if !res.OK || gotCT != "application/vnd.serilog.clef" || gotKey != "seq-api-key-42" || !strings.Contains(gotBody, `"@m"`) {
		t.Fatalf("unexpected Seq test sink result: res=%+v ct=%q key=%q body=%q", res, gotCT, gotKey, gotBody)
	}

	saved, err := mgr.SaveConfig(context.Background(), Config{
		MinLevel: "info", FileEnabled: true, MaxFileMB: 10, MaxBackups: 3, RetentionDays: 7,
		SinkType: "seq", SinkTarget: seqSrv.URL + "/api/events/raw", SinkToken: "seq-api-key-42",
	})
	if err != nil || !saved.HasSinkToken {
		t.Fatalf("expected HasSinkToken=true, got %+v err=%v", saved, err)
	}
	cleared, err := mgr.SaveConfig(context.Background(), Config{
		MinLevel: "info", FileEnabled: true, MaxFileMB: 10, MaxBackups: 3, RetentionDays: 7,
		SinkType: "seq", SinkTarget: seqSrv.URL + "/api/events/raw", ClearSinkToken: true,
	})
	if err != nil || cleared.HasSinkToken {
		t.Fatalf("expected ClearSinkToken to clear saved token, got %+v err=%v", cleared, err)
	}
}
