package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/iptv"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestIPTVChannelsEndpointPagingHeaderAndSlice(t *testing.T) {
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
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	m3u := `#EXTM3U
#EXTINF:-1 tvg-id="c1" group-title="News",Channel One
https://cdn.example.invalid/1.m3u8
#EXTINF:-1 tvg-id="c2" group-title="News",Channel Two
https://cdn.example.invalid/2.m3u8
#EXTINF:-1 tvg-id="c3" group-title="News",Channel Three
https://cdn.example.invalid/3.m3u8
`
	pl, err := srv.iptv.CreatePlaylist(ctx, iptv.SourceInput{Name: "Test", Content: m3u})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.iptv.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/player/iptv/channels?limit=1&offset=1", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Total-Count"); got != "3" {
		t.Fatalf("X-Total-Count = %q, want 3", got)
	}
	var chans []iptv.Channel
	if err := json.Unmarshal(rec.Body.Bytes(), &chans); err != nil {
		t.Fatal(err)
	}
	if len(chans) != 1 || chans[0].Name != "Channel Two" {
		t.Fatalf("expected 1 paged channel (Channel Two), got %+v", chans)
	}
}
