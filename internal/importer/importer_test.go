package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/movies"
)

type spyEv struct {
	mu   sync.Mutex
	list []events.Event
}

func (s *spyEv) Publish(_ context.Context, typ string, data map[string]any, _, _ string) (events.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := events.Event{Type: typ, Data: data}
	s.list = append(s.list, ev)
	return ev, nil
}

func TestSafeNameAndBuildTarget(t *testing.T) {
	if got := SafeName("CON"); got != "_CON" {
		t.Fatalf("CON -> %q", got)
	}
	if got := SafeName("LPT1.txt"); got != "_LPT1.txt" {
		t.Fatalf("LPT1.txt -> %q", got)
	}
	if got := SafeName("Dune: Part? Two..."); got != "Dune Part Two" {
		t.Fatalf("unsafe chars -> %q", got)
	}
	longTitle := strings.Repeat("é", 80) // 160 UTF-8 bytes
	trunc := SafeName(longTitle)
	if len(trunc) > 120 {
		t.Fatalf("expected <= 120 bytes, got %d", len(trunc))
	}

	movRel, err := BuildTarget(Target{Kind: "movie", Title: "Dune: Part Two", Year: 2024, SlotLabel: "4K DV Remux", Ext: ".MKV"})
	if err != nil || movRel != "Movies/Dune Part Two (2024)/Dune Part Two (2024) - [4K DV Remux].mkv" {
		t.Fatalf("movie target: %q err=%v", movRel, err)
	}
	movNoYr, err := BuildTarget(Target{Kind: "movie", Title: "Tenet", Year: 0, SlotLabel: "", Ext: ".mp4"})
	if err != nil || movNoYr != "Movies/Tenet/Tenet.mp4" {
		t.Fatalf("movie year=0 target: %q err=%v", movNoYr, err)
	}
	epRel, err := BuildTarget(Target{Kind: "episode", Title: "Severance", Season: 2, Episode: 3, Ext: ".mkv"})
	if err != nil || epRel != "TV/Severance/Season 02/Severance - S02E03.mkv" {
		t.Fatalf("episode target: %q err=%v", epRel, err)
	}
	if _, err := BuildTarget(Target{Kind: "movie", Title: "Bad", Ext: ".wmv"}); err == nil {
		t.Fatal("expected .wmv rejected (not playable in Web Player)")
	}
}

func TestResolveSourceSecurityAndPathMaps(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	outside := filepath.Join(root, "outside")
	_ = os.MkdirAll(filepath.Join(staging, "complete"), 0o755)
	_ = os.MkdirAll(outside, 0o755)
	goodFile := filepath.Join(staging, "complete", "film.mkv")
	outFile := filepath.Join(outside, "secret.mkv")
	_ = os.WriteFile(goodFile, []byte("video"), 0o644)
	_ = os.WriteFile(outFile, []byte("secret"), 0o644)

	maps := []PathMap{{Remote: "/downloads", Local: staging}}
	got, err := ResolveSource(staging, "/downloads/complete/film.mkv", maps)
	if err != nil || filepath.Base(got) != "film.mkv" {
		t.Fatalf("mapped resolve failed: got=%q err=%v", got, err)
	}
	// Segment boundary check: /downloads2 must NOT match /downloads!
	if _, err := ResolveSource(staging, "/downloads2/complete/film.mkv", maps); err == nil {
		t.Fatal("expected /downloads2 not to match /downloads map")
	}
	if _, err := ResolveSource(staging, outFile, nil); !errors.Is(err, ErrOutsideStaging) {
		t.Fatalf("expected ErrOutsideStaging for outside file, got %v", err)
	}
	if _, err := ResolveSource(staging, filepath.Join(staging, "..", "outside", "secret.mkv"), nil); !errors.Is(err, ErrOutsideStaging) {
		t.Fatalf("expected ErrOutsideStaging for traversal, got %v", err)
	}
	if _, err := ResolveSource(staging, goodFile+"\x00", nil); err == nil {
		t.Fatal("expected NUL byte rejected")
	}

	// Symlink rejection (both file & dir escape)
	symPath := filepath.Join(staging, "link.mkv")
	if err := os.Symlink(goodFile, symPath); err == nil {
		if _, err := ResolveSource(staging, symPath, nil); !errors.Is(err, ErrSymlinkRejected) {
			t.Fatalf("expected ErrSymlinkRejected, got %v", err)
		}
	} else if runtime.GOOS != "windows" {
		t.Fatalf("os.Symlink: %v", err)
	}
}

func TestNormalizePathMaps(t *testing.T) {
	loc := filepath.Join(t.TempDir(), "staging")
	norm, err := NormalizePathMaps([]PathMap{
		{Remote: " /downloads/complete/// ", Local: loc + string(filepath.Separator)},
	})
	if err != nil {
		t.Fatalf("valid map rejected: %v", err)
	}
	if len(norm) != 1 || norm[0].Remote != "/downloads/complete" || norm[0].Local != filepath.Clean(loc) {
		t.Fatalf("unexpected normalized map: %+v", norm)
	}

	// Empty slice returns non-nil empty slice
	empty, err := NormalizePathMaps(nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v err=%v", empty, err)
	}

	// Reject root remote, root local, relative local, duplicates, >10
	badCases := [][]PathMap{
		{{Remote: "/", Local: loc}},
		{{Remote: "///", Local: loc}},
		{{Remote: "/a/..", Local: loc}},
		{{Remote: "C:\\", Local: loc}},
		{{Remote: "relative/dir", Local: loc}},
		{{Remote: "/downloads", Local: "relative/staging"}},
		{{Remote: "/downloads", Local: string(filepath.Separator)}},
		{{Remote: "/downloads", Local: loc}, {Remote: "/downloads/", Local: loc}},
	}
	for i, tc := range badCases {
		if _, err := NormalizePathMaps(tc); err == nil {
			t.Fatalf("case %d: expected error for %+v", i, tc)
		}
	}
	tooMany := make([]PathMap, 11)
	for i := range tooMany {
		tooMany[i] = PathMap{Remote: "/dl" + string(rune('a'+i)), Local: loc}
	}
	if _, err := NormalizePathMaps(tooMany); err == nil {
		t.Fatal("expected error for >10 path maps")
	}
}

func TestPickVideoStabilitySampleMalwareAndLargest(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	mainFile := filepath.Join(dir, "Movie.2026.2160p.mkv")
	sampleFile := filepath.Join(dir, "Movie.2026.sample.mkv")
	partFile := filepath.Join(dir, "Movie.2026.mkv.!qB")
	_ = os.WriteFile(mainFile, make([]byte, 4096), 0o644)
	_ = os.WriteFile(sampleFile, make([]byte, 8192), 0o644)
	_ = os.WriteFile(partFile, make([]byte, 9999), 0o644)

	// Fresh file (5s old) -> StillSettlingError
	_ = os.Chtimes(mainFile, now.Add(-5*time.Second), now.Add(-5*time.Second))
	_, _, err := PickVideo(dir, Options{StableFor: 60 * time.Second, Now: func() time.Time { return now }})
	var settling *StillSettlingError
	if !errors.As(err, &settling) {
		t.Fatalf("expected StillSettlingError, got %v", err)
	}

	// Old enough (65s) -> picks mainFile, ignoring larger sample & .!qB
	_ = os.Chtimes(mainFile, now.Add(-65*time.Second), now.Add(-65*time.Second))
	picked, sz, err := PickVideo(dir, Options{StableFor: 60 * time.Second, Now: func() time.Time { return now }})
	if err != nil || picked != mainFile || sz != 4096 {
		t.Fatalf("PickVideo: path=%q sz=%d err=%v", picked, sz, err)
	}

	// Malware anywhere in payload blocks the entire directory!
	_ = os.WriteFile(filepath.Join(dir, "CodecInstaller.exe"), []byte("bad"), 0o644)
	if _, _, err := PickVideo(dir, Options{StableFor: 0, Now: func() time.Time { return now }}); !errors.Is(err, ErrMalwareFound) {
		t.Fatalf("expected ErrMalwareFound, got %v", err)
	}
}

func TestPlaceFileHardlinkNoClobberAndCopyFallback(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.mkv")
	media := filepath.Join(root, "media")
	_ = os.MkdirAll(media, 0o755)
	_ = os.WriteFile(src, []byte("hello-media-bytes"), 0o644)

	dst := filepath.Join(media, "Movies", "Test", "Test.mkv")
	method, err := PlaceFile(context.Background(), media, src, dst, false)
	if err != nil || method != "hardlink" {
		t.Fatalf("hardlink PlaceFile: method=%q err=%v", method, err)
	}
	si, _ := os.Stat(src)
	di, _ := os.Stat(dst)
	if !os.SameFile(si, di) {
		t.Fatal("expected same inode for hardlink")
	}

	// Idempotent retry on same file returns "existing"
	method2, err := PlaceFile(context.Background(), media, src, dst, false)
	if err != nil || method2 != "existing" {
		t.Fatalf("idempotent retry: method=%q err=%v", method2, err)
	}

	// Different source refuses to clobber existing destination
	otherSrc := filepath.Join(root, "other.mkv")
	_ = os.WriteFile(otherSrc, []byte("other"), 0o644)
	if _, err := PlaceFile(context.Background(), media, otherSrc, dst, false); !errors.Is(err, ErrTargetExists) {
		t.Fatalf("expected ErrTargetExists on clobber attempt, got %v", err)
	}

	// Simulate EXDEV on first link -> falls back to atomic copy; cancelled ctx leaves zero .vibarr.import.tmp!
	origLink := linkFn
	linkFn = func(oldname, newname string) error {
		if strings.HasSuffix(oldname, ".vibarr.import.tmp") {
			return origLink(oldname, newname)
		}
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	defer func() { linkFn = origLink }()

	dstCopy := filepath.Join(media, "Movies", "CopyTest", "CopyTest.mkv")
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PlaceFile(cancelCtx, media, src, dstCopy, false); err == nil {
		t.Fatal("expected error on cancelled copy")
	}
	if _, err := os.Stat(dstCopy + ".vibarr.import.tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file was not cleaned up after cancelled copy")
	}

	// Non-cancelled EXDEV succeeds via copy!
	mCopy, err := PlaceFile(context.Background(), media, src, dstCopy, false)
	if err != nil || mCopy != "copy" {
		t.Fatalf("copy fallback: method=%q err=%v", mCopy, err)
	}
}

func TestImportOneEndToEndConcurrencyAndOverlapGuard(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	media := filepath.Join(root, "media")
	_ = os.MkdirAll(staging, 0o755)
	_ = os.MkdirAll(media, 0o755)

	dbm, err := db.Open(filepath.Join(root, "vibarr.db"), filepath.Join(root, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	evs := &spyEv{}

	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Interstellar", Year: 2014,
		Slots: []movies.SlotInput{{Label: "4K DV", Profile: "2160p-dv-remux"}},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	tid := m.ID
	dlItem, err := dlSvc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, "Interstellar.2014.2160p.mkv", "usenet")
	if err != nil {
		t.Fatalf("CreateDownload: %v", err)
	}

	payloadDir := filepath.Join(staging, "Interstellar.2014.2160p")
	_ = os.MkdirAll(payloadDir, 0o755)
	_ = os.WriteFile(filepath.Join(payloadDir, "Interstellar.2014.2160p.mkv"), make([]byte, 2048), 0o644)

	// Overlap guard test
	overlapSvc := New(dbm, dlSvc, evs, Config{
		StagingDir: func(context.Context) string { return media },
		MediaDir:   func(context.Context) string { return media },
	}, Options{StableFor: 0})
	if _, err := overlapSvc.ImportOne(ctx, dlItem.ID, filepath.Join(payloadDir, "Interstellar.2014.2160p.mkv")); !errors.Is(err, ErrOverlapConfig) {
		t.Fatalf("expected ErrOverlapConfig, got %v", err)
	}

	svc := New(dbm, dlSvc, evs, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return media },
	}, Options{StableFor: 0})

	// Concurrent single-flight ImportOne: 1 imported, 1 already!
	var wg sync.WaitGroup
	results := make([]Result, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = svc.ImportOne(ctx, dlItem.ID, payloadDir)
		}(i)
	}
	wg.Wait()

	importedCnt, alreadyCnt := 0, 0
	for i := 0; i < 2; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d err=%v", i, errs[i])
		}
		if results[i].Status == "imported" {
			importedCnt++
		} else if results[i].Status == "already" {
			alreadyCnt++
		}
	}
	if importedCnt != 1 || alreadyCnt != 1 {
		t.Fatalf("expected 1 imported & 1 already, got %+v", results)
	}

	// Verify slot is now available with canonical relative file_path, and download.imported published once!
	gotM, _ := movSvc.GetMovie(ctx, m.ID)
	wantRel := "Movies/Interstellar (2014)/Interstellar (2014) - [4K DV].mkv"
	if gotM.Slots[0].Status != "available" || gotM.Slots[0].FilePath != wantRel || gotM.Slots[0].FileSizeBytes != 2048 {
		t.Fatalf("unexpected slot after import: %+v", gotM.Slots[0])
	}
	gotDL, _ := dlSvc.GetDownload(ctx, dlItem.ID)
	if gotDL.State != "imported" || gotDL.FinalPath != wantRel {
		t.Fatalf("unexpected download after import: %+v", gotDL)
	}
	if len(evs.list) != 1 || evs.list[0].Type != "download.imported" {
		t.Fatalf("expected 1 download.imported event, got %+v", evs.list)
	}
}

func TestImportSidecarSubtitlesPreservedAndNoOverwrite(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	stage := filepath.Join(root, "staging")
	media := filepath.Join(root, "media")
	_ = os.MkdirAll(stage, 0o755)
	_ = os.MkdirAll(media, 0o755)
	dbm, err := db.Open(filepath.Join(root, "vibarr.db"), filepath.Join(root, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	movSvc := movies.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	evs := &spyEv{}

	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Arrival", Year: 2016,
		Slots: []movies.SlotInput{{Label: "4K DV", Profile: "2160p-dv-remux"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tid := m.ID
	dlItem, err := dlSvc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, "Arrival.2016.2160p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	payloadDir := filepath.Join(stage, "Arrival.2016.2160p")
	subsDir := filepath.Join(payloadDir, "Subs")
	if err := os.MkdirAll(subsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(payloadDir, "Arrival.2016.mkv"), make([]byte, 2048), 0o644)
	_ = os.WriteFile(filepath.Join(payloadDir, "Arrival.2016.en.forced.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nNew EN\n"), 0o644)
	_ = os.WriteFile(filepath.Join(subsDir, "Spanish.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHola\n"), 0o644)

	// Pre-populate an existing English subtitle at the destination — must NOT be overwritten!
	dstDir := filepath.Join(media, "Movies", "Arrival (2016)")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existingSub := filepath.Join(dstDir, "Arrival (2016) - [4K DV].en.forced.srt")
	_ = os.WriteFile(existingSub, []byte("KEEP-EXISTING-SUBTITLE"), 0o644)

	svc := New(dbm, dlSvc, evs, Config{
		StagingDir: func(context.Context) string { return stage },
		MediaDir:   func(context.Context) string { return media },
	}, Options{StableFor: 0})

	res, err := svc.ImportOne(ctx, dlItem.ID, payloadDir)
	if err != nil {
		t.Fatalf("ImportOne: %v", err)
	}
	if res.SubtitlesImported != 1 {
		t.Fatalf("expected 1 new subtitle imported (Spanish) and 1 skipped (existing EN), got %d", res.SubtitlesImported)
	}
	gotExisting, _ := os.ReadFile(existingSub)
	if string(gotExisting) != "KEEP-EXISTING-SUBTITLE" {
		t.Fatalf("existing subtitle was overwritten: %q", string(gotExisting))
	}
	gotSpanish, err := os.ReadFile(filepath.Join(dstDir, "Arrival (2016) - [4K DV].es.srt"))
	if err != nil || !strings.Contains(string(gotSpanish), "Hola") {
		t.Fatalf("Spanish sidecar subtitle not imported: err=%v data=%q", err, string(gotSpanish))
	}
}

func TestImportRetryBackoffAndQuarantine(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	svc := New(nil, nil, nil, Config{}, Options{
		Now:             func() time.Time { return now },
		MaxSweepRetries: 3,
		RetryBackoff:    []time.Duration{2 * time.Minute, 5 * time.Minute},
	})

	if skip, _ := svc.shouldSkipBackoff(42); skip {
		t.Fatalf("fresh download should not be in backoff")
	}
	if att, q := svc.recordTransientFailure(42); att != 1 || q {
		t.Fatalf("attempt 1: got (%d, %v)", att, q)
	}
	if skip, _ := svc.shouldSkipBackoff(42); !skip {
		t.Fatalf("expected download to be skipped during 2m backoff")
	}
	now = now.Add(3 * time.Minute)
	if skip, _ := svc.shouldSkipBackoff(42); skip {
		t.Fatalf("expected backoff to expire after 3m")
	}
	if att, q := svc.recordTransientFailure(42); att != 2 || q {
		t.Fatalf("attempt 2: got (%d, %v)", att, q)
	}
	now = now.Add(6 * time.Minute)
	if att, q := svc.recordTransientFailure(42); att != 3 || !q {
		t.Fatalf("attempt 3 should quarantine: got (%d, %v)", att, q)
	}
}

func TestApplyPathMapsUNCAndPOSIXBackslash(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		local  string
		raw    string
		want   string
	}{
		{"prefix_collision", "/downloads", "/data/stage", "/downloads2/x.mkv", "/downloads2/x.mkv"},
		{"trailing_slashes", "/downloads/", "/data/stage/", "/downloads/x.mkv", filepath.Join("/data/stage", "x.mkv")},
		{"exact_match", "/downloads", "/data/stage", "/downloads", filepath.Clean("/data/stage")},
		{"windows_drive_ci", `C:\Downloads`, "/data/stage", `c:/downloads\Movie\m.mkv`, filepath.Join("/data/stage", "Movie", "m.mkv")},
		{"unc_share_ci", `\\nas\dl`, "/data/stage", `\\NAS\dl\Movie\m.mkv`, filepath.Join("/data/stage", "Movie", "m.mkv")},
		{"win_extended_prefix", `\\?\C:\Downloads`, "/data/stage", `\\?\C:\Downloads\m.mkv`, filepath.Join("/data/stage", "m.mkv")},
		{"posix_literal_backslash", "/dl", "/data/stage", `/dl/odd\name.mkv`, filepath.Join("/data/stage", `odd\name.mkv`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			maps, err := NormalizePathMaps([]PathMap{{Remote: tc.remote, Local: tc.local}})
			if err != nil {
				t.Fatalf("NormalizePathMaps(%q, %q) err = %v", tc.remote, tc.local, err)
			}
			got := ApplyPathMaps(tc.raw, maps)
			if got != tc.want {
				t.Fatalf("ApplyPathMaps(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNormalizeSubtitleTagHindiRegionalAndVobSubPair(t *testing.T) {
	cases := map[string]string{
		"2_English":           "en",
		"eng.forced":          "en.forced",
		"3_Spanish_SDH":       "es.sdh",
		"hi":                  "hi",
		"en.hi":               "en.sdh",
		"pt-BR":               "pt-BR",
		"pt_br_forced":        "pt-BR.forced",
		"Brazilian":           "pt-BR",
		"zh-Hant":             "zh-Hant",
		"Movie.Name.2020.WEB": "",
	}
	for in, want := range cases {
		if got := normalizeSubtitleTag(in); got != want {
			t.Errorf("normalizeSubtitleTag(%q) = %q, want %q", in, got, want)
		}
	}

	// Verify VobSub .idx/.sub pair bumps together when .sub already exists in destination.
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	dstDir := filepath.Join(tmp, "media", "Movie (2024)")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.MkdirAll(dstDir, 0o755)

	vidPath := filepath.Join(srcDir, "Movie.2024.mkv")
	dstVid := filepath.Join(dstDir, "Movie (2024).mkv")
	_ = os.WriteFile(vidPath, []byte("vid"), 0o644)
	_ = os.WriteFile(dstVid, []byte("vid"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "Movie.2024.en.idx"), []byte("idxdata"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "Movie.2024.en.sub"), []byte("subdata"), 0o644)
	// Pre-existing .en.sub forces BOTH new .idx and .sub onto .en.2.{idx,sub}
	_ = os.WriteFile(filepath.Join(dstDir, "Movie (2024).en.sub"), []byte("old"), 0o644)

	n := importSidecarSubtitles(context.Background(), filepath.Join(tmp, "media"), vidPath, dstVid, false)
	if n != 2 {
		t.Fatalf("expected 2 VobSub files imported, got %d", n)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "Movie (2024).en.2.idx")); err != nil {
		t.Fatalf("expected Movie (2024).en.2.idx to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "Movie (2024).en.2.sub")); err != nil {
		t.Fatalf("expected Movie (2024).en.2.sub to exist: %v", err)
	}
}

func TestPickVideosClockSkewAndExtraPartials(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now().UTC()

	// 1. Future-dated video (NAS clock ahead by 10 minutes) must NOT loop forever as StillSettling.
	skewDir := filepath.Join(tmp, "skew")
	_ = os.MkdirAll(skewDir, 0o755)
	skewVid := filepath.Join(skewDir, "Future.Movie.2024.1080p.mkv")
	_ = os.WriteFile(skewVid, make([]byte, 2048), 0o644)
	futureTime := now.Add(10 * time.Minute)
	_ = os.Chtimes(skewVid, futureTime, futureTime)

	vids, err := PickVideos(skewDir, Options{
		StableFor: 60 * time.Second,
		Now:       func() time.Time { return now },
	})
	if err != nil || len(vids) != 1 {
		t.Fatalf("expected clock-skewed future video to be picked, got vids=%d err=%v", len(vids), err)
	}

	// 2. Active .aria2 control file and .syncthing. temp file must block import cleanly.
	for _, partialName := range []string{"Movie.mkv.aria2", ".syncthing.Movie.mkv.tmp", "Movie.mkv.filepart"} {
		pdir := filepath.Join(tmp, "p_"+strings.ReplaceAll(partialName, ".", "_"))
		_ = os.MkdirAll(pdir, 0o755)
		vid := filepath.Join(pdir, "Movie.2024.1080p.mkv")
		_ = os.WriteFile(vid, make([]byte, 2048), 0o644)
		oldTime := now.Add(-10 * time.Minute)
		_ = os.Chtimes(vid, oldTime, oldTime)
		pf := filepath.Join(pdir, partialName)
		_ = os.WriteFile(pf, []byte("downloading"), 0o644)
		recent := now.Add(-5 * time.Second)
		_ = os.Chtimes(pf, recent, recent)

		_, pErr := PickVideos(pdir, Options{
			StableFor: 60 * time.Second,
			Now:       func() time.Time { return now },
		})
		var settleErr *StillSettlingError
		if !errors.As(pErr, &settleErr) {
			t.Fatalf("expected StillSettlingError for active %q, got %v", partialName, pErr)
		}
	}
}
