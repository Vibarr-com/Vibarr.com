package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/events"
)

type watchPartyTestEnv struct {
	t         *testing.T
	s         *Server
	mux       *http.ServeMux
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
	adultID   int64
	kidsID    int64
}

func newWatchPartyTestEnv(t *testing.T) *watchPartyTestEnv {
	t.Helper()
	s := newInternalTestServer(t)
	t.Cleanup(s.ShutdownLiveTranscodes)
	t.Cleanup(s.resetWatchParties)

	ctx := context.Background()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/watch-party/rooms", s.auth.Require(s.handleCreateWatchPartyRoom))
	mux.HandleFunc("GET /api/v1/watch-party/rooms/{code}", s.auth.Require(s.handleGetWatchPartyRoom))
	mux.HandleFunc("POST /api/v1/watch-party/rooms/{code}/join", s.auth.Require(s.handleJoinWatchPartyRoom))
	mux.HandleFunc("POST /api/v1/watch-party/rooms/{code}/state", s.auth.Require(s.handleUpdateWatchPartyState))
	mux.HandleFunc("POST /api/v1/watch-party/rooms/{code}/react", s.auth.Require(s.handleReactWatchPartyRoom))
	mux.HandleFunc("POST /api/v1/watch-party/rooms/{code}/leave", s.auth.Require(s.handleLeaveWatchPartyRoom))

	env := &watchPartyTestEnv{
		t:   t,
		s:   s,
		mux: mux,
		now: time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC),
	}
	hub := s.watchPartyHub()
	hub.mu.Lock()
	hub.nowFn = env.clockNow
	hub.mu.Unlock()

	owner, err := s.auth.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "alice", Password: "memberpass123", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "bob", Password: "memberpass456", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "junior", Password: "kidpass12345", Role: "kid", MaxRating: "G"})
	if err != nil {
		t.Fatal(err)
	}

	mkCookie := func(uid int64) *http.Cookie {
		tok, cerr := s.auth.CreateSession(ctx, uid)
		if cerr != nil {
			t.Fatal(cerr)
		}
		return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	}
	env.ownerID, env.owner = owner.ID, mkCookie(owner.ID)
	env.member1ID, env.member1 = m1.ID, mkCookie(m1.ID)
	env.member2ID, env.member2 = m2.ID, mkCookie(m2.ID)
	env.kidID, env.kid = kid.ID, mkCookie(kid.ID)

	nowStr := env.now.Format(time.RFC3339)
	if err := s.db.Main.QueryRowContext(ctx,
		`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at) VALUES ('movie', 'Night Thriller', 2024, 1, ?, ?) RETURNING id`,
		nowStr, nowStr,
	).Scan(&env.adultID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Main.ExecContext(ctx,
		`INSERT INTO slots (title_id, label, profile, status, file_path, created_at, updated_at) VALUES (?, 'Primary', 'any', 'available', 'Movies/Night Thriller/Night.mp4', ?, ?)`,
		env.adultID, nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Main.QueryRowContext(ctx,
		`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at) VALUES ('movie', 'Space Puppies', 2024, 1, ?, ?) RETURNING id`,
		nowStr, nowStr,
	).Scan(&env.kidsID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Main.ExecContext(ctx,
		`INSERT INTO slots (title_id, label, profile, status, file_path, created_at, updated_at) VALUES (?, 'Primary', 'any', 'available', 'Movies/Space Puppies/Puppies.mp4', ?, ?)`,
		env.kidsID, nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Main.ExecContext(ctx,
		`INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) VALUES (?, ?, ?)`,
		env.kidID, env.kidsID, nowStr,
	); err != nil {
		t.Fatal(err)
	}

	return env
}

func (e *watchPartyTestEnv) clockNow() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *watchPartyTestEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *watchPartyTestEnv) do(method, target, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	e.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.RemoteAddr = "127.0.0.1:55000"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func TestWatchPartySyncClockHostHandoffReactionsAndSSE(t *testing.T) {
	e := newWatchPartyTestEnv(t)
	evCh, unsub := e.s.events.Subscribe()
	defer unsub()

	// Anonymous access is blocked across every Watch Party route.
	for _, tc := range []struct{ m, p, b string }{
		{http.MethodPost, "/api/v1/watch-party/rooms", `{"title_id":1}`},
		{http.MethodGet, "/api/v1/watch-party/rooms/ABCDEF", ""},
		{http.MethodPost, "/api/v1/watch-party/rooms/ABCDEF/join", ""},
		{http.MethodPost, "/api/v1/watch-party/rooms/ABCDEF/state", `{"playing":true}`},
		{http.MethodPost, "/api/v1/watch-party/rooms/ABCDEF/react", `{"emoji":"🔥"}`},
		{http.MethodPost, "/api/v1/watch-party/rooms/ABCDEF/leave", ""},
	} {
		if rec := e.do(tc.m, tc.p, tc.b, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s = %d, want 401", tc.m, tc.p, rec.Code)
		}
	}

	// Owner creates a room for Night Thriller at position 100s, playing=true, rate=1.5, controller_only_host=true.
	createRec := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d,"playing":true,"position_sec":100,"playback_rate":1.5,"controller_only_host":true}`, e.adultID),
		e.owner)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create room = %d: %s", createRec.Code, createRec.Body.String())
	}
	var snap watchPartySnapshot
	if err := json.Unmarshal(createRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Code) != 6 || snap.HostUserID != e.ownerID || snap.Title != "Night Thriller" || len(snap.Participants) != 1 {
		t.Fatalf("unexpected created room snapshot: %+v", snap)
	}

	// Member1 and Member2 join (in order: alice then bob).
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+strings.ToLower(snap.Code)+"/join", "", e.member1); r.Code != http.StatusOK {
		t.Fatalf("member1 join = %d: %s", r.Code, r.Body.String())
	}
	e.advance(2 * time.Second)
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/join", "", e.member2); r.Code != http.StatusOK {
		t.Fatalf("member2 join = %d: %s", r.Code, r.Body.String())
	}

	// Advance clock by another 8 seconds (10s total elapsed at 1.5x -> current_position_sec should be 115.0s).
	e.advance(8 * time.Second)
	getRec := e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+snap.Code, "", e.member1)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET room = %d: %s", getRec.Code, getRec.Body.String())
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if math.Abs(snap.CurrentPositionSec-115.0) > 0.01 || len(snap.Participants) != 3 {
		t.Fatalf("expected live current_position_sec=115.0 with 3 participants, got pos=%v parts=%d", snap.CurrentPositionSec, len(snap.Participants))
	}

	// Non-host cannot update playback state while controller_only_host is true.
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/state", `{"playing":false}`, e.member1); r.Code != http.StatusForbidden {
		t.Fatalf("non-host state update when locked = %d, want 403", r.Code)
	}

	// Host unlocks controller_only_host=false and pauses -> freezes live clock at 115.0s and increments seq.
	stRec := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/state", `{"playing":false,"controller_only_host":false}`, e.owner)
	if stRec.Code != http.StatusOK {
		t.Fatalf("host state update = %d: %s", stRec.Code, stRec.Body.String())
	}
	if err := json.Unmarshal(stRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Playing || math.Abs(snap.PositionSec-115.0) > 0.01 || snap.Seq != 2 {
		t.Fatalf("expected paused at 115.0s seq=2, got %+v", snap)
	}

	// Now Member1 CAN seek and resume because controller_only_host is false.
	stRec2 := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/state", `{"playing":true,"position_sec":300,"playback_rate":1.0}`, e.member1)
	if stRec2.Code != http.StatusOK {
		t.Fatalf("member1 unlocked state update = %d: %s", stRec2.Code, stRec2.Body.String())
	}

	// Reactions, chat sanitization (max 160 runes), ring buffer cap (40 stored, 30 returned), and 10/10s rate limit.
	longText := "Hello\x00\x07\nWorld " + strings.Repeat("🔥", 200)
	longBody, _ := json.Marshal(map[string]string{"text": longText})
	reactRec := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/react",
		string(longBody), e.member1)
	if reactRec.Code != http.StatusOK {
		t.Fatalf("POST react = %d: %s", reactRec.Code, reactRec.Body.String())
	}
	var reactOut struct {
		Message watchPartyMessage `json:"message"`
	}
	if err := json.Unmarshal(reactRec.Body.Bytes(), &reactOut); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(reactOut.Message.Text, "\x00\x07\n") || utf8.RuneCountInString(reactOut.Message.Text) > 160 {
		t.Fatalf("chat sanitization failed: len=%d text=%q", utf8.RuneCountInString(reactOut.Message.Text), reactOut.Message.Text)
	}

	// Member2 sends 10 reactions inside 10s (all succeed), 11th returns 429 Too Many Requests.
	for i := 0; i < 10; i++ {
		r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/react", `{"emoji":"🔥"}`, e.member2)
		if r.Code != http.StatusOK {
			t.Fatalf("reaction %d = %d, want 200", i, r.Code)
		}
	}
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/react", `{"emoji":"👍"}`, e.member2); r.Code != http.StatusTooManyRequests {
		t.Fatalf("11th reaction in 10s = %d, want 429", r.Code)
	}

	// Advance clock across 4 batches to post >40 messages and confirm GET returns recent 30 while internal ring caps at 40.
	for batch := 0; batch < 4; batch++ {
		e.advance(11 * time.Second)
		for j := 0; j < 9; j++ {
			r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/react",
				fmt.Sprintf(`{"text":"msg-%d-%d"}`, batch, j), e.member2)
			if r.Code != http.StatusOK {
				t.Fatalf("batch %d msg %d = %d", batch, j, r.Code)
			}
		}
	}
	getAfterChat := e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+snap.Code, "", e.member1)
	if err := json.Unmarshal(getAfterChat.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 30 {
		t.Fatalf("expected recent 30 messages in snapshot, got %d", len(snap.Messages))
	}

	// Host (owner) leaves -> oldest remaining participant (member1 / alice) MUST be promoted to host!
	leaveOwner := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/leave", "", e.owner)
	if leaveOwner.Code != http.StatusOK {
		t.Fatalf("owner leave = %d: %s", leaveOwner.Code, leaveOwner.Body.String())
	}
	var leaveRes struct {
		Left       bool  `json:"left"`
		Closed     bool  `json:"closed"`
		HostUserID int64 `json:"host_user_id"`
	}
	if err := json.Unmarshal(leaveOwner.Body.Bytes(), &leaveRes); err != nil {
		t.Fatal(err)
	}
	if !leaveRes.Left || leaveRes.Closed || leaveRes.HostUserID != e.member1ID {
		t.Fatalf("expected host handoff to member1 (%d), got %+v", e.member1ID, leaveRes)
	}

	// Confirm SSE bus received watch_party.updated, watch_party.state, and watch_party.chat events.
	seenTypes := map[string]bool{}
drain:
	for {
		select {
		case ev := <-evCh:
			seenTypes[ev.Type] = true
		default:
			break drain
		}
	}
	for _, wantType := range []string{"watch_party.updated", "watch_party.state", "watch_party.chat"} {
		if !seenTypes[wantType] {
			t.Fatalf("missing expected SSE event %q (seen=%v)", wantType, seenTypes)
		}
	}

	// Remaining members leave -> room closes cleanly and subsequent GET returns 404.
	e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/leave", "", e.member1)
	lastLeave := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/leave", "", e.member2)
	if err := json.Unmarshal(lastLeave.Body.Bytes(), &leaveRes); err != nil || !leaveRes.Closed {
		t.Fatalf("expected closed=true when last participant leaves, got %+v", leaveRes)
	}
	if r := e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+snap.Code, "", e.member1); r.Code != http.StatusNotFound {
		t.Fatalf("GET closed room = %d, want 404", r.Code)
	}
}

func TestWatchPartyKidAllowlistEnforcementAndIdlePruning(t *testing.T) {
	e := newWatchPartyTestEnv(t)

	// 1. Kid CANNOT create a Watch Party for an unapproved adult movie (by title_id or by rel_path).
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d}`, e.adultID), e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid create unapproved title room = %d, want 403", r.Code)
	}
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		`{"rel_path":"Movies/Night Thriller/Night.mp4"}`, e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid create unapproved rel_path room = %d, want 403", r.Code)
	}

	// 2. Member creates an adult room; Kid CANNOT view (GET) or join (POST /join) that room!
	adultCreate := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d}`, e.adultID), e.member1)
	if adultCreate.Code != http.StatusCreated {
		t.Fatalf("member1 create adult room = %d: %s", adultCreate.Code, adultCreate.Body.String())
	}
	var adultSnap watchPartySnapshot
	_ = json.Unmarshal(adultCreate.Body.Bytes(), &adultSnap)

	if r := e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+adultSnap.Code, "", e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid GET adult room = %d, want 403", r.Code)
	}
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+adultSnap.Code+"/join", "", e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid JOIN adult room = %d, want 403", r.Code)
	}

	// 3. Member creates a room for Space Puppies (on kid's allowlist) -> Kid CAN join, view, and react.
	kidsCreate := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d}`, e.kidsID), e.member1)
	if kidsCreate.Code != http.StatusCreated {
		t.Fatalf("member1 create kids room = %d", kidsCreate.Code)
	}
	var kidsSnap watchPartySnapshot
	_ = json.Unmarshal(kidsCreate.Body.Bytes(), &kidsSnap)

	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+kidsSnap.Code+"/join", "", e.kid); r.Code != http.StatusOK {
		t.Fatalf("kid join approved room = %d: %s", r.Code, r.Body.String())
	}
	if !e.s.allowWatchPartyOrPlayerSSE(&auth.User{ID: e.kidID, Role: "kid"}, events.Event{
		Type: "watch_party.state",
		Data: map[string]any{"code": kidsSnap.Code},
	}) {
		t.Fatal("expected joined kid to receive watch_party.state SSE for approved room")
	}
	if e.s.allowWatchPartyOrPlayerSSE(&auth.User{ID: e.kidID, Role: "kid"}, events.Event{
		Type: "watch_party.state",
		Data: map[string]any{"code": adultSnap.Code},
	}) {
		t.Fatal("kid must never receive SSE for unjoined adult room")
	}

	// If host switches the room's rel_path to the unapproved adult movie, kid is automatically evicted and blocked!
	sw := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+kidsSnap.Code+"/state",
		`{"rel_path":"Movies/Night Thriller/Night.mp4","position_sec":0}`, e.member1)
	if sw.Code != http.StatusOK {
		t.Fatalf("host switch media = %d: %s", sw.Code, sw.Body.String())
	}
	if r := e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+kidsSnap.Code, "", e.kid); r.Code != http.StatusForbidden {
		t.Fatalf("kid GET after room switched to adult movie = %d, want 403", r.Code)
	}

	// 4. Rooms idle > 4h auto-prune.
	e.advance(4*time.Hour + 2*time.Minute)
	if r := e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+adultSnap.Code, "", e.member1); r.Code != http.StatusNotFound {
		t.Fatalf("expected idle >4h room to auto-prune (404), got %d", r.Code)
	}
}

func TestWatchPartyConcurrentRaceStress(t *testing.T) {
	e := newWatchPartyTestEnv(t)
	createRec := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d,"playing":true,"controller_only_host":false}`, e.kidsID), e.owner)
	if createRec.Code != http.StatusCreated {
		t.Fatal(createRec.Body.String())
	}
	var snap watchPartySnapshot
	_ = json.Unmarshal(createRec.Body.Bytes(), &snap)

	var wg sync.WaitGroup
	cookies := []*http.Cookie{e.owner, e.member1, e.member2, e.kid}
	for _, c := range cookies {
		cookie := c
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/join", "", cookie)
			for i := 0; i < 6; i++ {
				e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/state",
					fmt.Sprintf(`{"playing":true,"position_sec":%d}`, i*10), cookie)
				e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+snap.Code+"/react", `{"emoji":"👏"}`, cookie)
				e.do(http.MethodGet, "/api/v1/watch-party/rooms/"+snap.Code, "", cookie)
			}
		}()
	}
	wg.Wait()
}

func TestWatchPartyRejectsMismatchedIdentifiersAndCapsHostedRooms(t *testing.T) {
	e := newWatchPartyTestEnv(t)
	ctx := context.Background()
	nowStr := e.now.Format(time.RFC3339)

	// Insert an adult TV show + episode to verify a kid cannot smuggle adult episode_id or rel_path with kidsID.
	var adultShowID, adultEpID int64
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at) VALUES ('tv', 'Restricted Drama', 2025, 1, ?, ?) RETURNING id`,
		nowStr, nowStr,
	).Scan(&adultShowID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 1, 'Secret Pilot', 'available', 'TV/Restricted Drama/S01E01.mkv', ?, ?) RETURNING id`,
		adultShowID, nowStr, nowStr,
	).Scan(&adultEpID); err != nil {
		t.Fatal(err)
	}

	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d,"episode_id":%d}`, e.kidsID, adultEpID), e.kid); r.Code != http.StatusBadRequest && r.Code != http.StatusForbidden {
		t.Fatalf("kid smuggling mismatched episode_id with allowed title_id = %d: %s", r.Code, r.Body.String())
	}
	if r := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d,"rel_path":"Movies/Night Thriller/Night.mp4"}`, e.kidsID), e.kid); r.Code != http.StatusBadRequest && r.Code != http.StatusForbidden {
		t.Fatalf("kid smuggling mismatched rel_path with allowed title_id = %d: %s", r.Code, r.Body.String())
	}

	// Verify per-host room cap prevents exhausting the global room pool when active participants join.
	var codes []string
	for i := 0; i < watchPartyMaxHostedUser; i++ {
		rec := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
			fmt.Sprintf(`{"title_id":%d}`, e.adultID), e.member1)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create room %d = %d: %s", i+1, rec.Code, rec.Body.String())
		}
		var sn watchPartySnapshot
		_ = json.Unmarshal(rec.Body.Bytes(), &sn)
		codes = append(codes, sn.Code)
		if jr := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+sn.Code+"/join", "", e.member2); jr.Code != http.StatusOK {
			t.Fatalf("member2 join room %d = %d", i+1, jr.Code)
		}
	}
	if over := e.do(http.MethodPost, "/api/v1/watch-party/rooms",
		fmt.Sprintf(`{"title_id":%d}`, e.adultID), e.member1); over.Code != http.StatusTooManyRequests {
		t.Fatalf("exceeding per-host active room cap = %d, want 429", over.Code)
	}
}

func TestWatchPartyCapsRoomsPerParticipant(t *testing.T) {
	e := newWatchPartyTestEnv(t)
	body := fmt.Sprintf(`{"title_id":%d}`, e.adultID)

	handOff := func() *httptest.ResponseRecorder {
		t.Helper()
		rec := e.do(http.MethodPost, "/api/v1/watch-party/rooms", body, e.member1)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
		}
		var sn watchPartySnapshot
		_ = json.Unmarshal(rec.Body.Bytes(), &sn)
		jr := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+sn.Code+"/join", "", e.member2)
		if jr.Code != http.StatusOK {
			return jr
		}
		if lr := e.do(http.MethodPost, "/api/v1/watch-party/rooms/"+sn.Code+"/leave", "", e.member1); lr.Code != http.StatusOK {
			t.Fatalf("leave = %d: %s", lr.Code, lr.Body.String())
		}
		return jr
	}

	for i := 0; i < watchPartyMaxJoinedUser; i++ {
		if jr := handOff(); jr.Code != http.StatusOK {
			t.Fatalf("join %d = %d: %s", i+1, jr.Code, jr.Body.String())
		}
	}
	if jr := handOff(); jr.Code != http.StatusTooManyRequests {
		t.Fatalf("join beyond the per-user room cap = %d, want 429", jr.Code)
	}

	hub := e.s.watchPartyHub()
	hub.mu.Lock()
	inRooms := hub.roomsJoinedLocked(e.member2ID, "")
	total := len(hub.rooms)
	hub.mu.Unlock()
	if inRooms != watchPartyMaxJoinedUser || total != watchPartyMaxJoinedUser+1 {
		t.Fatalf("member sits in %d rooms of %d, want %d of %d", inRooms, total, watchPartyMaxJoinedUser, watchPartyMaxJoinedUser+1)
	}

	// Closing the player never leaves a room, so rooms not checked in to must stop counting.
	e.advance(watchPartyUnseenAfter + time.Minute)
	if jr := handOff(); jr.Code != http.StatusOK {
		t.Fatalf("join after walking away from the old rooms = %d: %s", jr.Code, jr.Body.String())
	}
	hub.mu.Lock()
	inRooms, total = hub.roomsJoinedLocked(e.member2ID, ""), len(hub.rooms)
	hub.mu.Unlock()
	if inRooms != 1 || total != 1 {
		t.Fatalf("after walking away member sits in %d rooms of %d, want 1 of 1", inRooms, total)
	}
}

func TestWatchPartyEvictedHostHandsRoomOver(t *testing.T) {
	e := newWatchPartyTestEnv(t)
	kidsBody := fmt.Sprintf(`{"title_id":%d,"controller_only_host":false}`, e.kidsID)

	rec := e.do(http.MethodPost, "/api/v1/watch-party/rooms", kidsBody, e.kid)
	if rec.Code != http.StatusCreated {
		t.Fatalf("kid create = %d: %s", rec.Code, rec.Body.String())
	}
	var sn watchPartySnapshot
	_ = json.Unmarshal(rec.Body.Bytes(), &sn)
	room := "/api/v1/watch-party/rooms/" + sn.Code
	if jr := e.do(http.MethodPost, room+"/join", "", e.member1); jr.Code != http.StatusOK {
		t.Fatalf("member join = %d: %s", jr.Code, jr.Body.String())
	}
	st := e.do(http.MethodPost, room+"/state", fmt.Sprintf(`{"title_id":%d}`, e.adultID), e.member1)
	if st.Code != http.StatusOK {
		t.Fatalf("media change = %d: %s", st.Code, st.Body.String())
	}
	_ = json.Unmarshal(st.Body.Bytes(), &sn)
	if len(sn.Participants) != 1 || sn.HostUserID != e.member1ID {
		t.Fatalf("after eviction host = %d with %d participants, want host %d alone", sn.HostUserID, len(sn.Participants), e.member1ID)
	}
	if again := e.do(http.MethodPost, "/api/v1/watch-party/rooms", kidsBody, e.kid); again.Code != http.StatusCreated {
		t.Fatalf("kid second create = %d: %s", again.Code, again.Body.String())
	}
	if gr := e.do(http.MethodGet, room, "", e.member1); gr.Code != http.StatusOK {
		t.Fatalf("member's room after the kid starts another = %d, want 200", gr.Code)
	}
}

func TestWatchPartyLeaveMembershipAndJoinLookupRateLimit(t *testing.T) {
	e := newWatchPartyTestEnv(t)

	// member1 creates a room.
	rec := e.do(http.MethodPost, "/api/v1/watch-party/rooms", fmt.Sprintf(`{"title_id":%d}`, e.adultID), e.member1)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	var sn watchPartySnapshot
	_ = json.Unmarshal(rec.Body.Bytes(), &sn)
	room := "/api/v1/watch-party/rooms/" + sn.Code

	// Non-member calling /leave must get 404 and must not close or mutate the room.
	if lr := e.do(http.MethodPost, room+"/leave", "", e.member2); lr.Code != http.StatusNotFound {
		t.Fatalf("non-member leave = %d, want 404", lr.Code)
	}
	if gr := e.do(http.MethodGet, room, "", e.member1); gr.Code != http.StatusOK {
		t.Fatalf("room should still exist after non-member leave, got %d", gr.Code)
	}

	// member2 joins, exhausts chat rate limit, leaves, rejoins: rate bucket must NOT reset.
	if jr := e.do(http.MethodPost, room+"/join", "", e.member2); jr.Code != http.StatusOK {
		t.Fatalf("member2 join = %d: %s", jr.Code, jr.Body.String())
	}
	for i := 0; i < watchPartyRateMaxMsgs; i++ {
		if rr := e.do(http.MethodPost, room+"/react", `{"emoji":"🔥"}`, e.member2); rr.Code != http.StatusOK {
			t.Fatalf("react %d = %d", i+1, rr.Code)
		}
	}
	if lr := e.do(http.MethodPost, room+"/leave", "", e.member2); lr.Code != http.StatusOK {
		t.Fatalf("member2 leave = %d", lr.Code)
	}
	if jr := e.do(http.MethodPost, room+"/join", "", e.member2); jr.Code != http.StatusOK {
		t.Fatalf("member2 rejoin = %d", jr.Code)
	}
	if rr := e.do(http.MethodPost, room+"/react", `{"emoji":"🔥"}`, e.member2); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("react immediately after leave+rejoin = %d, want 429", rr.Code)
	}

	// Exhaust lookup rate limit via /join on nonexistent codes -> 429 with Retry-After: 10.
	got429 := false
	for i := 0; i < watchPartyLookupMaxTries+5; i++ {
		jr := e.do(http.MethodPost, "/api/v1/watch-party/rooms/AAAAAA/join", "", e.member2)
		if jr.Code == http.StatusTooManyRequests {
			if got := jr.Header().Get("Retry-After"); got != "10" {
				t.Fatalf("Retry-After = %q, want 10", got)
			}
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected /join lookup attempts to hit 429 Too Many Requests")
	}
}
