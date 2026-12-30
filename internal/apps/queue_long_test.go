package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestPollQueuesReadsLongQueues(t *testing.T) {
	for _, tc := range []struct {
		name            string
		total, failPage int
		wantItems       int
		wantNotice      string
	}{
		{name: "several season packs", total: 450, wantItems: 450},
		{name: "past the limit", total: 1200, wantItems: 1000, wantNotice: "first 1000 of 1200"},
		{name: "later page fails", total: 450, failPage: 3, wantItems: 200, wantNotice: "first 200 of 450"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newForwardTestService(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				size, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
				if page == tc.failPage {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				recs := []map[string]any{}
				for i := (page - 1) * size; i < min(page*size, tc.total); i++ {
					recs = append(recs, map[string]any{"id": i + 1, "title": "Show"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"totalRecords": tc.total, "records": recs})
			}))
			defer srv.Close()
			ctx := context.Background()
			if _, err := svc.Create(ctx, CreateInput{AppType: "sonarr", Name: "Shows", BaseURL: srv.URL, APIKey: "k"}); err != nil {
				t.Fatal(err)
			}
			items, errs := svc.PollQueues(ctx)
			if len(items) != tc.wantItems {
				t.Fatalf("items = %d, want %d", len(items), tc.wantItems)
			}
			if tc.wantNotice == "" && len(errs) != 0 {
				t.Fatalf("unexpected notices: %v", errs)
			}
			if tc.wantNotice != "" && (len(errs) != 1 || !strings.Contains(errs[0], "Shows") || !strings.Contains(errs[0], tc.wantNotice)) {
				t.Fatalf("notices = %v, want %q", errs, tc.wantNotice)
			}
		})
	}
}
