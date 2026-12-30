package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

type wave6CatalogHarness struct {
	t          *testing.T
	s          *Server
	mux        *http.ServeMux
	owner      *auth.User
	member     auth.HouseholdUser
	kid        auth.HouseholdUser
	ownerToken string
	memToken   string
	kidToken   string
}

func newWave6CatalogHarness(t *testing.T) *wave6CatalogHarness {
	t.Helper()
	s := newInternalTestServer(t)
	ctx := context.Background()

	owner, err := s.auth.CreateOwner(ctx, "owner_w6", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	mem, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "member_w6",
		Password:    "MemberPass123!",
		Role:        "member",
		WeeklyQuota: 5,
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser member: %v", err)
	}
	kid, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "kid_w6",
		Password:    "KidProfile123!",
		Role:        "kid",
		MaxRating:   "PG",
		WeeklyQuota: 3,
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser kid: %v", err)
	}

	mustTok := func(uid int64) string {
		tok, serr := s.auth.CreateSession(ctx, uid)
		if serr != nil {
			t.Fatalf("CreateSession(%d): %v", uid, serr)
		}
		return tok
	}

	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/v1/titles/{id}/monitor-mode", s.auth.RequireOwner(s.handlePatchTitleMonitorMode))
	mux.HandleFunc("GET /api/v1/collections", s.auth.Require(s.handleListCollections))
	mux.HandleFunc("GET /api/v1/collections/{collectionId}", s.auth.Require(s.handleGetCollection))
	mux.HandleFunc("GET /api/v1/cleanup/duplicates", s.auth.RequireOwner(s.handleGetCleanupDuplicates))
	mux.HandleFunc("POST /api/v1/cleanup/duplicates/trash", s.auth.RequireOwner(s.handleTrashCleanupDuplicate))
	mux.HandleFunc("POST /api/v1/cleanup/duplicates/ignore", s.auth.RequireOwner(s.handleAddCleanupDuplicateIgnore))
	mux.HandleFunc("DELETE /api/v1/cleanup/duplicates/ignore/{id}", s.auth.RequireOwner(s.handleDeleteCleanupDuplicateIgnore))
	mux.HandleFunc("POST /api/v1/requests", s.auth.Require(s.handleCreateRequest))

	return &wave6CatalogHarness{
		t:          t,
		s:          s,
		mux:        mux,
		owner:      owner,
		member:     mem,
		kid:        kid,
		ownerToken: mustTok(owner.ID),
		memToken:   mustTok(mem.ID),
		kidToken:   mustTok(kid.ID),
	}
}

func (h *wave6CatalogHarness) do(token, method, path, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func TestWave6RoleAccessMatrixOwnerMemberKidAnon(t *testing.T) {
	h := newWave6CatalogHarness(t)
	ctx := context.Background()
	mediaDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("writeGeneralSettings: %v", err)
	}
	if h.s.library != nil {
		_ = h.s.library.EnsureSeeded(ctx)
	}

	var tvID int64
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 55501, 'Test Show', 2025, ?, ?) RETURNING id",
			now, now,
		).Scan(&tvID)
	}); err != nil {
		t.Fatal(err)
	}

	ownerOnlyCases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPatch, "/api/v1/titles/" + strconv.FormatInt(tvID, 10) + "/monitor-mode", `{"monitor_mode":"pilot"}`},
		{http.MethodGet, "/api/v1/cleanup/duplicates", ""},
		{http.MethodPost, "/api/v1/cleanup/duplicates/ignore", `{"pair_key":"dup_abcdef123456","note":"ok"}`},
		{http.MethodDelete, "/api/v1/cleanup/duplicates/ignore/dup_abcdef123456", ""},
	}
	for _, tc := range ownerOnlyCases {
		if rec := h.do("", tc.method, tc.path, tc.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
		if rec := h.do(h.memToken, tc.method, tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Fatalf("member %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
		if rec := h.do(h.kidToken, tc.method, tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Fatalf("kid %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
		if rec := h.do(h.ownerToken, tc.method, tc.path, tc.body); rec.Code != http.StatusOK {
			t.Fatalf("owner %s %s = %d %s, want 200", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Collections list: 401 for anonymous, 200 for owner/member/kid.
	if rec := h.do("", http.MethodGet, "/api/v1/collections", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon GET /api/v1/collections = %d, want 401", rec.Code)
	}
	for _, tok := range []string{h.ownerToken, h.memToken, h.kidToken} {
		if rec := h.do(tok, http.MethodGet, "/api/v1/collections", ""); rec.Code != http.StatusOK {
			t.Fatalf("authed GET /api/v1/collections = %d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestPilotMonitorModeAndJustInTimePrefetchIdempotency(t *testing.T) {
	h := newWave6CatalogHarness(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var seriesID, s1e1, s1e2, s2e1, s2e2, s3e1 int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, monitor_mode, created_at, updated_at) VALUES ('tv', 95396, 'Severance', 2022, 'all', ?, ?) RETURNING id",
			now, now,
		).Scan(&seriesID); err != nil {
			return err
		}
		insEp := func(se, ep int) (int64, error) {
			var id int64
			err := tx.QueryRowContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, name, air_date, status, monitored, created_at, updated_at) VALUES (?, ?, ?, 'Ep', '2024-01-01', 'missing', 1, ?, ?) RETURNING id",
				seriesID, se, ep, now, now,
			).Scan(&id)
			return id, err
		}
		var err error
		if s1e1, err = insEp(1, 1); err != nil {
			return err
		}
		if s1e2, err = insEp(1, 2); err != nil {
			return err
		}
		if s2e1, err = insEp(2, 1); err != nil {
			return err
		}
		if s2e2, err = insEp(2, 2); err != nil {
			return err
		}
		if s3e1, err = insEp(3, 1); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed series: %v", err)
	}

	// Switch series to pilot mode via PATCH handler -> Season 2 & 3 missing episodes become unmonitored!
	rec := h.do(h.ownerToken, http.MethodPatch, "/api/v1/titles/"+strconv.FormatInt(seriesID, 10)+"/monitor-mode", `{"monitor_mode":"pilot"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH monitor-mode = %d %s", rec.Code, rec.Body.String())
	}

	epMon := func(epID int64) int {
		t.Helper()
		var m int
		if err := h.s.db.Main.QueryRowContext(ctx, "SELECT monitored FROM episodes WHERE id = ?", epID).Scan(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if epMon(s1e1) != 1 || epMon(s1e2) != 1 {
		t.Fatal("Season 1 episodes must remain monitored in pilot mode")
	}
	if epMon(s2e1) != 0 || epMon(s2e2) != 0 || epMon(s3e1) != 0 {
		t.Fatal("Season 2+ episodes must be unmonitored in pilot mode before prefetch")
	}

	// 1. Progress below 25% (20%) must NOT trigger prefetch.
	h.s.maybeTriggerPilotPrefetch(h.owner, seriesID, s1e1, 200, 1000)
	if epMon(s2e1) != 0 {
		t.Fatal("20% progress must not trigger pilot prefetch")
	}

	// 2. Kid account watching at 50% must NOT trigger prefetch.
	kidUser := &auth.User{ID: h.kid.ID, Username: h.kid.Username, Role: "kid"}
	h.s.maybeTriggerPilotPrefetch(kidUser, seriesID, s1e1, 500, 1000)
	if epMon(s2e1) != 0 {
		t.Fatal("kid playback must not trigger pilot prefetch")
	}

	// 3. Adult watching S01E01 at 25% unlocks Season 2 (and NOT Season 3!).
	h.s.maybeTriggerPilotPrefetch(h.owner, seriesID, s1e1, 250, 1000)
	if epMon(s2e1) != 1 || epMon(s2e2) != 1 {
		t.Fatal("expected Season 2 episodes to flip monitored=1 at 25% progress")
	}
	if epMon(s3e1) != 0 {
		t.Fatal("Season 3 must remain unmonitored until Season 2 is watched")
	}

	// 4. Replays/seeks on S01E01 or S01E02 must NOT re-trigger or unlock Season 3, even if S02 is manually unmonitored.
	_ = h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET monitored = 0 WHERE id = ?", s2e2)
		return err
	})
	h.s.maybeTriggerPilotPrefetch(h.owner, seriesID, s1e1, 800, 1000)
	h.s.maybeTriggerPilotPrefetch(h.owner, seriesID, s1e2, 900, 1000)
	if epMon(s2e2) != 0 || epMon(s3e1) != 0 {
		t.Fatal("pilot_prefetch_state high-water mark must block repeat triggers on Season 1")
	}

	// 5. Also verify single-pilot setup (only S01E01 monitored): watching S01E01 unlocks S01E02.. first without cascading to S02 on seek!
	var sOnlyID, p1, p2, p201 int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, monitor_mode, created_at, updated_at) VALUES ('tv', 99001, 'Pilot Only Show', 2025, 'pilot', ?, ?) RETURNING id",
			now, now,
		).Scan(&sOnlyID); err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, monitored, created_at, updated_at) VALUES (?, 1, 1, 'Pilot', 'available', 1, ?, ?) RETURNING id", sOnlyID, now, now).Scan(&p1)
		_ = tx.QueryRowContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, monitored, created_at, updated_at) VALUES (?, 1, 2, 'Ep 2', 'missing', 0, ?, ?) RETURNING id", sOnlyID, now, now).Scan(&p2)
		_ = tx.QueryRowContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, monitored, created_at, updated_at) VALUES (?, 2, 1, 'S2E1', 'missing', 0, ?, ?) RETURNING id", sOnlyID, now, now).Scan(&p201)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.s.maybeTriggerPilotPrefetch(h.owner, sOnlyID, p1, 300, 1000)
	if epMon(p2) != 1 || epMon(p201) != 0 {
		t.Fatalf("expected S01E02 unlocked and S02E01 still unmonitored, got p2=%d p201=%d", epMon(p2), epMon(p201))
	}
	// Seek further in S01E01 -> must NOT cascade to Season 2!
	h.s.maybeTriggerPilotPrefetch(h.owner, sOnlyID, p1, 700, 1000)
	if epMon(p201) != 0 {
		t.Fatal("continued playback of S01E01 must not immediately cascade to Season 2")
	}
	// Watching S01E02 at 30% -> now unlocks Season 2!
	h.s.maybeTriggerPilotPrefetch(h.owner, sOnlyID, p2, 300, 1000)
	if epMon(p201) != 1 {
		t.Fatal("watching S01E02 past 25% should unlock Season 2")
	}
}

func TestCollectionsEndpointsKidAllowlistAndDuplicateTrashAPI(t *testing.T) {
	h := newWave6CatalogHarness(t)
	ctx := context.Background()
	now := time.Now().UTC()
	oldTime := now.Add(-72 * time.Hour)
	oldTS := oldTime.Format(time.RFC3339Nano)

	mediaDir := t.TempDir()
	writeFile := func(rel string, size int) {
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.Repeat("V", size)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("Movies/Dune (2021)/Dune.2021.2160p.mkv", 4096)
	writeFile("Movies/Leftover.Orphan.2018.1080p.mkv", 2048)

	if err := h.s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatal(err)
	}
	if h.s.library != nil {
		_ = h.s.library.EnsureSeeded(ctx)
	}

	var duneID, familyID int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, collection_id, collection_name, created_at, updated_at)
			 VALUES ('movie', 438631, 'Dune', 2021, 'https://image.tmdb.org/t/p/w342/dune.jpg', 726871, 'Dune Collection', ?, ?) RETURNING id`,
			oldTS, oldTS,
		).Scan(&duneID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, 'Primary', 'available', 'Movies/Dune (2021)/Dune.2021.2160p.mkv', 4096, ?, ?)`,
			duneID, oldTS, oldTS,
		); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, collection_id, collection_name, created_at, updated_at)
			 VALUES ('movie', 862, 'Toy Story', 1995, 'https://image.tmdb.org/t/p/w342/toy.jpg', 10194, 'Toy Story Collection', ?, ?) RETURNING id`,
			oldTS, oldTS,
		).Scan(&familyID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO kids_title_allowlist (kid_user_id, title_id, added_by, created_at) VALUES (?, ?, ?, ?)",
			h.kid.ID, familyID, h.owner.ID, oldTS,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Member sees both collections; Kid sees ONLY the allowlisted Toy Story Collection!
	memRec := h.do(h.memToken, http.MethodGet, "/api/v1/collections", "")
	if memRec.Code != http.StatusOK {
		t.Fatalf("member collections = %d %s", memRec.Code, memRec.Body.String())
	}
	var memCols struct {
		Collections []collectionSummaryItem `json:"collections"`
	}
	if err := json.Unmarshal(memRec.Body.Bytes(), &memCols); err != nil || len(memCols.Collections) != 2 {
		t.Fatalf("expected 2 collections for member, got %+v err=%v", memCols, err)
	}

	kidRec := h.do(h.kidToken, http.MethodGet, "/api/v1/collections", "")
	var kidCols struct {
		Collections []collectionSummaryItem `json:"collections"`
	}
	if err := json.Unmarshal(kidRec.Body.Bytes(), &kidCols); err != nil || len(kidCols.Collections) != 1 || kidCols.Collections[0].CollectionID != 10194 {
		t.Fatalf("kid collections leaked non-allowlisted franchise: %+v err=%v", kidCols, err)
	}
	// Kid attempting to fetch non-allowlisted collection 726871 directly gets 404.
	if rec := h.do(h.kidToken, http.MethodGet, "/api/v1/collections/726871", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for kid on non-allowlisted collection, got %d %s", rec.Code, rec.Body.String())
	}

	// Duplicate Auditor API scan + safe trash of orphan file (while refusing active referenced file).
	dupRec := h.do(h.ownerToken, http.MethodGet, "/api/v1/cleanup/duplicates", "")
	if dupRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/cleanup/duplicates = %d %s", dupRec.Code, dupRec.Body.String())
	}
	if !strings.Contains(dupRec.Body.String(), "Leftover.Orphan.2018.1080p.mkv") {
		t.Fatalf("expected orphan in audit report: %s", dupRec.Body.String())
	}

	// Refuses active referenced file with 409 Conflict.
	refuseRec := h.do(h.ownerToken, http.MethodPost, "/api/v1/cleanup/duplicates/trash", `{"root_id":"","rel_path":"Movies/Dune (2021)/Dune.2021.2160p.mkv"}`)
	if refuseRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict trashing active slot file, got %d %s", refuseRec.Code, refuseRec.Body.String())
	}

	// Moves orphan file to .vibarr-trash with 200 OK.
	trashRec := h.do(h.ownerToken, http.MethodPost, "/api/v1/cleanup/duplicates/trash", `{"root_id":"","rel_path":"Movies/Leftover.Orphan.2018.1080p.mkv"}`)
	if trashRec.Code != http.StatusOK {
		t.Fatalf("expected 200 trashing orphan file, got %d %s", trashRec.Code, trashRec.Body.String())
	}
}
