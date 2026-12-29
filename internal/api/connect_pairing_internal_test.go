package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newPairingTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func postFrom(t *testing.T, h http.HandlerFunc, remote, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req.RemoteAddr = remote
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestPairPollingSurvivesFullPairingWindow(t *testing.T) {
	s := newPairingTestServer(t)
	clk := &fakeClock{t: time.Now()}
	s.pollRL.Now = clk.now
	s.pollIPRL.Now = clk.now
	s.connectRL.nowFunc = clk.now

	start := postFrom(t, s.handleConnectStartQuickCode, "198.51.100.7:5000", "/api/v1/connect/v1/quick-code", map[string]any{"device_name": "TV", "platform": "tvos"})
	if start.Code != http.StatusCreated {
		t.Fatalf("start = %d %s", start.Code, start.Body)
	}
	var started struct {
		PollSecret string `json:"poll_secret"`
		Interval   int    `json:"interval"`
	}
	_ = json.Unmarshal(start.Body.Bytes(), &started)
	if started.Interval <= 0 {
		t.Fatalf("start response must carry a poll interval: %s", start.Body)
	}

	// Poll every 3 seconds for the whole 10-minute pairing window: never rate limited.
	for i := 0; i < 200; i++ {
		rec := postFrom(t, s.handleConnectPollQuickCode, "198.51.100.7:5000", "/api/v1/connect/v1/quick-code/poll", map[string]any{"poll_secret": started.PollSecret})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pending"`) {
			t.Fatalf("poll %d at +%ds = %d %s", i, i*3, rec.Code, rec.Body)
		}
		clk.advance(3 * time.Second)
	}

	// Hammering one secret with no pause is paced by its own bucket.
	limited := false
	for i := 0; i < 20; i++ {
		rec := postFrom(t, s.handleConnectPollQuickCode, "198.51.100.7:5000", "/api/v1/connect/v1/quick-code/poll", map[string]any{"poll_secret": started.PollSecret})
		if rec.Code == http.StatusTooManyRequests {
			limited = true
			if rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), `"rate_limited"`) {
				t.Fatalf("429 without Retry-After or code: %v %s", rec.Header(), rec.Body)
			}
			break
		}
	}
	if !limited {
		t.Fatal("polling with no pause was never limited")
	}
}

func TestPairPollingLocksOutGuessedSecrets(t *testing.T) {
	s := newPairingTestServer(t)
	for i := 0; i < ipMaxFailures; i++ {
		rec := postFrom(t, s.handleConnectPollQuickCode, "[2001:db8:5:6::1]:1", "/api/v1/connect/v1/quick-code/poll", map[string]any{"poll_secret": "vbrq_guess" + string(rune('a'+i))})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	// A different address in the same IPv6 /64 is still locked out.
	rec := postFrom(t, s.handleConnectPollQuickCode, "[2001:db8:5:6:ffff::2]:1", "/api/v1/connect/v1/quick-code/poll", map[string]any{"poll_secret": "vbrq_another"})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("guess from same /64 after lockout = %d %s", rec.Code, rec.Body)
	}
	// Another network is unaffected.
	rec = postFrom(t, s.handleConnectPollQuickCode, "[2001:db8:9:9::1]:1", "/api/v1/connect/v1/quick-code/poll", map[string]any{"poll_secret": "vbrq_another"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("guess from another /64 = %d %s", rec.Code, rec.Body)
	}
}

func TestPairRateLimitKeysGroupIPv6BySlash64(t *testing.T) {
	a := rlKey("qc_start:", "2001:db8:1:2::1")
	b := rlKey("qc_start:", "2001:db8:1:2:abcd:ef01:2345:6789")
	c := rlKey("qc_start:", "2001:db8:1:3::1")
	if a != b {
		t.Fatalf("addresses in one /64 must share a key: %q vs %q", a, b)
	}
	if a == c {
		t.Fatalf("different /64 networks must not share a key: %q", a)
	}
	if got := rlKey("approve:", "::ffff:192.0.2.4"); got != "approve:192.0.2.4" {
		t.Fatalf("IPv4-mapped key = %q", got)
	}

	s := newPairingTestServer(t)
	for i := 0; i < ipMaxFailures; i++ {
		ip := fmt.Sprintf("[2001:db8:7:7::%x]:1", i+1)
		if rec := postFrom(t, s.handleConnectStartQuickCode, ip, "/api/v1/connect/v1/quick-code", map[string]any{}); rec.Code != http.StatusCreated {
			t.Fatalf("start %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := postFrom(t, s.handleConnectStartQuickCode, "[2001:db8:7:7::ffff]:1", "/api/v1/connect/v1/quick-code", map[string]any{})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rotating addresses inside one /64 must hit the limit, got %d %s", rec.Code, rec.Body)
	}
}

func TestWatchSessionsCountViewersNotRangeRequests(t *testing.T) {
	s := newPairingTestServer(t)
	s.watchSessions.idle = 30 * time.Millisecond
	member := &auth.User{ID: 42, Username: "m", Role: "member", MaxStreams: 1}

	// Many overlapping requests of one playback share one slot.
	var releases []func()
	for i := 0; i < 5; i++ {
		rel, ok := s.acquireWatchSession(member, 7, "itemA")
		if !ok {
			t.Fatalf("range request %d of the same playback was refused", i)
		}
		releases = append(releases, rel)
	}
	if n := s.activeWatchSessions(); n != 1 {
		t.Fatalf("sessions = %d, want 1", n)
	}
	// A second item on another device is a second viewer and exceeds max_streams=1.
	if _, ok := s.acquireWatchSession(member, 8, "itemB"); ok {
		t.Fatal("a second concurrent viewer must be refused at max_streams=1")
	}
	for _, rel := range releases {
		rel()
		rel()
	}
	// Between range requests the slot is kept for the same playback...
	rel, ok := s.acquireWatchSession(member, 7, "itemA")
	if !ok {
		t.Fatal("resuming the same playback within the idle grace was refused")
	}
	rel()
	// ...and the same device moving to another item frees it at once.
	rel, ok = s.acquireWatchSession(member, 7, "itemC")
	if !ok {
		t.Fatal("switching items on the same device was refused")
	}
	rel()
	// After the idle grace the slot is returned for anyone.
	deadline := time.Now().Add(2 * time.Second)
	for s.activeWatchSessions() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := s.activeWatchSessions(); n != 0 {
		t.Fatalf("idle sessions not reaped: %d", n)
	}
	rel, ok = s.acquireWatchSession(member, 8, "itemB")
	if !ok {
		t.Fatal("slot not returned after the idle grace")
	}
	rel()
}

func TestWatchRemuxTagsHEVCForApplePlayers(t *testing.T) {
	hevc := remuxFFmpegArgs("matroska", "/m/a.mkv", "hevc")
	if i := slices.Index(hevc, "-tag:v"); i < 0 || hevc[i+1] != "hvc1" {
		t.Fatalf("HEVC remux missing -tag:v hvc1: %v", hevc)
	}
	if ci, ti := slices.Index(hevc, "-c:v"), slices.Index(hevc, "-tag:v"); ti < ci {
		t.Fatalf("-tag:v must follow the output codec options: %v", hevc)
	}
	for _, codec := range []string{"h264", "", "av1"} {
		if slices.Contains(remuxFFmpegArgs("matroska", "/m/a.mkv", codec), "-tag:v") {
			t.Fatalf("codec %q must not be tagged hvc1", codec)
		}
	}
	args := remuxFFmpegArgs("matroska", "/m/a.mkv", "hevc")
	if args[len(args)-1] != "pipe:1" || !slices.Contains(args, "file") {
		t.Fatalf("remux must keep the file-only protocol whitelist and pipe output: %v", args)
	}
}

func TestSignedPlaybackClaimsExpire(t *testing.T) {
	s := newPairingTestServer(t)
	ctx := context.Background()
	exp := time.Now().Add(time.Minute)
	tok, err := s.signWatchClaims(ctx, watchSignedClaims{DeviceID: 1, UserID: 1, Item: "abc", Kind: watchKindStream, Exp: exp.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := s.verifyWatchClaims(ctx, tok, time.Now()); err != nil || c.Item != "abc" {
		t.Fatalf("fresh token: %+v %v", c, err)
	}
	if _, err := s.verifyWatchClaims(ctx, tok, exp.Add(time.Second)); !errors.Is(err, errWatchSignedExpired) {
		t.Fatalf("expired token err = %v", err)
	}
	castKey, _ := s.castHMACKey(ctx)
	watchKey, _ := s.watchSignedKey(ctx)
	if string(castKey) == string(watchKey) {
		t.Fatal("playback links must use a key separate from cast tokens")
	}
}

func TestWatchProgressParsesClientTimestamps(t *testing.T) {
	want := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for _, raw := range []string{`"2026-05-01T12:00:00Z"`, `1777636800`, `1777636800000`} {
		got, err := parseClientTimestamp(json.RawMessage(raw))
		if err != nil || !got.Equal(want) {
			t.Fatalf("parseClientTimestamp(%s) = %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{``, `null`, `""`} {
		if got, err := parseClientTimestamp(json.RawMessage(raw)); err != nil || !got.IsZero() {
			t.Fatalf("empty client_ts %q = %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{`"soon"`, `-5`, `true`} {
		if _, err := parseClientTimestamp(json.RawMessage(raw)); err == nil {
			t.Fatalf("parseClientTimestamp(%s) accepted", raw)
		}
	}
}
