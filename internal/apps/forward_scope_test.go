package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/requests"
)

type fakeSonarr struct {
	mu       sync.Mutex
	existing string
	writes   []string
	added    map[string]any
	updated  map[string]any
}

func (f *fakeSonarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path+" "+string(body))
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v3/rootfolder":
		_, _ = io.WriteString(w, `[{"path":"/tv"}]`)
	case "GET /api/v3/qualityprofile":
		_, _ = io.WriteString(w, `[{"id":2}]`)
	case "GET /api/v3/series/lookup":
		id := 0
		if f.existing != "" {
			id = 5
		}
		_, _ = fmt.Fprintf(w, `[{"id":%d,"title":"Show","year":2020,"tvdbId":10,"tmdbId":20,"seasons":[{"seasonNumber":0},{"seasonNumber":1},{"seasonNumber":2},{"seasonNumber":3}]}]`, id)
	case "POST /api/v3/series":
		_ = json.Unmarshal(body, &f.added)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":5,"title":"Show"}`)
	case "GET /api/v3/series/5":
		_, _ = io.WriteString(w, f.existing)
	case "PUT /api/v3/series/5":
		_ = json.Unmarshal(body, &f.updated)
		w.WriteHeader(http.StatusAccepted)
	case "GET /api/v3/episode":
		_, _ = io.WriteString(w, `[{"id":101,"seasonNumber":1,"episodeNumber":1},{"id":102,"seasonNumber":1,"episodeNumber":2},{"id":201,"seasonNumber":2,"episodeNumber":1}]`)
	case "PUT /api/v3/episode/monitor", "POST /api/v3/command":
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func forwardScoped(t *testing.T, f *fakeSonarr, targets ...requests.RequestTarget) ForwardResult {
	t.Helper()
	svc := newForwardTestService(t)
	srv := httptest.NewServer(f)
	defer srv.Close()
	if _, err := svc.Create(context.Background(), CreateInput{AppType: "sonarr", Name: "S", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	res := svc.ForwardRequest(context.Background(), ForwardRequestInput{MediaType: "tv", TMDBID: 20, Title: "Show", Year: 2020, Targets: targets})
	if len(res) != 1 {
		t.Fatalf("results = %+v", res)
	}
	return res[0]
}

func monitoredSeasons(series map[string]any) string {
	out := []string{}
	list, _ := series["seasons"].([]any)
	for _, raw := range list {
		sn := raw.(map[string]any)
		if sn["monitored"] == true {
			out = append(out, fmt.Sprint(sn["seasonNumber"]))
		}
	}
	return strings.Join(out, ",")
}

func TestForwardNewShowSeasonOnly(t *testing.T) {
	f := &fakeSonarr{}
	res := forwardScoped(t, f, requests.RequestTarget{Scope: "season", SeasonNumber: 2})
	if !res.OK || res.Status != "added" {
		t.Fatalf("result = %+v", res)
	}
	if got := monitoredSeasons(f.added); got != "2" {
		t.Fatalf("monitored seasons = %q, want 2", got)
	}
	opts, _ := f.added["addOptions"].(map[string]any)
	if _, set := opts["monitor"]; set || opts["searchForMissingEpisodes"] != true {
		t.Fatalf("addOptions = %v", opts)
	}
}

func TestForwardNewShowEpisodeOnly(t *testing.T) {
	f := &fakeSonarr{}
	res := forwardScoped(t, f, requests.RequestTarget{Scope: "episode", SeasonNumber: 1, EpisodeNumber: 2})
	if !res.OK || res.Status != "added" {
		t.Fatalf("result = %+v", res)
	}
	if got := monitoredSeasons(f.added); got != "" || f.added["addOptions"] != nil {
		t.Fatalf("added with seasons %q and options %v", got, f.added["addOptions"])
	}
	want := []string{
		`PUT /api/v3/episode/monitor {"episodeIds":[102],"monitored":true}`,
		`POST /api/v3/command {"episodeIds":[102],"name":"EpisodeSearch"}`,
	}
	if got := f.writes[1:]; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("writes = %q", got)
	}
}

func TestForwardExistingShowSeason(t *testing.T) {
	f := &fakeSonarr{existing: `{"id":5,"title":"Show","monitored":true,"path":"/tv/Show","seasons":[{"seasonNumber":1,"monitored":true},{"seasonNumber":2,"monitored":false},{"seasonNumber":3,"monitored":false}]}`}
	res := forwardScoped(t, f, requests.RequestTarget{Scope: "season", SeasonNumber: 2})
	if !res.OK || res.Status != "already_exists" {
		t.Fatalf("result = %+v", res)
	}
	if got := monitoredSeasons(f.updated); got != "1,2" || f.updated["path"] != "/tv/Show" {
		t.Fatalf("updated series = %v", f.updated)
	}
	if len(f.writes) != 2 || f.writes[1] != `POST /api/v3/command {"name":"SeasonSearch","seasonNumber":2,"seriesId":5}` {
		t.Fatalf("writes = %q", f.writes)
	}
}

func TestForwardExistingShowSwitchedOffIsLeftAlone(t *testing.T) {
	f := &fakeSonarr{existing: `{"id":5,"title":"Show","monitored":false,"seasons":[{"seasonNumber":2,"monitored":false}]}`}
	res := forwardScoped(t, f, requests.RequestTarget{Scope: "season", SeasonNumber: 2})
	if res.OK || len(f.writes) != 0 {
		t.Fatalf("result = %+v, writes = %q", res, f.writes)
	}
}

func TestForwardUnknownSeasonAddsNothing(t *testing.T) {
	f := &fakeSonarr{}
	res := forwardScoped(t, f, requests.RequestTarget{Scope: "season", SeasonNumber: 9})
	if res.OK || len(f.writes) != 0 {
		t.Fatalf("result = %+v, writes = %q", res, f.writes)
	}
}

func TestForwardWholeShowStillMonitorsAll(t *testing.T) {
	f := &fakeSonarr{}
	res := forwardScoped(t, f)
	opts, _ := f.added["addOptions"].(map[string]any)
	if !res.OK || monitoredSeasons(f.added) != "1,2,3" || opts["monitor"] != "all" {
		t.Fatalf("result = %+v, added = %v", res, f.added)
	}
}
