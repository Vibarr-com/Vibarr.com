package iptv

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// A limited guide reads only the wanted channels' programmes; its result must match the full scan.
func TestLimitedGuideMatchesFullProgramScan(t *testing.T) {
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

	var m3u strings.Builder
	m3u.WriteString("#EXTM3U\n")
	for i := 1; i <= 40; i++ {
		tvg := fmt.Sprintf(` tvg-id="ch%d"`, i)
		if i%5 == 0 {
			tvg = "" // matched by name only
		}
		fmt.Fprintf(&m3u, "#EXTINF:-1%s group-title=\"G\",Channel %02d HD\nhttps://stream.example.test/live/%d.m3u8\n", tvg, i, i)
	}
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "P", Content: m3u.String(), ContentEncoding: "plain", Filename: "p.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	for src := 0; src < 2; src++ {
		var x strings.Builder
		x.WriteString(`<?xml version="1.0" encoding="UTF-8"?><tv>`)
		for i := 1; i <= 40; i++ {
			ch := fmt.Sprintf("ch%d", i)
			if i%5 == 0 {
				ch = fmt.Sprintf("Channel %02d", i)
			}
			for slot := -2; slot < 10; slot++ {
				st := now.Add(time.Duration(slot*30) * time.Minute).Format("20060102150405 +0000")
				en := now.Add(time.Duration(slot*30+30) * time.Minute).Format("20060102150405 +0000")
				fmt.Fprintf(&x, `<programme start="%s" stop="%s" channel="%s"><title>S%d %s %d</title><desc>d</desc></programme>`, st, en, ch, src, ch, slot)
				// a second programme with the same start in the same source
				fmt.Fprintf(&x, `<programme start="%s" stop="%s" channel="%s"><title>T%d %s %d</title></programme>`, st, en, ch, src, ch, slot)
			}
		}
		x.WriteString(`</tv>`)
		epg, err := svc.CreateEPGSource(ctx, SourceInput{Name: fmt.Sprintf("E%d", src), Content: x.String(), ContentEncoding: "plain", Filename: "g.xml"})
		if err != nil {
			t.Fatalf("CreateEPGSource: %v", err)
		}
		if _, err := svc.SyncEPG(ctx, epg.ID); err != nil {
			t.Fatalf("SyncEPG: %v", err)
		}
	}

	chans, err := svc.queryChannels(ctx, ChannelFilter{Limit: 12}, 0)
	if err != nil || len(chans) != 12 {
		t.Fatalf("queryChannels: %d %v", len(chans), err)
	}
	from, to := now.Truncate(30*time.Minute), now.Add(6*time.Hour)
	narrow, err := svc.loadPrograms(ctx, from, to, chans, newChannelMatcher(chans), true)
	if err != nil {
		t.Fatalf("narrow load: %v", err)
	}
	// Padding the set past the narrow limit with empty channels forces the full scan.
	padded := append(append([]Channel{}, chans...), make([]Channel, narrowGuideChannels)...)
	full, err := svc.loadPrograms(ctx, from, to, padded, newChannelMatcher(padded), true)
	if err != nil {
		t.Fatalf("full load: %v", err)
	}
	for _, c := range chans {
		got, want := narrow.programsFor(c), full.programsFor(c)
		if len(want) == 0 {
			t.Fatalf("channel %q has no programmes in the full scan", c.Name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("channel %q: limited guide differs from full scan\n got %d programmes\nwant %d", c.Name, len(got), len(want))
		}
	}
}
