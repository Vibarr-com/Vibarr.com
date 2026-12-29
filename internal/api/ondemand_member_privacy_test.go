package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/player"
)

type noArticles struct{}

func (noArticles) Stat(context.Context, string) (bool, error)        { return false, nil }
func (noArticles) FetchBody(context.Context, string) ([]byte, error) { return nil, errors.New("none") }

// streamPrivacyFixture has one movie with one saved source whose indexer is down.
type streamPrivacyFixture struct {
	srv            *Server
	owner, member  string
	titleID, srcID int64
}

func newStreamPrivacyFixture(t *testing.T) *streamPrivacyFixture {
	t.Helper()
	ctx := context.Background()
	f := &streamPrivacyFixture{srv: newInternalTestServer(t)}
	owner, err := f.srv.auth.CreateOwner(ctx, "admin", "SuperSecret123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.srv.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "guest1", Password: "GuestPassword123!", Role: "member", CanStreamOnDemand: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.owner, err = f.srv.auth.CreateSession(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	if f.member, err = f.srv.auth.CreateSession(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	mgr, err := ondemand.NewManager(ondemand.ManagerDeps{
		DB:               f.srv.db,
		ResolveCacheRoot: t.TempDir,
		CheckVPN: func(context.Context) ondemand.VPNStatusSnapshot {
			return ondemand.VPNStatusSnapshot{Status: "unconfigured"}
		},
		FetchRemoteBlob: func(context.Context, string, string) ([]byte, string, error) {
			return nil, "", errors.New(`fetch release: Get "https://secret-indexer.example": connection refused`)
		},
		UsenetFetcher: func(context.Context) (ondemand.ArticleFetcher, error) { return noArticles{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)
	f.srv.ShutdownOnDemand()
	f.srv.ondemand = mgr
	if err := f.srv.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Open Film', 2010, 'now', 'now') RETURNING id").Scan(&f.titleID)
	}); err != nil {
		t.Fatal(err)
	}
	src, err := mgr.Store().UpsertSource(ctx, ondemand.StreamSource{
		MediaType: "movie", TitleID: f.titleID, Protocol: "usenet",
		ReleaseTitle: "Open.Film.2010.1080p-GROUP", SourceURI: "https://secret-indexer.example/get/1",
		InfoHash: strings.Repeat("ab", 20), FileName: "open.film.mkv", FileSize: 123456789,
		IndexerName: "Secret Indexer", QualityLabel: "1080p",
		HealthSummary: "Found on Secret Indexer", StreamableContainer: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srcID = src.ID
	return f
}

func (f *streamPrivacyFixture) call(t *testing.T, session, method, path string, body any) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "http://127.0.0.1:9705"+path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:9705")
	req.AddCookie(&http.Cookie{Name: "vibarr_session", Value: session})
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestStreamSourceListHidesReleaseDetailsFromMembers(t *testing.T) {
	f := newStreamPrivacyFixture(t)
	calls := map[string]func(session string) (int, string){
		"list": func(session string) (int, string) {
			return f.call(t, session, http.MethodGet, fmt.Sprintf("/api/v1/ondemand/sources?media_type=movie&title_id=%d", f.titleID), nil)
		},
		"discover": func(session string) (int, string) {
			return f.call(t, session, http.MethodPost, "/api/v1/ondemand/discover", map[string]any{"media_type": "movie", "title_id": f.titleID})
		},
	}
	for name, call := range calls {
		code, body := call(f.member)
		if code != http.StatusOK {
			t.Fatalf("%s for a member = %d %s", name, code, body)
		}
		var out struct {
			Sources []ondemand.StreamSource `json:"sources"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Sources) != 1 {
			t.Fatalf("%s for a member: want one source, got %s (%v)", name, body, err)
		}
		got := out.Sources[0]
		if got.ID != f.srcID || got.QualityLabel != "1080p" || !got.StreamableContainer {
			t.Errorf("%s for a member lost the source itself: %+v", name, got)
		}
		if got.Protocol != "" || got.FileSize != 0 {
			t.Errorf("%s shows a member protocol %q and size %d", name, got.Protocol, got.FileSize)
		}
		for _, secret := range []string{"Secret Indexer", "secret-indexer", "GROUP", "open.film.mkv", "abab"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s shows a member %q: %s", name, secret, body)
			}
		}
		if _, body := call(f.owner); !strings.Contains(body, "Secret Indexer") || !strings.Contains(body, "GROUP") {
			t.Errorf("%s no longer shows the owner the release: %s", name, body)
		}
	}
}

func TestStreamFailureHidesIndexerAddressFromMembers(t *testing.T) {
	f := newStreamPrivacyFixture(t)
	calls := []struct {
		name, path string
		body       any
	}{
		{"play", "/api/v1/ondemand/play", map[string]any{"source_id": f.srcID}},
		{"probe", fmt.Sprintf("/api/v1/ondemand/sources/%d/probe", f.srcID), nil},
	}
	for _, c := range calls {
		if _, body := f.call(t, f.owner, http.MethodPost, c.path, c.body); !strings.Contains(body, "secret-indexer") {
			t.Errorf("%s no longer tells the owner what failed: %s", c.name, body)
		}
		code, body := f.call(t, f.member, http.MethodPost, c.path, c.body)
		if code == http.StatusForbidden || code == http.StatusUnauthorized {
			t.Fatalf("%s refused the member: %d %s", c.name, code, body)
		}
		if strings.Contains(body, "secret-indexer") {
			t.Errorf("%s names the indexer to a member: %s", c.name, body)
		}
	}
}

func TestPlayAnswerHidesReleaseNameFromMembers(t *testing.T) {
	const file = "Open.Film.2010.1080p-GROUP.mkv"
	info := player.LiveSessionInfo{ID: "abc", PlaylistURL: "/hls/abc/index.m3u8", Title: file, Reason: "remux of " + file, StartS: 60}
	for role, owner := range map[string]bool{"member": false, "owner": true} {
		sess := &ondemand.ActiveSession{ID: "s1", FileName: file}
		answer := buildOnDemandPlayPayload(&auth.User{ID: 2, Role: role}, sess, ondemand.StreamSource{ID: 7, QualityLabel: "1080p", ReleaseTitle: file},
			info, player.PlaybackDecision{}, true, ondemand.VPNStatusSnapshot{}, owner, false)
		raw, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(raw), "GROUP"); got != owner {
			t.Errorf("play answer for %s shows the release name: %v, want %v: %s", role, got, owner, raw)
		}
		if !strings.Contains(string(raw), `"start_s":60`) || !strings.Contains(string(raw), "/hls/abc/index.m3u8") {
			t.Errorf("play answer for %s lost its stream: %s", role, raw)
		}
	}
}
