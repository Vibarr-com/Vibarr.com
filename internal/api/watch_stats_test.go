package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

const (
	testPublicClientA = "198.51.100.11:51000"
	testPublicClientB = "203.0.113.22:52000"
	testLoopbackPeer  = "127.0.0.1:53000"
)

type watchStatsTestEnv struct {
	t         *testing.T
	s         *Server
	h         http.Handler
	mediaDir  string
	mu        sync.Mutex
	now       time.Time
	owner     *http.Cookie
	member1   *http.Cookie
	member2   *http.Cookie
	kid       *http.Cookie
	ownerID   int64
	member1ID int64
	member2ID int64
	kidID     int64
}

func newWatchStatsTestEnv(t *testing.T) *watchStatsTestEnv {
	t.Helper()
	s := newInternalTestServer(t)
	t.Cleanup(s.ShutdownLiveTranscodes)
	t.Cleanup(s.resetWatchStatsState)

	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies", "Solaris (1972)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies", "Stalker (1979)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaDir, "TV", "Cosmos", "Season 01"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("configure media_dir: %v", err)
	}

	env := &watchStatsTestEnv{
		t:        t,
		s:        s,
		h:        s.Handler(),
		mediaDir: mediaDir,
		now:      time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC),
	}
	tr := s.watchTracker()
	tr.mu.Lock()
	tr.nowFn = env.clockNow
	tr.mu.Unlock()

	owner, err := s.auth.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	env.ownerID = owner.ID
	env.owner = env.newSession(owner.ID)

	m1, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "memberpass123",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	env.member1ID = m1.ID
	env.member1 = env.newSession(m1.ID)

	m2, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "bob",
		Password: "memberpass456",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	env.member2ID = m2.ID
	env.member2 = env.newSession(m2.ID)

	kid, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:  "junior",
		Password:  "kidpass12345",
		Role:      "kid",
		MaxRating: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	env.kidID = kid.ID
	env.kid = env.newSession(kid.ID)

	env.writeMediaFile("Movies/Solaris (1972)/Solaris (1972).mp4", 4096)
	env.writeMediaFile("Movies/Stalker (1979)/Stalker (1979).mp4", 4096)
	env.writeMediaFile("TV/Cosmos/Season 01/Cosmos - S01E01.mp4", 4096)

	return env
}

func (e *watchStatsTestEnv) clockNow() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *watchStatsTestEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *watchStatsTestEnv) writeMediaFile(rel string, size int) string {
	e.t.Helper()
	full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		e.t.Fatal(err)
	}
	buf := make([]byte, size)
	copy(buf, []byte("0000ftypisom0000"))
	for i := 16; i < len(buf); i++ {
		buf[i] = byte(i % 251)
	}
	if err := os.WriteFile(full, buf, 0o644); err != nil {
		e.t.Fatal(err)
	}
	return full
}

func (e *watchStatsTestEnv) newSession(userID int64) *http.Cookie {
	e.t.Helper()
	tok, err := e.s.auth.CreateSession(context.Background(), userID)
	if err != nil {
		e.t.Fatal(err)
	}
	return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
}

func (e *watchStatsTestEnv) do(method, target, body, remoteAddr string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	if remoteAddr == "" {
		remoteAddr = testLoopbackPeer
	}
	req.RemoteAddr = remoteAddr
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *watchStatsTestEnv) countHistoryRows() int {
	e.t.Helper()
	var n int
	if err := e.s.db.ReadMain().QueryRow("SELECT COUNT(*) FROM watch_history").Scan(&n); err != nil {
		e.t.Fatalf("count watch_history: %v", err)
	}
	return n
}

func TestWatchStatsOptOutReEnableAndClear(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	relA := "Movies/Solaris (1972)/Solaris (1972).mp4"
	relB := "Movies/Stalker (1979)/Stalker (1979).mp4"

	// Default watch_stats_enabled is true.
	ov := e.do(http.MethodGet, "/api/v1/watch-stats/overview", "", testLoopbackPeer, e.owner, nil)
	if ov.Code != http.StatusOK {
		t.Fatalf("GET overview = %d: %s", ov.Code, ov.Body.String())
	}
	var initPayload struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(ov.Body.Bytes(), &initPayload); err != nil || !initPayload.Enabled {
		t.Fatalf("expected enabled=true by default, got %+v (err=%v)", initPayload, err)
	}

	// Turn watch_stats_enabled OFF.
	offRes := e.do(http.MethodPatch, "/api/v1/watch-stats/settings", `{"enabled":false}`, testLoopbackPeer, e.owner, nil)
	if offRes.Code != http.StatusOK {
		t.Fatalf("PATCH settings off = %d: %s", offRes.Code, offRes.Body.String())
	}
	if e.s.watchStatsEnabled(context.Background()) {
		t.Fatal("watchStatsEnabled returned true after opt-out")
	}

	// Simulate 45 seconds of playback + completion while opted out -> MUST write 0 rows.
	for _, step := range []float64{0, 15, 30, 45, 3550} {
		if step > 0 {
			e.advance(15 * time.Second)
		}
		body := fmt.Sprintf(`{"path":%q,"position_s":%v,"duration_s":3600,"play_mode":"direct_play","client_name":"Safari"}`, relA, step)
		rec := e.do(http.MethodPut, "/api/v1/player/progress", body, testPublicClientA, e.member1, nil)
		if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
			t.Fatalf("PUT progress = %d: %s", rec.Code, rec.Body.String())
		}
	}
	if got := e.countHistoryRows(); got != 0 {
		t.Fatalf("watch_history rows while opted out = %d, want 0", got)
	}

	// Re-enable watch_stats_enabled -> subsequent playback logs rows.
	onRes := e.do(http.MethodPatch, "/api/v1/watch-stats/settings", `{"enabled":true}`, testLoopbackPeer, e.owner, nil)
	if onRes.Code != http.StatusOK {
		t.Fatalf("PATCH settings on = %d: %s", onRes.Code, onRes.Body.String())
	}

	e.advance(10 * time.Second)
	for i, pos := range []float64{0, 15, 30} {
		if i > 0 {
			e.advance(15 * time.Second)
		}
		body := fmt.Sprintf(`{"path":%q,"position_s":%v,"duration_s":3600,"play_mode":"direct_play","client_name":"Safari"}`, relA, pos)
		rec := e.do(http.MethodPut, "/api/v1/player/progress", body, testPublicClientA, e.member1, nil)
		if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
			t.Fatalf("PUT progress member1 = %d: %s", rec.Code, rec.Body.String())
		}
	}
	for i, pos := range []float64{0, 15, 30} {
		if i > 0 {
			e.advance(15 * time.Second)
		}
		body := fmt.Sprintf(`{"path":%q,"position_s":%v,"duration_s":4000,"play_mode":"transcode","client_name":"Firefox"}`, relB, pos)
		rec := e.do(http.MethodPut, "/api/v1/player/progress", body, testPublicClientB, e.member2, nil)
		if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
			t.Fatalf("PUT progress member2 = %d: %s", rec.Code, rec.Body.String())
		}
	}
	if got := e.countHistoryRows(); got != 2 {
		t.Fatalf("watch_history rows after re-enable = %d, want 2", got)
	}

	// Scoped clear for member1 leaves member2's row intact.
	clrOne := e.do(http.MethodDelete, fmt.Sprintf("/api/v1/watch-stats/history?user_id=%d", e.member1ID), "", testLoopbackPeer, e.owner, nil)
	if clrOne.Code != http.StatusOK {
		t.Fatalf("DELETE scoped history = %d: %s", clrOne.Code, clrOne.Body.String())
	}
	if got := e.countHistoryRows(); got != 1 {
		t.Fatalf("watch_history rows after scoped clear = %d, want 1", got)
	}

	// Full clear wipes remaining history.
	clrAll := e.do(http.MethodDelete, "/api/v1/watch-stats/history", "", testLoopbackPeer, e.owner, nil)
	if clrAll.Code != http.StatusOK {
		t.Fatalf("DELETE all history = %d: %s", clrAll.Code, clrAll.Body.String())
	}
	if got := e.countHistoryRows(); got != 0 {
		t.Fatalf("watch_history rows after full clear = %d, want 0", got)
	}
}

func TestWatchStatsSeekJumpAntiSpoofing(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	rel := "Movies/Solaris (1972)/Solaris (1972).mp4"

	// Start at 0s on a 7200s movie, then 1s later seek straight to 5000s.
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":0,"duration_s":7200,"play_mode":"direct_play"}`, rel),
		testPublicClientA, e.member1, nil)
	e.advance(1 * time.Second)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":5000,"duration_s":7200,"play_mode":"direct_play"}`, rel),
		testPublicClientA, e.member1, nil)

	// Because 1s wall-clock clamps credit to <= 2s (< 20s threshold and not completed), 0 rows exist.
	if got := e.countHistoryRows(); got != 0 {
		t.Fatalf("expected 0 rows after 1s seek jump on uncompleted title, got %d", got)
	}

	// Now watch legitimately for 25s (5000s -> 5015s -> 5025s), then seek 5025s -> 7150s (completed) in 1s.
	e.advance(15 * time.Second)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":5015,"duration_s":7200,"play_mode":"direct_play"}`, rel),
		testPublicClientA, e.member1, nil)
	e.advance(10 * time.Second)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":5025,"duration_s":7200,"play_mode":"direct_play"}`, rel),
		testPublicClientA, e.member1, nil)

	// Pause for 5 minutes: paused ticks must credit 0s.
	e.advance(5 * time.Minute)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":5025,"duration_s":7200,"paused":true,"play_mode":"direct_play"}`, rel),
		testPublicClientA, e.member1, nil)

	// Unpause and immediately jump to end credits (7150s / 7200s) within 1 second.
	e.advance(1 * time.Second)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":7150,"duration_s":7200,"paused":false,"play_mode":"direct_play"}`, rel),
		testPublicClientA, e.member1, nil)

	var watchedSec int
	var completed int
	if err := e.s.db.ReadMain().QueryRow(
		"SELECT watched_sec, completed FROM watch_history WHERE user_id = ?", e.member1ID,
	).Scan(&watchedSec, &completed); err != nil {
		t.Fatalf("query watch_history: %v", err)
	}
	if completed != 1 {
		t.Fatalf("completed = %d, want 1", completed)
	}
	// Legitimate play was 25s + two 1s seek jumps (<= 2s each) = at most 29s, never thousands of seconds.
	if watchedSec < 25 || watchedSec > 32 {
		t.Fatalf("watched_sec = %d, want clamped between 25 and 32 (anti-spoof failed)", watchedSec)
	}
}

func TestWatchStatsNonOwnerIsolationAndAccessControl(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	ctx := context.Background()
	relOwner := "Movies/Stalker (1979)/Stalker (1979).mp4"
	relMember1 := "Movies/Solaris (1972)/Solaris (1972).mp4"
	relMember2 := "TV/Cosmos/Season 01/Cosmos - S01E01.mp4"

	// Record watch sessions for owner, member1, and member2.
	recordSession := func(cookie *http.Cookie, rel, mode string) {
		for i, pos := range []float64{0, 15, 30} {
			if i > 0 {
				e.advance(15 * time.Second)
			}
			body := fmt.Sprintf(`{"path":%q,"position_s":%v,"duration_s":3600,"play_mode":%q}`, rel, pos, mode)
			rec := e.do(http.MethodPut, "/api/v1/player/progress", body, testPublicClientA, cookie, nil)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
				t.Fatalf("seed progress %s = %d: %s", rel, rec.Code, rec.Body.String())
			}
		}
	}
	recordSession(e.owner, relOwner, "direct_play")
	recordSession(e.member2, relMember2, "transcode")
	recordSession(e.member1, relMember1, "direct_play")

	// Keep owner's stream live right now too so both owner and member1 are live.
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":45,"duration_s":3600,"play_mode":"direct_play"}`, relOwner),
		testPublicClientB, e.owner, nil)

	// 1. Anonymous gets 401 on every watch-stats endpoint.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/watch-stats/overview", ""},
		{http.MethodPatch, "/api/v1/watch-stats/settings", `{"enabled":false}`},
		{http.MethodDelete, "/api/v1/watch-stats/history", ""},
		{http.MethodPost, "/api/v1/watch-stats/streams/direct:0123456789abcdef0123456789abcdef/stop", ""},
	} {
		if rec := e.do(tc.method, tc.path, tc.body, testPublicClientA, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// 2. Member calling overview (even passing ?user_id=<ownerID>) ONLY sees their own data!
	mOv := e.do(http.MethodGet, fmt.Sprintf("/api/v1/watch-stats/overview?days=30&user_id=%d", e.ownerID), "", testPublicClientA, e.member1, nil)
	if mOv.Code != http.StatusOK {
		t.Fatalf("member GET overview = %d: %s", mOv.Code, mOv.Body.String())
	}
	rawMemberBody := mOv.Body.String()
	if strings.Contains(rawMemberBody, "Stalker") || strings.Contains(rawMemberBody, "Cosmos") || strings.Contains(rawMemberBody, `"bob"`) || strings.Contains(rawMemberBody, `"owner"`) {
		t.Fatalf("member overview leaked other users' activity: %s", rawMemberBody)
	}
	var memberPayload struct {
		IsOwner       bool                `json:"is_owner"`
		LiveStreams   []watchLiveStream   `json:"live_streams"`
		ActiveStreams []watchLiveStream   `json:"active_streams"`
		Totals        watchStatsTotals    `json:"totals"`
		TopUsers      []watchTopUser      `json:"top_users"`
		Users         []watchUserOption   `json:"users"`
		History       []watchHistoryEntry `json:"history"`
	}
	if err := json.Unmarshal(mOv.Body.Bytes(), &memberPayload); err != nil {
		t.Fatalf("unmarshal member overview: %v", err)
	}
	if memberPayload.IsOwner {
		t.Fatal("member overview reported is_owner=true")
	}
	if len(memberPayload.TopUsers) != 0 || len(memberPayload.Users) != 0 {
		t.Fatalf("member top_users/users = %+v / %+v, want empty", memberPayload.TopUsers, memberPayload.Users)
	}
	if memberPayload.Totals.TotalPlays != 1 {
		t.Fatalf("member total_plays = %d, want 1", memberPayload.Totals.TotalPlays)
	}
	if len(memberPayload.History) != 1 || memberPayload.History[0].UserID != e.member1ID || memberPayload.History[0].RelPath != "" {
		t.Fatalf("unexpected member history: %+v", memberPayload.History)
	}
	if len(memberPayload.LiveStreams) != 1 || memberPayload.LiveStreams[0].UserID != e.member1ID || memberPayload.LiveStreams[0].CanStop || len(memberPayload.ActiveStreams) != 1 {
		t.Fatalf("unexpected member live_streams: %+v", memberPayload.LiveStreams)
	}

	// 3. Owner overview sees all 3 users, top_users, daily points, mode_breakdown, and stoppable live streams.
	oOv := e.do(http.MethodGet, "/api/v1/watch-stats/overview?days=7", "", testLoopbackPeer, e.owner, nil)
	if oOv.Code != http.StatusOK {
		t.Fatalf("owner GET overview = %d: %s", oOv.Code, oOv.Body.String())
	}
	var ownerPayload struct {
		IsOwner       bool                `json:"is_owner"`
		LiveStreams   []watchLiveStream   `json:"live_streams"`
		Totals        watchStatsTotals    `json:"totals"`
		Daily         []watchDailyPoint   `json:"daily"`
		ModeBreakdown []watchModeStat     `json:"mode_breakdown"`
		TopUsers      []watchTopUser      `json:"top_users"`
		History       []watchHistoryEntry `json:"history"`
	}
	if err := json.Unmarshal(oOv.Body.Bytes(), &ownerPayload); err != nil {
		t.Fatalf("unmarshal owner overview: %v", err)
	}
	if !ownerPayload.IsOwner || ownerPayload.Totals.TotalPlays != 3 || ownerPayload.Totals.UniqueViewers != 3 {
		t.Fatalf("unexpected owner totals: %+v", ownerPayload.Totals)
	}
	if len(ownerPayload.Daily) != 7 || len(ownerPayload.TopUsers) != 3 || len(ownerPayload.ModeBreakdown) != 2 {
		t.Fatalf("unexpected owner breakdown: daily=%d top_users=%d modes=%d", len(ownerPayload.Daily), len(ownerPayload.TopUsers), len(ownerPayload.ModeBreakdown))
	}
	for _, ls := range ownerPayload.LiveStreams {
		if !ls.CanStop {
			t.Fatalf("owner live stream missing can_stop=true: %+v", ls)
		}
	}

	// 4. Member, Kid, and API keys (including owner admin API key) get 403 on settings, clear, and stop.
	_, ownerAdminKey, err := e.s.auth.CreateAPIKey(ctx, e.ownerID, "admin-key", []string{auth.ScopeRead, auth.ScopeWrite, auth.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}
	_, memberKey, err := e.s.auth.CreateAPIKey(ctx, e.member1ID, "member-key", []string{auth.ScopeRead, auth.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	adminRoutes := []struct {
		method, path, body string
	}{
		{http.MethodPatch, "/api/v1/watch-stats/settings", `{"enabled":false}`},
		{http.MethodDelete, "/api/v1/watch-stats/history", ""},
		{http.MethodPost, "/api/v1/watch-stats/streams/direct:0123456789abcdef0123456789abcdef/stop", ""},
	}
	for _, ar := range adminRoutes {
		if rec := e.do(ar.method, ar.path, ar.body, testPublicClientA, e.member1, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("member %s %s = %d, want 403", ar.method, ar.path, rec.Code)
		}
		if rec := e.do(ar.method, ar.path, ar.body, testPublicClientA, e.kid, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("kid %s %s = %d, want 403", ar.method, ar.path, rec.Code)
		}
		if rec := e.do(ar.method, ar.path, ar.body, testPublicClientA, nil, map[string]string{"X-Api-Key": memberKey}); rec.Code != http.StatusForbidden {
			t.Fatalf("member API key %s %s = %d, want 403", ar.method, ar.path, rec.Code)
		}
		if rec := e.do(ar.method, ar.path, ar.body, testLoopbackPeer, nil, map[string]string{"X-Api-Key": ownerAdminKey}); rec.Code != http.StatusForbidden {
			t.Fatalf("owner API key %s %s = %d, want 403 (must require interactive session)", ar.method, ar.path, rec.Code)
		}
	}
}

// gatingStreamWriter pauses after receiving the first chunk until unblocked, simulating a live
// long-running <video> range stream in progress when the server owner clicks Stop.
type gatingStreamWriter struct {
	header      http.Header
	status      int
	startedOnce sync.Once
	startedCh   chan struct{}
	gateCh      chan struct{}
	mu          sync.Mutex
	totalBytes  int
}

func newGatingStreamWriter() *gatingStreamWriter {
	return &gatingStreamWriter{
		header:    make(http.Header),
		startedCh: make(chan struct{}),
		gateCh:    make(chan struct{}),
	}
}

func (g *gatingStreamWriter) Header() http.Header { return g.header }

func (g *gatingStreamWriter) WriteHeader(code int) {
	if g.status == 0 {
		g.status = code
	}
}

func (g *gatingStreamWriter) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.status = http.StatusOK
	}
	g.mu.Lock()
	first := g.totalBytes == 0
	g.totalBytes += len(p)
	g.mu.Unlock()
	g.startedOnce.Do(func() { close(g.startedCh) })
	if !first {
		<-g.gateCh
	}
	return len(p), nil
}

func TestWatchStatsOwnerStopTerminatesActiveDirectStreamAndBlocksRangeRetry(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	rel := "Movies/Solaris (1972)/Solaris (1972).mp4"
	const fullSize = 512 << 10 // 512 KiB so io.CopyN needs multiple 32 KiB reads
	e.writeMediaFile(rel, fullSize)

	gw := newGatingStreamWriter()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/player/stream?path="+strings.ReplaceAll(rel, " ", "%20"), nil)
	req.RemoteAddr = testPublicClientA
	req.Header.Set("Range", "bytes=0-")
	req.AddCookie(e.member1)

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		e.h.ServeHTTP(gw, req)
	}()

	select {
	case <-gw.startedCh:
	case <-time.After(5 * time.Second):
		close(gw.gateCh)
		t.Fatal("direct stream did not begin writing")
	}

	// Owner sees the active direct stream in overview.
	ov := e.do(http.MethodGet, "/api/v1/watch-stats/overview", "", testLoopbackPeer, e.owner, nil)
	if ov.Code != http.StatusOK {
		close(gw.gateCh)
		t.Fatalf("owner overview = %d: %s", ov.Code, ov.Body.String())
	}
	var payload struct {
		LiveStreams []watchLiveStream `json:"live_streams"`
	}
	if err := json.Unmarshal(ov.Body.Bytes(), &payload); err != nil {
		close(gw.gateCh)
		t.Fatal(err)
	}
	var streamID string
	for _, ls := range payload.LiveStreams {
		if ls.UserID == e.member1ID && strings.HasPrefix(ls.ID, "direct:") {
			streamID = ls.ID
			break
		}
	}
	if streamID == "" {
		close(gw.gateCh)
		t.Fatalf("expected active direct:<key> stream for member1, got %+v", payload.LiveStreams)
	}

	// Owner stops the active direct stream; release the writer gate so ServeContent performs its next Read on ctxReadSeeker.
	stopRec := e.do(http.MethodPost, "/api/v1/watch-stats/streams/"+streamID+"/stop", "", testLoopbackPeer, e.owner, nil)
	close(gw.gateCh)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("POST stop stream = %d: %s", stopRec.Code, stopRec.Body.String())
	}

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("active direct stream did not terminate after owner stop")
	}

	gw.mu.Lock()
	delivered := gw.totalBytes
	gw.mu.Unlock()
	if delivered >= fullSize {
		t.Fatalf("stopped stream still delivered full file (%d >= %d bytes)", delivered, fullSize)
	}

	// Immediate browser <video> range retry MUST be rejected with 403 Forbidden by the 60s stop tombstone.
	retryRec := e.do(http.MethodGet, "/api/v1/player/stream?path="+strings.ReplaceAll(rel, " ", "%20"), "",
		testPublicClientA, e.member1, map[string]string{"Range": "bytes=65536-"})
	if retryRec.Code != http.StatusForbidden {
		t.Fatalf("immediate range retry after owner stop = %d, want 403: %s", retryRec.Code, retryRec.Body.String())
	}

	// Once the 60s stop tombstone expires, the user can play normally again.
	e.advance(61 * time.Second)
	afterRec := e.do(http.MethodGet, "/api/v1/player/stream?path="+strings.ReplaceAll(rel, " ", "%20"), "",
		testPublicClientA, e.member1, map[string]string{"Range": "bytes=0-1023"})
	if afterRec.Code != http.StatusPartialContent {
		t.Fatalf("range request after 60s tombstone expiry = %d, want 206", afterRec.Code)
	}
}

func TestWatchStatsConcurrentMultiIPAndPrivacy(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	relA := "Movies/Solaris (1972)/Solaris (1972).mp4"
	relB := "Movies/Stalker (1979)/Stalker (1979).mp4"

	// Member1 plays simultaneously from two distinct non-LAN public addresses.
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":25,"duration_s":3600,"play_mode":"direct_play"}`, relA),
		testPublicClientA, e.member1, nil)
	e.advance(25 * time.Second)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":50,"duration_s":3600,"play_mode":"transcode"}`, relB),
		testPublicClientB, e.member1, nil)

	// Member2 plays from loopback (LAN) + one public address -> only 1 non-LAN IP, so multi_ip must stay false.
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":40,"duration_s":3600,"play_mode":"direct_play"}`, relA),
		testLoopbackPeer, e.member2, nil)
	e.do(http.MethodPut, "/api/v1/player/progress",
		fmt.Sprintf(`{"path":%q,"position_s":42,"duration_s":3600,"play_mode":"direct_play"}`, relB),
		testPublicClientA, e.member2, nil)

	ov := e.do(http.MethodGet, "/api/v1/watch-stats/overview", "", testLoopbackPeer, e.owner, nil)
	if ov.Code != http.StatusOK {
		t.Fatalf("owner overview = %d: %s", ov.Code, ov.Body.String())
	}
	raw := ov.Body.String()
	if strings.Contains(raw, "198.51.100.11") || strings.Contains(raw, "203.0.113.22") {
		t.Fatalf("overview leaked raw client IP address: %s", raw)
	}
	var parsed struct {
		MultiIPUsers int               `json:"multi_ip_users"`
		LiveStreams  []watchLiveStream `json:"live_streams"`
	}
	if err := json.Unmarshal(ov.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.MultiIPUsers != 1 {
		t.Fatalf("multi_ip_users = %d, want 1", parsed.MultiIPUsers)
	}
	foundM1Multi := false
	for _, ls := range parsed.LiveStreams {
		if ls.UserID == e.member1ID {
			if !ls.MultiIP {
				t.Fatalf("expected multi_ip=true on member1 stream: %+v", ls)
			}
			foundM1Multi = true
		}
		if ls.UserID == e.member2ID && ls.MultiIP {
			t.Fatalf("expected multi_ip=false on member2 (LAN + 1 public IP): %+v", ls)
		}
	}
	if !foundM1Multi {
		t.Fatalf("member1 streams missing from live_streams: %+v", parsed.LiveStreams)
	}

	// System Pulse also surfaces multi_ip_users without breaking existing telemetry fields.
	pulse := e.do(http.MethodGet, "/api/v1/system/pulse", "", testLoopbackPeer, e.owner, nil)
	if pulse.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/pulse = %d: %s", pulse.Code, pulse.Body.String())
	}
	var pulsePayload struct {
		MultiIPUsers   int                  `json:"multi_ip_users"`
		ActiveWatchers []activeWatcherEntry `json:"active_watchers"`
	}
	if err := json.Unmarshal(pulse.Body.Bytes(), &pulsePayload); err != nil {
		t.Fatal(err)
	}
	if pulsePayload.MultiIPUsers != 1 {
		t.Fatalf("pulse multi_ip_users = %d, want 1", pulsePayload.MultiIPUsers)
	}

	// Disabling member1 terminates their active watch streams immediately.
	disRec := e.do(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", e.member1ID), `{"disabled":true}`, testLoopbackPeer, e.owner, nil)
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable member1 = %d: %s", disRec.Code, disRec.Body.String())
	}
	ovAfter := e.do(http.MethodGet, "/api/v1/watch-stats/overview", "", testLoopbackPeer, e.owner, nil)
	var afterParsed struct {
		MultiIPUsers int               `json:"multi_ip_users"`
		LiveStreams  []watchLiveStream `json:"live_streams"`
	}
	if err := json.Unmarshal(ovAfter.Body.Bytes(), &afterParsed); err != nil {
		t.Fatal(err)
	}
	for _, ls := range afterParsed.LiveStreams {
		if ls.UserID == e.member1ID {
			t.Fatalf("disabled member1 still has live stream: %+v", ls)
		}
	}
	if afterParsed.MultiIPUsers != 0 {
		t.Fatalf("multi_ip_users after disabling member1 = %d, want 0", afterParsed.MultiIPUsers)
	}
}

func TestWatchStatsRetentionAndResetAllData(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	ctx := context.Background()
	now := e.clockNow()
	oldTS := now.AddDate(0, 0, -400).Format(time.RFC3339)
	recentTS := now.AddDate(0, 0, -10).Format(time.RFC3339)

	if _, err := e.s.db.Main.ExecContext(ctx, `
		INSERT INTO watch_history (session_key, user_id, username, media_type, title, started_at, updated_at, watched_sec, duration_s, completed)
		VALUES
			('old-sess-1', ?, 'alice', 'movie', 'Old Film', ?, ?, 1800, 3600, 1),
			('recent-sess-1', ?, 'alice', 'movie', 'Recent Film', ?, ?, 2400, 3600, 1)
	`, e.member1ID, oldTS, oldTS, e.member1ID, recentTS, recentTS); err != nil {
		t.Fatalf("seed watch_history: %v", err)
	}

	rep := e.s.db.Maintain(ctx, now)
	if rep.OldWatchHistoryPruned != 1 {
		t.Fatalf("OldWatchHistoryPruned = %d, want 1", rep.OldWatchHistoryPruned)
	}
	if got := e.countHistoryRows(); got != 1 {
		t.Fatalf("remaining watch_history rows after Maintain = %d, want 1", got)
	}

	if err := e.s.db.ResetAllData(ctx); err != nil {
		t.Fatalf("ResetAllData: %v", err)
	}
	if got := e.countHistoryRows(); got != 0 {
		t.Fatalf("watch_history rows after ResetAllData = %d, want 0", got)
	}
}

func TestWatchStatsOwnerStopCustomMessageTombstoneAndSSE(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	rel := "Movies/Solaris (1972)/Solaris (1972).mp4"
	const fullSize = 512 << 10
	e.writeMediaFile(rel, fullSize)

	evCh, unsub := e.s.events.Subscribe()
	defer unsub()

	gw := newGatingStreamWriter()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/player/stream?path="+strings.ReplaceAll(rel, " ", "%20"), nil)
	req.RemoteAddr = testPublicClientA
	req.Header.Set("Range", "bytes=0-")
	req.AddCookie(e.member1)

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		e.h.ServeHTTP(gw, req)
	}()

	select {
	case <-gw.startedCh:
	case <-time.After(5 * time.Second):
		close(gw.gateCh)
		t.Fatal("direct stream did not begin writing")
	}

	ov := e.do(http.MethodGet, "/api/v1/watch-stats/overview", "", testLoopbackPeer, e.owner, nil)
	var payload struct {
		LiveStreams []watchLiveStream `json:"live_streams"`
	}
	if err := json.Unmarshal(ov.Body.Bytes(), &payload); err != nil {
		close(gw.gateCh)
		t.Fatal(err)
	}
	var streamID string
	for _, ls := range payload.LiveStreams {
		if ls.UserID == e.member1ID && strings.HasPrefix(ls.ID, "direct:") {
			streamID = ls.ID
			break
		}
	}
	if streamID == "" {
		close(gw.gateCh)
		t.Fatalf("missing active direct stream for member1: %+v", payload.LiveStreams)
	}

	stopBody := `{"message":"Server maintenance starting in 2 minutes\u0007\nPlease save your spot!"}`
	stopRec := e.do(http.MethodPost, "/api/v1/watch-stats/streams/"+streamID+"/stop", stopBody, testLoopbackPeer, e.owner, nil)
	close(gw.gateCh)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("POST stop stream with custom message = %d: %s", stopRec.Code, stopRec.Body.String())
	}
	<-doneCh

	wantMsg := "Server maintenance starting in 2 minutes Please save your spot!"

	// Subsequent Range retry within 60s returns 403 JSON with code="stream_terminated" and sanitized message.
	retryRec := e.do(http.MethodGet, "/api/v1/player/stream?path="+strings.ReplaceAll(rel, " ", "%20"), "",
		testPublicClientA, e.member1, map[string]string{"Range": "bytes=65536-"})
	if retryRec.Code != http.StatusForbidden {
		t.Fatalf("range retry = %d, want 403: %s", retryRec.Code, retryRec.Body.String())
	}
	var tombErr struct {
		Error   string `json:"error"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(retryRec.Body.Bytes(), &tombErr); err != nil {
		t.Fatalf("unmarshal 403 tombstone JSON: %v (%s)", err, retryRec.Body.String())
	}
	if tombErr.Error != "stream stopped by server owner" || tombErr.Code != "stream_terminated" || tombErr.Message != wantMsg {
		t.Fatalf("unexpected 403 tombstone JSON: %+v", tombErr)
	}

	// Verify SSE event "player.stream_terminated" was published with stream_id, user_id, title, and message.
	foundTermEvent := false
drainEvents:
	for {
		select {
		case ev := <-evCh:
			if ev.Type == "player.stream_terminated" {
				foundTermEvent = true
				if ev.Data["stream_id"] != streamID || ev.Data["message"] != wantMsg {
					t.Fatalf("unexpected player.stream_terminated payload: %+v", ev.Data)
				}
			}
		default:
			break drainEvents
		}
	}
	if !foundTermEvent {
		t.Fatal("expected player.stream_terminated SSE event to be published")
	}
}

func TestWatchStatsHeatmapAndRecapMetrics(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	ctx := context.Background()

	// Seed deterministic watch_history rows across consecutive days, hours, weekdays, movies & TV.
	// e.now is Monday 2026-12-28T18:00:00Z.
	// Day -2: Saturday 2026-12-26 at 21:00 UTC (1 play, completed, direct_play, movie Solaris, 3600s)
	// Day -1: Sunday   2026-12-27 at 21:15 UTC (1 play, completed, direct_play, movie Solaris, 3600s)
	// Day  0: Monday   2026-12-28 at 21:30 UTC (1 play, completed, direct_play, tv Cosmos, 1800s)
	// Day  0: Monday   2026-12-28 at 14:00 UTC (1 play, uncompleted, transcode, tv Cosmos, 1800s)
	rows := []struct {
		key       string
		mtype     string
		title     string
		mode      string
		startedAt string
		sec       int
		comp      int
	}{
		{"recap-1", "movie", "Solaris", "direct_play", "2026-12-26T21:00:00Z", 3600, 1},
		{"recap-2", "movie", "Solaris", "direct_play", "2026-12-27T21:15:00Z", 3600, 1},
		{"recap-3", "tv", "Cosmos", "direct_play", "2026-12-28T21:30:00Z", 1800, 1},
		{"recap-4", "tv", "Cosmos", "transcode", "2026-12-28T14:00:00Z", 1800, 0},
	}
	for _, r := range rows {
		if _, err := e.s.db.Main.ExecContext(ctx, `
			INSERT INTO watch_history (session_key, user_id, username, media_type, title, play_mode, started_at, updated_at, watched_sec, duration_s, completed)
			VALUES (?, ?, 'alice', ?, ?, ?, ?, ?, ?, 3600, ?)`,
			r.key, e.member1ID, r.mtype, r.title, r.mode, r.startedAt, r.startedAt, r.sec, r.comp,
		); err != nil {
			t.Fatalf("seed recap row %s: %v", r.key, err)
		}
	}

	ov := e.do(http.MethodGet, "/api/v1/watch-stats/overview?days=30", "", testLoopbackPeer, e.owner, nil)
	if ov.Code != http.StatusOK {
		t.Fatalf("GET overview = %d: %s", ov.Code, ov.Body.String())
	}
	var parsed struct {
		HourlyActivity  [24]int         `json:"hourly_activity"`
		WeekdayActivity [7]int          `json:"weekday_activity"`
		Recap           watchStatsRecap `json:"recap"`
	}
	if err := json.Unmarshal(ov.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal overview heatmap/recap: %v", err)
	}

	// Hour 21 had 3 plays, hour 14 had 1 play.
	if parsed.HourlyActivity[21] != 3 || parsed.HourlyActivity[14] != 1 || parsed.HourlyActivity[0] != 0 {
		t.Fatalf("unexpected hourly_activity: %v", parsed.HourlyActivity)
	}
	// Saturday (6)=1, Sunday (0)=1, Monday (1)=2.
	if parsed.WeekdayActivity[1] != 2 || parsed.WeekdayActivity[0] != 1 || parsed.WeekdayActivity[6] != 1 {
		t.Fatalf("unexpected weekday_activity: %v", parsed.WeekdayActivity)
	}
	// Total watched = 10800s = 3.0 hours, 4 plays, 3 completed (75%), 3 direct_play (75%), 3 active consecutive days.
	if parsed.Recap.TotalHours != 3.0 ||
		parsed.Recap.TotalPlays != 4 ||
		parsed.Recap.CompletedPlays != 3 ||
		parsed.Recap.CompletionRatePct != 75 ||
		parsed.Recap.TopMovie != "Solaris" ||
		parsed.Recap.TopShow != "Cosmos" ||
		parsed.Recap.PeakDay != "Monday" ||
		parsed.Recap.PeakHour != "21:00" ||
		parsed.Recap.ActiveDays != 3 ||
		parsed.Recap.LongestStreakDays != 3 ||
		parsed.Recap.DirectPlayPct != 75 {
		t.Fatalf("unexpected recap metrics: %+v", parsed.Recap)
	}
}
