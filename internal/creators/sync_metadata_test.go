package creators_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/creators"
)

func TestRunSyncSanitizesUntrustedListingMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	mediaDir := t.TempDir()
	jail, err := creators.EnsureJailDir(mediaDir, "metach")
	if err != nil {
		t.Fatalf("EnsureJailDir: %v", err)
	}
	longTitle := strings.Repeat("T", 5000)
	listing := `{"channel":"` + longTitle + `","entries":[` +
		`{"id":"AAAAAAAAAAA","title":"` + longTitle + `","upload_date":"20261201","duration":61.5,"thumbnails":[{"url":"https://i.ytimg.com/vi/AAAAAAAAAAA/hq.jpg"}]},` +
		`{"id":"BBBBBBBBBBB","title":"second","upload_date":"not-a-date","duration":-5,"thumbnails":[{"url":"javascript:alert(1)"}]},` +
		`{"id":"CCCCCCCCCCC","title":"third","upload_date":"2026120a","duration":1e300,"thumbnails":[{"url":"http://127.0.0.1/internal"}]}` +
		`]}`
	payload := filepath.Join(t.TempDir(), "listing.json")
	if err := os.WriteFile(payload, []byte(listing), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "yt-dlp-listing")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat '"+payload+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ch := creators.Channel{ChannelURL: "https://www.youtube.com/@metach/videos", Quality: "1080p", MaxVideos: 5}
	res, _, err := creators.RunSync(context.Background(), bin, ch, jail)
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if n := utf8.RuneCountInString(res.ChannelTitle); n > 200 {
		t.Errorf("channel title must be bounded, got %d characters", n)
	}
	if len(res.Videos) != 3 {
		t.Fatalf("expected 3 videos, got %d", len(res.Videos))
	}
	first, second, third := res.Videos[0], res.Videos[1], res.Videos[2]
	if n := utf8.RuneCountInString(first.Title); n > 200 {
		t.Errorf("video title must be bounded, got %d characters", n)
	}
	if first.UploadDate != "2026-12-01" || first.DurationS != 61 || first.ThumbnailURL != "https://i.ytimg.com/vi/AAAAAAAAAAA/hq.jpg" {
		t.Errorf("well-formed metadata must be kept, got %+v", first)
	}
	if second.UploadDate != "" || second.DurationS != 0 || second.ThumbnailURL != "" {
		t.Errorf("malformed date, negative duration and script URL must be dropped, got %+v", second)
	}
	if third.UploadDate != "" || third.DurationS != 0 || third.ThumbnailURL != "" {
		t.Errorf("malformed date, absurd duration and plain-http URL must be dropped, got %+v", third)
	}
}

func TestRunSyncIgnoresEntriesBeyondRequestedListingSize(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	mediaDir := t.TempDir()
	jail, err := creators.EnsureJailDir(mediaDir, "bigch")
	if err != nil {
		t.Fatalf("EnsureJailDir: %v", err)
	}
	var sb strings.Builder
	sb.WriteString(`{"channel":"Big","entries":[`)
	for i := 0; i < 5000; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		id := []byte("AAAAAAAAAAA")
		for p, n := len(id)-1, i; n > 0; p, n = p-1, n/26 {
			id[p] = byte('A' + n%26)
		}
		sb.WriteString(`{"id":"` + string(id) + `","title":"v"}`)
	}
	sb.WriteString(`]}`)
	payload := filepath.Join(t.TempDir(), "listing.json")
	if err := os.WriteFile(payload, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "yt-dlp-listing")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat '"+payload+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ch := creators.Channel{ChannelURL: "https://www.youtube.com/@bigch/videos", Quality: "1080p", MaxVideos: 5}
	res, _, err := creators.RunSync(context.Background(), bin, ch, jail)
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if len(res.Videos) > 10 {
		t.Fatalf("asked the downloader for at most 10 entries but accepted %d", len(res.Videos))
	}
}
