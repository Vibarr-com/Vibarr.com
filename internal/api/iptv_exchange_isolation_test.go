package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/iptv"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestIPTVLogicalListRedactsProviderDetailsForMembers(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "member",
		Password: "MemberPass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	memTok, err := authSvc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Enable IPTV for members.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for k, v := range map[string]string{
			"module_iptv":      "true",
			"iptv_for_members": "true",
		} {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, ?)
				 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`, k, v, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	pl, err := srv.iptv.CreatePlaylist(ctx, iptv.SourceInput{Name: "SecretProvider", URL: "http://127.0.0.1/secret.m3u"})
	if err != nil {
		t.Fatal(err)
	}
	var chID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO iptv_channels (playlist_id, name, tvg_id, logo_url, stream_url, enabled, missing_since, updated_at)
			 VALUES (?, 'Provider ESPN HD', 'espn.us', 'https://secret-provider.example/logo.png', 'http://127.0.0.1/live.ts', 1, '', ?)`,
			pl.ID, time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		chID, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.iptv.CreateLogicalChannel(ctx, iptv.CreateLogicalInput{
		Name:       "ESPN",
		GroupTitle: "Sports",
		TvgID:      "espn.us",
		SourceIDs:  []int64{chID},
	}); err != nil {
		t.Fatal(err)
	}

	// Member sees trimmed logical channel without sources, logo_url, or tvg_id.
	mReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/iptv/logical", nil)
	mReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: memTok})
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("member GET /player/iptv/logical = %d %s", mRec.Code, mRec.Body.String())
	}
	var memItems []map[string]any
	if err := json.Unmarshal(mRec.Body.Bytes(), &memItems); err != nil || len(memItems) != 1 {
		t.Fatalf("unexpected member response: %v %s", err, mRec.Body.String())
	}
	for _, forbidden := range []string{"sources", "logo_url", "tvg_id"} {
		if _, exists := memItems[0][forbidden]; exists {
			t.Fatalf("member logical channel leaked %q: %v", forbidden, memItems[0])
		}
	}

	// Owner still receives full logical channel details including sources.
	oReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/iptv/logical", nil)
	oReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	oRec := httptest.NewRecorder()
	h.ServeHTTP(oRec, oReq)
	if oRec.Code != http.StatusOK {
		t.Fatalf("owner GET /player/iptv/logical = %d %s", oRec.Code, oRec.Body.String())
	}
	var ownItems []map[string]any
	if err := json.Unmarshal(oRec.Body.Bytes(), &ownItems); err != nil || len(ownItems) != 1 {
		t.Fatalf("unexpected owner response: %v %s", err, oRec.Body.String())
	}
	if _, exists := ownItems[0]["sources"]; !exists {
		t.Fatalf("expected owner logical channel to include sources: %v", ownItems[0])
	}
}

func TestExchangePeerCatalogConcurrencyAndSubtitleIsolation(t *testing.T) {
	srv := newInternalTestServer(t)

	// 1. Per-peer catalog lock permits one in-flight scan per peer, rejects a concurrent second,
	// and allows another peer independently.
	rel1, ok := srv.acquirePeerCatalogSlot(42)
	if !ok {
		t.Fatal("expected first catalog slot acquisition for peer 42 to succeed")
	}
	if _, ok := srv.acquirePeerCatalogSlot(42); ok {
		t.Fatal("expected concurrent catalog slot acquisition for same peer 42 to fail")
	}
	relOther, ok := srv.acquirePeerCatalogSlot(99)
	if !ok {
		t.Fatal("expected independent peer 99 catalog slot to succeed")
	}
	relOther()
	rel1()
	relAfter, ok := srv.acquirePeerCatalogSlot(42)
	if !ok {
		t.Fatal("expected peer 42 catalog slot to be available after release")
	}
	relAfter()

	// 2. Peer subtitle semaphore is isolated from household subtitleSem.
	if srv.peerSubtitleSem == nil || srv.subtitleSem == nil {
		t.Fatal("expected both peerSubtitleSem and subtitleSem to be initialized")
	}
	for i := 0; i < cap(srv.peerSubtitleSem); i++ {
		srv.peerSubtitleSem <- struct{}{}
	}
	if len(srv.subtitleSem) != 0 {
		t.Fatalf("filling peerSubtitleSem must not consume household subtitleSem (len=%d)", len(srv.subtitleSem))
	}
	for i := 0; i < cap(srv.peerSubtitleSem); i++ {
		<-srv.peerSubtitleSem
	}
}
