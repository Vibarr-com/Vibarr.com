package iptv

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A guide with more listings than the program cap still loads when most of it is for channels the
// playlists do not have: the listings for the lineup's own channels are kept.
func TestSyncEPGOverCapKeepsListingsForTheLineup(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	svc.epgProgramCap = 40

	m3u := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-id=\"keep.one\",Keep One\nhttp://tv.example/1.ts\n" +
		"#EXTINF:-1,Keep Two HD\nhttp://tv.example/2.ts\n"
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", Content: m3u, Filename: "p.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}

	fmtT := func(t time.Time) string { return t.UTC().Format("20060102150405 +0000") }
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><tv>`)
	ids := []string{"keep.one", "keep.two"}
	b.WriteString(`<channel id="keep.one"><display-name>Keep One</display-name></channel>`)
	b.WriteString(`<channel id="keep.two"><display-name>Keep Two</display-name></channel>`)
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("other%d", i)
		ids = append(ids, id)
		fmt.Fprintf(&b, `<channel id=%q><display-name>Other %d</display-name></channel>`, id, i)
	}
	start := testNow.Truncate(time.Hour)
	for _, id := range ids {
		for k := 0; k < 3; k++ {
			s := start.Add(time.Duration(k) * time.Hour)
			fmt.Fprintf(&b, `<programme start=%q stop=%q channel=%q><title>%s show %d</title></programme>`,
				fmtT(s), fmtT(s.Add(time.Hour)), id, id, k)
		}
	}
	b.WriteString(`</tv>`)

	src, err := svc.CreateEPGSource(ctx, SourceInput{Name: "g", Content: b.String(), Filename: "g.xml"})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	res, err := svc.SyncEPG(ctx, src.ID)
	if err != nil {
		t.Fatalf("SyncEPG over the cap: %v", err)
	}
	if res.Count != 6 {
		t.Fatalf("kept %d listings, want the 6 of the lineup's two channels", res.Count)
	}
	chans, err := svc.ListChannels(ctx, ChannelFilter{})
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	for _, c := range chans {
		if c.OnNow == nil {
			t.Fatalf("channel %q has no guide after the capped sync", c.Name)
		}
	}
}
