package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestForwardTypedTitleNeverAddsAnotherTitle(t *testing.T) {
	for _, tc := range []struct{ app, media string }{{"radarr", "movie"}, {"sonarr", "tv"}} {
		t.Run(tc.app, func(t *testing.T) {
			svc := newForwardTestService(t)
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost:
					posts.Add(1)
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"id":5}`))
				case strings.HasSuffix(r.URL.Path, "/rootfolder"):
					_, _ = w.Write([]byte(`[{"path":"/media"}]`))
				case strings.HasSuffix(r.URL.Path, "/qualityprofile"):
					_, _ = w.Write([]byte(`[{"id":1}]`))
				default:
					_, _ = w.Write([]byte(`[{"title":"Bar","year":2005,"tvdbId":7,"tmdbId":8}]`))
				}
			}))
			defer srv.Close()
			ctx := context.Background()
			if _, err := svc.Create(ctx, CreateInput{AppType: tc.app, Name: "App", BaseURL: srv.URL, APIKey: "k"}); err != nil {
				t.Fatal(err)
			}
			res := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: tc.media, Title: "Foo"})
			if posts.Load() != 0 || len(res) != 1 || res[0].Status != "error" {
				t.Fatalf("unmatched title: posts = %d, results = %+v", posts.Load(), res)
			}
			res = svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: tc.media, Title: "bar", Year: 2005})
			if posts.Load() != 1 || len(res) != 1 || !res[0].OK {
				t.Fatalf("exact title: posts = %d, results = %+v", posts.Load(), res)
			}
		})
	}
}
