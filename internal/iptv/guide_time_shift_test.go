package iptv

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseM3UReadsGuideShift(t *testing.T) {
	in := "#EXTM3U url-tvg=\"http://epg.example/guide.xml\" tvg-shift=3\n" +
		"#EXTINF:-1 tvg-id=\"a\",Header default\nhttp://tv.example/a.ts\n" +
		"#EXTINF:-1 tvg-id=\"b\" tvg-shift=\"-1\",Own value\nhttp://tv.example/b.ts\n" +
		"#EXTINF:-1 tvg-id=\"c\" tvg-shift=\"+5.5\",Half hour\nhttp://tv.example/c.ts\n" +
		"#EXTINF:-1 tvg-id=\"d\" tvg-shift=\"2,5\",Comma decimal\nhttp://tv.example/d.ts\n" +
		"#EXTINF:-1 tvg-id=\"e\" tvg-shift=\"0\",Explicit zero\nhttp://tv.example/e.ts\n" +
		"#EXTINF:-1 tvg-id=\"f\" tvg-shift=\"soon\",Unreadable\nhttp://tv.example/f.ts\n" +
		"#EXTINF:-1 tvg-id=\"g\" tvg-shift=\"99\",Out of range\nhttp://tv.example/g.ts\n"
	chans, err := ParseM3U(strings.NewReader(in))
	if err != nil {
		t.Fatalf("ParseM3U: %v", err)
	}
	want := map[string]int{"Header default": 180, "Own value": -60, "Half hour": 330, "Comma decimal": 150, "Explicit zero": 0, "Unreadable": 180, "Out of range": 180}
	if len(chans) != len(want) {
		t.Fatalf("parsed %d channels, want %d", len(chans), len(want))
	}
	for _, c := range chans {
		if c.ShiftMinutes != want[c.Name] {
			t.Errorf("%s: shift %d minutes, want %d", c.Name, c.ShiftMinutes, want[c.Name])
		}
	}
}

// A playlist's tvg-shift and a guide source's time offset both move what the guide shows, at read
// time, for On Now as well as the grid.
func TestGuideAppliesChannelShiftAndSourceOffset(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	now := testNow
	svc.Now = func() time.Time { return now }
	m3u := func(shift string) string {
		return "#EXTM3U\n" +
			"#EXTINF:-1 tvg-id=\"plain\",Plain\nhttp://tv.example/1.ts\n" +
			"#EXTINF:-1 tvg-id=\"late\" " + shift + ",Late\nhttp://tv.example/2.ts\n"
	}
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", Content: m3u(`tvg-shift="2"`), Filename: "p.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	// Hourly shows named after the hour offset from now at which the guide file says they start.
	base := now.Truncate(time.Hour)
	var xml strings.Builder
	xml.WriteString(`<?xml version="1.0"?><tv><channel id="plain"/><channel id="late"/>`)
	for _, ch := range []string{"plain", "late"} {
		for h := -4; h <= 8; h++ {
			st := base.Add(time.Duration(h) * time.Hour)
			fmt.Fprintf(&xml, `<programme start="%s +0000" stop="%s +0000" channel="%s"><title>%s %+d</title></programme>`,
				st.Format("20060102150405"), st.Add(time.Hour).Format("20060102150405"), ch, ch, h)
		}
	}
	xml.WriteString(`</tv>`)
	src, err := svc.CreateEPGSource(ctx, SourceInput{Name: "g", Content: xml.String(), Filename: "g.xml"})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	if _, err := svc.SyncEPG(ctx, src.ID); err != nil {
		t.Fatalf("SyncEPG: %v", err)
	}
	onNow := func() map[string]string {
		t.Helper()
		chans, err := svc.ListChannels(ctx, ChannelFilter{})
		if err != nil {
			t.Fatalf("ListChannels: %v", err)
		}
		out := map[string]string{}
		for _, c := range chans {
			if c.OnNow == nil {
				out[c.Name] = ""
				continue
			}
			if st, _ := time.Parse(tsFormat, c.OnNow.Start); st.After(now) || !st.Add(time.Hour).After(now) {
				t.Errorf("%s: On Now %q runs from %s, which does not include now (%s)", c.Name, c.OnNow.Title, c.OnNow.Start, nowStamp(now))
			}
			out[c.Name] = c.OnNow.Title
		}
		return out
	}
	// tvg-shift +2: the show the file lists two hours ago is the one on air now.
	if got := onNow(); got["Plain"] != "plain +0" || got["Late"] != "late -2" {
		t.Fatalf("channel shift: %v", got)
	}
	g, err := svc.ListGuide(ctx, ChannelFilter{}, 3)
	if err != nil {
		t.Fatalf("ListGuide: %v", err)
	}
	for _, gc := range g.Channels {
		if gc.Name != "Late" {
			continue
		}
		if len(gc.Programs) == 0 || gc.Programs[0].Title != "late -2" || gc.Programs[0].Start != nowStamp(base) {
			t.Fatalf("guide grid must show shifted times: %+v", gc.Programs)
		}
	}

	// A guide-wide offset of -60 minutes stacks with the channel's own shift, without a re-sync.
	minus60 := -60
	upd, err := svc.UpdateEPGSource(ctx, src.ID, SourcePatch{TimeOffsetMinutes: &minus60})
	if err != nil || upd.TimeOffsetMinutes != -60 {
		t.Fatalf("UpdateEPGSource: %+v %v", upd, err)
	}
	if got := onNow(); got["Plain"] != "plain +1" || got["Late"] != "late -1" {
		t.Fatalf("source offset: %v", got)
	}
	if list, _ := svc.ListEPGSources(ctx); len(list) != 1 || list[0].TimeOffsetMinutes != -60 {
		t.Fatalf("offset must be listed: %+v", list)
	}
	// Other edits leave the offset alone; nonsense values are refused.
	name := "renamed"
	if upd, err = svc.UpdateEPGSource(ctx, src.ID, SourcePatch{Name: &name}); err != nil || upd.TimeOffsetMinutes != -60 {
		t.Fatalf("rename must keep the offset: %+v %v", upd, err)
	}
	tooFar := 5000
	if _, err := svc.UpdateEPGSource(ctx, src.ID, SourcePatch{TimeOffsetMinutes: &tooFar}); err == nil {
		t.Fatal("an offset of several days must be refused")
	}

	// The provider drops the shift from the playlist: the next sync clears it.
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{Content: strPtr(m3u("")), Filename: "p.m3u"}); err != nil {
		t.Fatalf("UpdatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("re-sync: %v", err)
	}
	if got := onNow(); got["Late"] != "late +1" {
		t.Fatalf("after the shift is removed from the playlist: %v", got)
	}
}
