package iptv

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestChannelPagingGroupsAndLazySecretDecrypt(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm, dir)
	ctx := context.Background()

	m3u := `#EXTM3U
#EXTINF:-1 tvg-id="c1" group-title="Sports",ESPN
https://cdn.example.invalid/espn.m3u8?token=secret1
#EXTINF:-1 tvg-id="c2" group-title="sports",FOX Sports
https://cdn.example.invalid/fox.m3u8?token=secret2
#EXTINF:-1 tvg-id="c3" group-title="News",BBC News
https://cdn.example.invalid/bbc.m3u8?token=secret3
#EXTINF:-1 tvg-id="c4" group-title="Kids",Cartoon Hub
https://cdn.example.invalid/kids.m3u8?token=secret4
#EXTINF:-1 tvg-id="c5" group-title="Movies",Cinema One
https://cdn.example.invalid/cinema.m3u8?token=secret5
`
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Test", Content: m3u})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatal(err)
	}

	// Mark channel 4 kid_safe and channel 5 disabled.
	all, err := svc.ListChannels(ctx, ChannelFilter{IncludeDisabled: true, ShowSource: true})
	if err != nil || len(all) != 5 {
		t.Fatalf("ListChannels all: len=%d err=%v", len(all), err)
	}
	for _, c := range all {
		if c.Name == "Cartoon Hub" {
			ks := true
			if _, err := svc.UpdateChannel(ctx, c.ID, ChannelUpdate{KidSafe: &ks}); err != nil {
				t.Fatal(err)
			}
		}
		if c.Name == "Cinema One" {
			en := false
			if _, err := svc.UpdateChannel(ctx, c.ID, ChannelUpdate{Enabled: &en}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 1. Offset + Limit paging returns exact slices and CountChannels matches total enabled count (4).
	total, err := svc.CountChannels(ctx, ChannelFilter{})
	if err != nil || total != 4 {
		t.Fatalf("CountChannels = (%d, %v), want (4, nil)", total, err)
	}
	page1, err := svc.ListChannels(ctx, ChannelFilter{Limit: 2, Offset: 0})
	if err != nil || len(page1) != 2 {
		t.Fatalf("page1 = (%d, %v), want 2", len(page1), err)
	}
	page2, err := svc.ListChannels(ctx, ChannelFilter{Limit: 2, Offset: 2})
	if err != nil || len(page2) != 2 {
		t.Fatalf("page2 = (%d, %v), want 2", len(page2), err)
	}
	if page1[0].ID == page2[0].ID || page1[1].ID == page2[1].ID {
		t.Fatalf("pages overlapped: page1=%v page2=%v", page1, page2)
	}

	// 2. Non-ShowSource ListChannels must not decrypt stream URLs into heap memory.
	for _, c := range page1 {
		if c.streamURL != "" {
			t.Fatalf("expected non-ShowSource ListChannels to leave streamURL empty, got %q", c.streamURL)
		}
	}

	// 3. Groups returns case-insensitively deduplicated sorted group names respecting KidsOnly & IncludeDisabled.
	visGroups, err := svc.Groups(ctx, ChannelFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(visGroups, []string{"Kids", "News", "Sports"}) {
		t.Fatalf("Groups(visible) = %v, want [Kids News Sports]", visGroups)
	}
	kidGroups, err := svc.Groups(ctx, ChannelFilter{KidsOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(kidGroups, []string{"Kids"}) {
		t.Fatalf("Groups(kids) = %v, want [Kids]", kidGroups)
	}
	allGroups, err := svc.Groups(ctx, ChannelFilter{IncludeDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(allGroups, []string{"Kids", "Movies", "News", "Sports"}) {
		t.Fatalf("Groups(all) = %v, want [Kids Movies News Sports]", allGroups)
	}
}
