package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A provider that turns down an extra connection is busy, not broken: the viewer gets the backup for
// this start, and the source stays first in line for the next one.
func TestFailoverRefusedConnectionDoesNotCoolSourceDown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		wantCool bool
	}{
		{"unauthorized", http.StatusUnauthorized, false},
		{"forbidden", http.StatusForbidden, false},
		{"too many requests", http.StatusTooManyRequests, false},
		{"not found", http.StatusNotFound, true},
		{"server error", http.StatusBadGateway, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newTestService(t)
			ctx := context.Background()
			var status atomic.Int64
			status.Store(int64(tc.status))
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "video/mp2t")
				w.WriteHeader(int(status.Load()))
				_, _ = w.Write([]byte("G"))
			}))
			defer primary.Close()
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "video/mp2t")
				_, _ = w.Write([]byte("G"))
			}))
			defer backup.Close()

			pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Lineup", Content: "#EXTM3U\n" +
				"#EXTINF:-1 tvg-id=\"news\",News\n" + primary.URL + "/a.ts\n" +
				"#EXTINF:-1 tvg-id=\"news\",News Backup\n" + backup.URL + "/b.ts\n"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
				t.Fatal(err)
			}
			sugs, err := svc.SuggestFailoverGroups(ctx)
			if err != nil || len(sugs) != 1 || len(sugs[0].Sources) != 2 {
				t.Fatalf("suggestions = %+v err=%v", sugs, err)
			}
			lc, err := svc.CreateLogicalChannel(ctx, CreateLogicalInput{Name: "News",
				SourceIDs: []int64{sugs[0].Sources[0].ChannelID, sugs[0].Sources[1].ChannelID}})
			if err != nil {
				t.Fatal(err)
			}

			target, err := svc.ResolveLogicalStreamTarget(ctx, lc.ID, false)
			if err != nil || !strings.HasPrefix(target.URL, backup.URL) {
				t.Fatalf("first start: target %q err=%v, want the backup", target.URL, err)
			}
			got, err := svc.GetLogicalChannel(ctx, lc.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cooled := got.Sources[0].CooldownUntil != ""; cooled != tc.wantCool {
				t.Fatalf("HTTP %d: source on cooldown = %v, want %v", tc.status, cooled, tc.wantCool)
			}

			status.Store(http.StatusOK)
			want := primary.URL
			if tc.wantCool {
				want = backup.URL
			}
			target, err = svc.ResolveLogicalStreamTarget(ctx, lc.ID, false)
			if err != nil || !strings.HasPrefix(target.URL, want) {
				t.Fatalf("next start: target %q err=%v, want %s", target.URL, err, want)
			}
		})
	}
}
