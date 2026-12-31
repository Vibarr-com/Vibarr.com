package creators_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
)

func TestValidateChannelURL(t *testing.T) {
	valid := []struct {
		in   string
		want string
		key  string
	}{
		{"https://www.youtube.com/@mkbhd", "https://www.youtube.com/@mkbhd/videos", "@mkbhd"},
		{"http://youtube.com/@Veritasium/videos", "https://www.youtube.com/@Veritasium/videos", "@Veritasium"},
		{"https://m.youtube.com/channel/UCBJycsmduvYEL83R_U4JriQ", "https://www.youtube.com/channel/UCBJycsmduvYEL83R_U4JriQ/videos", "channel/UCBJycsmduvYEL83R_U4JriQ"},
		{"https://www.youtube.com/c/LinusTechTips/streams", "https://www.youtube.com/c/LinusTechTips/videos", "c/LinusTechTips"},
		{"https://www.youtube.com/user/marquesbrownlee", "https://www.youtube.com/user/marquesbrownlee/videos", "user/marquesbrownlee"},
		{"@SampleChannel", "https://www.youtube.com/@SampleChannel/videos", "@SampleChannel"},
		{"  youtube.com/@Veritasium  ", "https://www.youtube.com/@Veritasium/videos", "@Veritasium"},
		{"www.youtube.com/@mkbhd/videos", "https://www.youtube.com/@mkbhd/videos", "@mkbhd"},
	}
	for _, tc := range valid {
		got, key, err := creators.ValidateChannelURL(tc.in)
		if err != nil {
			t.Errorf("ValidateChannelURL(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.want || key != tc.key {
			t.Errorf("ValidateChannelURL(%q) = (%q, %q), want (%q, %q)", tc.in, got, key, tc.want, tc.key)
		}
	}

	invalid := []string{
		"",
		"-o/tmp/x",
		"--exec=rm -rf /",
		"file:///etc/passwd",
		"ftp://youtube.com/@mkbhd",
		"https://evil.com/@mkbhd",
		"https://user@www.youtube.com/@mkbhd",
		"https://www.youtube.com:8080/@mkbhd",
		"https://www.youtube.com/@mkbhd#frag",
		"https://www.youtube.com/@mkbhd\n--exec=id",
		"https://www.youtube.com/@mkbhd\x00evil",
		"https://www.youtube.com/@" + strings.Repeat("a", 520),
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.youtube.com/@mkbhd/../../etc/passwd",
	}
	for _, raw := range invalid {
		if got, _, err := creators.ValidateChannelURL(raw); err == nil {
			t.Errorf("ValidateChannelURL(%q) succeeded with %q, want error", raw, got)
		}
	}
}

func TestBuildArgs_FlagInjection(t *testing.T) {
	ch := creators.Channel{
		Title:         "$(rm -rf /) --exec=pwned",
		ChannelURL:    "https://www.youtube.com/@mkbhd/videos",
		Quality:       "1080p",
		MaxVideos:     999, // should clamp to 500
		KeepSubtitles: true,
	}
	args, err := creators.BuildArgs("archive", ch, "/media/Creators/mkbhd")
	if err != nil {
		t.Fatalf("BuildArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, must := range []string{"--ignore-config", "--no-exec", "--use-extractors", "youtube,youtube:tab", "--max-downloads 500", "--write-subs"} {
		if !strings.Contains(joined, must) {
			t.Fatalf("expected %q in args: %v", must, args)
		}
	}
	if strings.Contains(joined, "rm -rf") || strings.Contains(joined, "pwned") {
		t.Fatalf("malicious channel title leaked into args: %v", args)
	}
	if len(args) < 2 || args[len(args)-2] != "--" || args[len(args)-1] != "https://www.youtube.com/@mkbhd/videos" {
		t.Fatalf("expected '-- <canonURL>' at end of args, got %v", args[len(args)-2:])
	}

	// Unsupported quality must error
	badQ := ch
	badQ.Quality = "bv*;rm -rf /"
	if _, err := creators.BuildArgs("archive", badQ, "/media/Creators/mkbhd"); err == nil {
		t.Fatalf("expected invalid quality to error")
	}
}

func TestJailDirAndSlugs(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":       "etc-passwd",
		"CON":                    "con-ch",
		"nul":                    "nul-ch",
		"COM1":                   "com1-ch",
		"   ":                    "channel-7",
		"..":                     "channel-7",
		"🎬🔥":                     "channel-7",
		strings.Repeat("x", 300): strings.Repeat("x", 48),
	}
	for in, want := range cases {
		if got := creators.SanitizeSlug(in, 7); got != want {
			t.Errorf("SanitizeSlug(%q) = %q, want %q", in, got, want)
		}
	}

	// Case-insensitive Windows containment check works on every OS
	if !creators.IsRelContained(`/Media/Creators/MKBHD`, `/media/creators/mkbhd/video.mkv`, true) {
		t.Fatalf("expected case-insensitive containment to pass")
	}
	if creators.IsRelContained(`/Media/Creators/MKBHD`, `/media/creators/other/video.mkv`, true) {
		t.Fatalf("expected sibling folder to fail containment")
	}

	mediaDir := t.TempDir()
	outside := t.TempDir()
	creatorsDir := filepath.Join(mediaDir, "Creators")
	_ = os.MkdirAll(creatorsDir, 0o755)

	if runtime.GOOS != "windows" {
		symJail := filepath.Join(creatorsDir, "evilslug")
		if err := os.Symlink(outside, symJail); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := creators.JailDir(mediaDir, "evilslug"); err == nil {
			t.Fatalf("expected symlinked jail to be refused")
		}
	}

	jail, err := creators.EnsureJailDir(mediaDir, "goodslug")
	if err != nil {
		t.Fatalf("EnsureJailDir: %v", err)
	}
	inFile := filepath.Join(jail, "2026-12-10 - Clip [dQw4w9WgXcQ].mkv")
	outFile := filepath.Join(outside, "escape.mkv")
	_ = os.WriteFile(inFile, []byte("ok"), 0o644)
	_ = os.WriteFile(outFile, []byte("bad"), 0o644)

	rel, err := creators.VerifyInsideJail(mediaDir, jail, inFile)
	if err != nil || rel != "Creators/goodslug/2026-12-10 - Clip [dQw4w9WgXcQ].mkv" {
		t.Fatalf("VerifyInsideJail valid failed: rel=%q err=%v", rel, err)
	}
	if _, err := creators.VerifyInsideJail(mediaDir, jail, outFile); err == nil {
		t.Fatalf("expected VerifyInsideJail to reject outside file")
	}
}

func TestFakeYTDLPExit101JailDropAndContextCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	mediaDir := t.TempDir()
	outside := t.TempDir()
	binDir := t.TempDir()

	jail, err := creators.EnsureJailDir(mediaDir, "stubch")
	if err != nil {
		t.Fatalf("EnsureJailDir: %v", err)
	}
	goodFile := filepath.Join(jail, "2026-12-10 - Demo [AbCdEfGhIjK].mkv")
	badFile := filepath.Join(outside, "outside [12345678901].mkv")
	_ = os.WriteFile(goodFile, []byte("video"), 0o644)
	_ = os.WriteFile(badFile, []byte("escape"), 0o644)

	// Fake yt-dlp that echoes one jailed file + one escaped file, then exits 101 (max-downloads reached).
	fakeBin := filepath.Join(binDir, "yt-dlp-fake")
	script := "#!/bin/sh\n" +
		"echo '" + goodFile + "'\n" +
		"echo '" + badFile + "'\n" +
		"exit 101\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}

	ch := creators.Channel{
		ChannelURL: "https://www.youtube.com/@stubch/videos",
		Quality:    "1080p",
		MaxVideos:  5,
	}
	res, _, err := creators.RunArchive(context.Background(), fakeBin, ch, mediaDir, jail)
	if err != nil {
		t.Fatalf("RunArchive exit 101 should succeed, got: %v", err)
	}
	if !res.HitMaxCap {
		t.Fatalf("expected HitMaxCap=true on exit 101")
	}
	if len(res.ArchivedRelPaths) != 1 || !strings.HasSuffix(res.ArchivedRelPaths[0], "[AbCdEfGhIjK].mkv") {
		t.Fatalf("expected only jailed path to survive, got %v", res.ArchivedRelPaths)
	}

	// Context cancellation kills sleeping yt-dlp cleanly
	sleepBin := filepath.Join(binDir, "yt-dlp-sleep")
	_ = os.WriteFile(sleepBin, []byte("#!/bin/sh\nsleep 30\n"), 0o755)
	cctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err = creators.RunArchive(cctx, sleepBin, ch, mediaDir, jail)
	if err == nil {
		t.Fatalf("expected error on cancelled context")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancellation took too long: %v", time.Since(start))
	}
}

func TestResetAllDataCoversEveryTable(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := creators.NewService(dbm)
	if _, err := svc.Create(ctx, creators.CreateInput{
		Title: "Test Creator", ChannelURL: "https://www.youtube.com/@testcreator", MaxVideos: 10, Quality: "1080p",
	}); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	if err := dbm.ResetAllData(ctx); err != nil {
		t.Fatalf("ResetAllData: %v", err)
	}

	rows, err := dbm.Main.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT IN ('schema_meta','schema_migrations','schema_compat','sqlite_sequence')")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			tables = append(tables, name)
		}
	}
	rows.Close()

	for _, name := range tables {
		var cnt int
		if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+name).Scan(&cnt); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if cnt != 0 {
			t.Fatalf("table %s still has %d rows after ResetAllData", name, cnt)
		}
	}

	// Also verify every table in activity.db is wiped by ResetAllData
	actRows, err := dbm.Activity.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT IN ('schema_meta','schema_migrations','schema_compat','sqlite_sequence')")
	if err != nil {
		t.Fatalf("list activity tables: %v", err)
	}
	var actTables []string
	for actRows.Next() {
		var name string
		if err := actRows.Scan(&name); err == nil {
			actTables = append(actTables, name)
		}
	}
	actRows.Close()
	for _, name := range actTables {
		var cnt int
		if err := dbm.Activity.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+name).Scan(&cnt); err != nil {
			t.Fatalf("count activity.%s: %v", name, err)
		}
		if cnt != 0 {
			t.Fatalf("activity table %s still has %d rows after ResetAllData", name, cnt)
		}
	}
}
