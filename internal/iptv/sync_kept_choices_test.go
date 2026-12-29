package iptv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type listedChannel struct{ id, name, path string }

func editableLineup(t *testing.T, svc *Service, first ...listedChannel) (set func(...listedChannel), byName func() map[string]Channel) {
	t.Helper()
	ctx := context.Background()
	var list atomic.Value
	list.Store(first)
	var up *httptest.Server
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		for _, c := range list.Load().([]listedChannel) {
			fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=%q group-title=\"G\",%s\n%s%s\n", c.id, c.name, up.URL, c.path)
		}
		_, _ = io.WriteString(w, b.String())
	}))
	t.Cleanup(up.Close)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/list.m3u"})
	if err != nil {
		t.Fatal(err)
	}
	sync := func() {
		t.Helper()
		if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
			t.Fatalf("sync: %v", err)
		}
	}
	sync()
	set = func(next ...listedChannel) {
		t.Helper()
		list.Store(next)
		sync()
	}
	byName = func() map[string]Channel {
		t.Helper()
		chans, err := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Channel{}
		for _, c := range chans {
			out[c.Name] = c
		}
		return out
	}
	return set, byName
}

func TestKidSafeMarkDoesNotFollowAReusedLink(t *testing.T) {
	cartoon := listedChannel{"cartoon.example", "Cartoon Time", "/1234.ts"}
	news := listedChannel{"news.example", "News", "/2.ts"}
	other := listedChannel{"late.example", "Late Movies", "/1234.ts"}
	for name, between := range map[string][]listedChannel{
		"at once":           nil,
		"after it was gone": {news},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			svc, _ := newTestService(t)
			set, byName := editableLineup(t, svc, cartoon, news)
			if _, err := svc.UpdateChannel(ctx, byName()["Cartoon Time"].ID, ChannelUpdate{KidSafe: boolPtr(true)}); err != nil {
				t.Fatal(err)
			}
			if between != nil {
				set(between...)
			}
			set(other, news)

			kids, err := svc.ListChannels(ctx, ChannelFilter{KidsOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(kids) != 0 {
				t.Fatalf("a kid sees channels nobody approved: %+v", kids)
			}
			late, ok := byName()["Late Movies"]
			if !ok {
				t.Fatal("the new channel is missing from the lineup")
			}
			if _, err := svc.GetChannelForStream(ctx, late.ID, true); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a kid can play the new channel: err=%v", err)
			}

			set(cartoon, news)
			if !byName()["Cartoon Time"].KidSafe {
				t.Error("the approved channel lost its mark when it came back")
			}
		})
	}
}

func TestKidSafeFailoverDoesNotFollowAReusedLink(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	news := listedChannel{"news.example", "News", "/2.ts"}
	set, byName := editableLineup(t, svc, listedChannel{"cartoon.example", "Cartoon Time", "/1234.ts"}, news)
	lc, err := svc.CreateLogicalChannel(ctx, CreateLogicalInput{
		Name: "Cartoons", KidSafe: true, SourceIDs: []int64{byName()["Cartoon Time"].ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	set(listedChannel{"late.example", "Late Movies", "/1234.ts"}, news)
	if target, err := svc.ResolveLogicalStreamTargetNoProbe(ctx, lc.ID, true); err == nil {
		t.Fatalf("a kid's failover channel now plays another channel: %+v", target)
	}
}

func TestFailoverSourceSurvivesOneMissingRefresh(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	full := []listedChannel{
		{"one.example", "Sports", "/1.ts"},
		{"one.example", "Sports Backup", "/2.ts"},
		{"three.example", "Weather", "/3.ts"},
	}
	set, byName := editableLineup(t, svc, full...)
	first := byName()
	lc, err := svc.CreateLogicalChannel(ctx, CreateLogicalInput{
		Name: "Sports", SourceIDs: []int64{first["Sports"].ID, first["Sports Backup"].ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	set(full[0], full[2])
	if got, _ := svc.GetLogicalChannel(ctx, lc.ID); len(got.Sources) != 1 {
		t.Fatalf("a source that is not in the list right now must not be offered: %+v", got.Sources)
	}
	set(full...)
	got, err := svc.GetLogicalChannel(ctx, lc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 2 || got.Sources[1].ChannelID != first["Sports Backup"].ID {
		t.Fatalf("the backup is gone after one short refresh: %+v", got.Sources)
	}
}
