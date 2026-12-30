package media

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

const episodeChaptersJSON = `{
  "chapters": [
    {"start_time": "0.000000", "end_time": "45.000000", "tags": {"title": "Previously On"}},
    {"start_time": "45.000000", "end_time": "130.500000", "tags": {"title": "Opening Credits"}},
    {"start_time": "130.500000", "end_time": "1250.000000", "tags": {"title": "Chapter 3"}},
    {"start_time": "1250.000000", "end_time": "1330.000000", "tags": {"title": "End Credits"}},
    {"start_time": "1330.000000", "end_time": "1380.000000", "tags": {"title": "Post-Credits Scene"}}
  ],
  "format": {"duration": "1380.0"}
}`

func TestSkipMarkerChapterExtraction(t *testing.T) {
	chs, dur, err := ParseChaptersJSON([]byte(episodeChaptersJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(chs) != 5 || dur != 1380 {
		t.Fatalf("chapters=%d duration=%v", len(chs), dur)
	}
	intro, credits := MarkersFromChapters(chs, dur)
	if intro == nil || intro.StartS != 0 || intro.EndS != 130.5 {
		t.Errorf("intro = %+v, want recap joined with opening 0-130.5", intro)
	}
	if credits == nil || credits.StartS != 1250 || credits.EndS != 1330 {
		t.Errorf("credits = %+v, want 1250-1330 without the post-credits scene", credits)
	}
}

func TestSkipMarkerShortChapterNames(t *testing.T) {
	chs := []Chapter{
		{StartS: 0, EndS: 120, Title: "Prologue"},
		{StartS: 120, EndS: 210, Title: "OP"},
		{StartS: 210, EndS: 1300, Title: "Part A"},
		{StartS: 1300, EndS: 1390, Title: "ED"},
		{StartS: 1390, EndS: 1420, Title: "Preview"},
	}
	intro, credits := MarkersFromChapters(chs, 1420)
	if intro == nil || intro.StartS != 120 || intro.EndS != 210 {
		t.Errorf("intro = %+v", intro)
	}
	if credits == nil || credits.StartS != 1300 || credits.EndS != 1390 {
		t.Errorf("credits = %+v", credits)
	}
}

func TestSkipMarkerIgnoresSceneChaptersAndBadTimes(t *testing.T) {
	raw := `{"chapters":[
	  {"start_time":"0","end_time":"300","tags":{"title":"Cold Open"}},
	  {"start_time":"300","end_time":"200","tags":{"title":"Intro"}},
	  {"start_time":"nan","end_time":"400","tags":{"title":"Intro"}},
	  {"start_time":"-5","end_time":"10","tags":{"title":"Intro"}},
	  {"start_time":"300","end_time":"2400","tags":{"title":"The Heist"}},
	  {"start_time":"2400","end_time":"2500","tags":{"title":"Mid-Credits Stinger"}}
	],"format":{"duration":"2500"}}`
	chs, _, err := ParseChaptersJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(chs) != 3 {
		t.Fatalf("impossible chapters must be dropped, kept %d", len(chs))
	}
	if intro, credits := MarkersFromChapters(chs, 2500); intro != nil || credits != nil {
		t.Fatalf("scene chapters must not become markers: intro=%+v credits=%+v", intro, credits)
	}
	if _, _, err := ParseChaptersJSON([]byte("not json")); err == nil {
		t.Fatal("bad JSON must be an error")
	}
}

func TestSkipMarkerBlackFrameFallback(t *testing.T) {
	line := "[blackdetect @ 0x55d] black_start:12.5 black_end:13.25 black_duration:0.75"
	seg, ok := ParseBlackDetectLine(line, 100)
	if !ok || seg.StartS != 112.5 || seg.EndS != 113.25 {
		t.Fatalf("parsed %+v ok=%v", seg, ok)
	}
	if _, ok := ParseBlackDetectLine("frame=  100 fps=50", 0); ok {
		t.Fatal("non-black lines must be ignored")
	}
	head := []BlackSegment{{StartS: 2, EndS: 3}, {StartS: 30, EndS: 31}, {StartS: 95, EndS: 96}}
	tail := []BlackSegment{{StartS: 2000, EndS: 2001}, {StartS: 2580, EndS: 2581}, {StartS: 2699, EndS: 2700}}
	intro, credits := MarkersFromBlackSegments(head, tail, 2700)
	if intro == nil || intro.StartS != 3 || intro.EndS != 30 {
		t.Errorf("intro = %+v, want 3-30", intro)
	}
	if credits == nil || credits.StartS != 2581 || credits.EndS != 2700 {
		t.Errorf("credits = %+v, want 2581-2700", credits)
	}
}

func TestSkipMarkerStoreRoundTripAndCap(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()

	if _, found, err := LoadSkipMarkers(ctx, dbm, "root-a", "TV/S01E01.mkv"); err != nil || found {
		t.Fatalf("empty table: found=%v err=%v", found, err)
	}
	in := SkipMarkers{RootID: "root-a", RelPath: "TV/S01E01.mkv", Intro: &MarkerRange{StartS: 30, EndS: 120}, Source: MarkerSourceChapters}
	if _, err := SaveSkipMarkers(ctx, dbm, in); err != nil {
		t.Fatal(err)
	}
	got, found, err := LoadSkipMarkers(ctx, dbm, "root-a", "TV/S01E01.mkv")
	if err != nil || !found || got.Intro == nil || got.Intro.EndS != 120 || got.Credits != nil || got.Source != MarkerSourceChapters {
		t.Fatalf("round trip = %+v found=%v err=%v", got, found, err)
	}
	if _, found, _ := LoadSkipMarkers(ctx, dbm, "root-b", "TV/S01E01.mkv"); found {
		t.Fatal("markers must be kept per library folder")
	}
	in.Intro, in.Credits, in.Source = nil, &MarkerRange{StartS: 1200, EndS: 1300}, MarkerSourceBlackFrame
	if _, err := SaveSkipMarkers(ctx, dbm, in); err != nil {
		t.Fatal(err)
	}
	got, _, _ = LoadSkipMarkers(ctx, dbm, "root-a", "TV/S01E01.mkv")
	if got.Intro != nil || got.Credits == nil || got.Source != MarkerSourceBlackFrame {
		t.Fatalf("update = %+v", got)
	}
	if _, err := SaveSkipMarkers(ctx, dbm, SkipMarkers{RootID: "r", RelPath: "a.mkv", Source: "shell"}); err == nil {
		t.Fatal("unknown source must be refused")
	}

	old := maxSkipMarkerRows
	maxSkipMarkerRows = 3
	t.Cleanup(func() { maxSkipMarkerRows = old })
	for _, rel := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		if _, err := SaveSkipMarkers(ctx, dbm, SkipMarkers{RootID: "root-a", RelPath: rel, Source: MarkerSourceNone}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM media_skip_markers").Scan(&n); err != nil || n != 3 {
		t.Fatalf("rows after cap = %d (%v), want 3", n, err)
	}
	if _, found, _ := LoadSkipMarkers(ctx, dbm, "root-a", "d.mkv"); !found {
		t.Fatal("the newest row must survive the cap")
	}
}

func TestSkipMarkerDetectReadsChapters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the prober")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "Show.S01E01.mkv")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	answer := filepath.Join(dir, "answer.json")
	if err := os.WriteFile(answer, []byte(episodeChaptersJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(dir, "fake-probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\ncat '"+answer+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := DetectSkipMarkersWithBins(context.Background(), probe, "", video)
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != MarkerSourceChapters || m.Intro == nil || m.Credits == nil || m.Credits.StartS != 1250 {
		t.Fatalf("detected = %+v", m)
	}
	if _, err := DetectSkipMarkersWithBins(context.Background(), probe, "", "relative.mkv"); err == nil {
		t.Fatal("relative paths must be refused")
	}
	if _, err := DetectSkipMarkersWithBins(context.Background(), probe, "", filepath.Join(dir, "clip.wmv")); err == nil {
		t.Fatal("missing or unsupported files must be refused")
	}
}
