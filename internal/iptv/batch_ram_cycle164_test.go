package iptv

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCycle164BatchedPlaylistAndEPGSyncAndSlimProgramIndex(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, dir)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return now }
	ctx := context.Background()

	// Build 235 channels (> 2 full 100-row batches + 35 remainder) across 2 groups.
	var m3u strings.Builder
	m3u.WriteString("#EXTM3U\n")
	for i := 1; i <= 235; i++ {
		grp := "Movies"
		if i%2 == 0 {
			grp = "Sports"
		}
		fmt.Fprintf(&m3u, "#EXTINF:-1 tvg-id=\"ch%d\" group-title=\"%s\",Channel %03d\nhttps://stream.example.test/live/%d.m3u8\n", i, grp, i, i)
	}
	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name:            "LargeTest",
		Content:         m3u.String(),
		ContentEncoding: "plain",
		Filename:        "large.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	resPl, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	if resPl.Count != 235 || resPl.Added != 235 {
		t.Fatalf("expected 235 added channels, got %+v", resPl)
	}

	// Build 245 EPG programs (> 2 full 100-row batches + 45 remainder) with long descriptions.
	longDesc := strings.Repeat("Detailed episode synopsis text. ", 40)
	var xmltv strings.Builder
	xmltv.WriteString(`<?xml version="1.0" encoding="UTF-8"?><tv>`)
	for i := 1; i <= 245; i++ {
		start := now.Add(-15 * time.Minute).Format("20060102150405 +0000")
		stop := now.Add(45 * time.Minute).Format("20060102150405 +0000")
		fmt.Fprintf(&xmltv, `<programme start="%s" stop="%s" channel="ch%d"><title>Show %d</title><desc>%s</desc></programme>`, start, stop, i, i, longDesc)
	}
	xmltv.WriteString(`</tv>`)

	epg, err := svc.CreateEPGSource(ctx, SourceInput{
		Name:            "LargeEPG",
		Content:         xmltv.String(),
		ContentEncoding: "plain",
		Filename:        "guide.xml",
	})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	resEpg, err := svc.SyncEPG(ctx, epg.ID)
	if err != nil {
		t.Fatalf("SyncEPG: %v", err)
	}
	if resEpg.Count != 245 || resEpg.Added != 245 {
		t.Fatalf("expected 245 added EPG programs, got %+v", resEpg)
	}

	// ListChannels must attach OnNow titles while omitting heavy Description blobs.
	chs, err := svc.ListChannels(ctx, ChannelFilter{Group: "Sports"})
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	if len(chs) != 117 {
		t.Fatalf("expected 117 Sports channels, got %d", len(chs))
	}
	if chs[0].OnNow == nil || chs[0].OnNow.Title != "Show 2" {
		t.Fatalf("expected ch2 OnNow='Show 2', got %+v", chs[0].OnNow)
	}
	if chs[0].OnNow.Description != "" {
		t.Fatalf("ListChannels should omit heavy Description blob, got len=%d", len(chs[0].OnNow.Description))
	}

	// ListGuide must retain full Description for requested channels only.
	guide, err := svc.ListGuide(ctx, ChannelFilter{Group: "Sports", Limit: 5}, 6)
	if err != nil {
		t.Fatalf("ListGuide: %v", err)
	}
	if len(guide.Channels) != 5 {
		t.Fatalf("expected 5 guide channels, got %d", len(guide.Channels))
	}
	if len(guide.Channels[0].Programs) != 1 || guide.Channels[0].Programs[0].Description != strings.TrimSpace(longDesc) {
		t.Fatalf("expected full Description preserved in ListGuide, got %+v", guide.Channels[0].Programs)
	}
}
