package unpack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSafeRelPath(t *testing.T) {
	refused := []string{
		"../evil.txt", "a/../../evil.txt", `..\evil.txt`, `a\..\..\evil.txt`, "/etc/passwd", `\\server\share\x`,
		"C:/Windows/x.txt", `c:\x.txt`, "", "./", strings.Repeat("d/", 80) + "x",
	}
	for _, name := range refused {
		if rel, reason := safeRelPath(name); reason == "" {
			t.Errorf("%q should be refused, got %q", name, rel)
		}
	}
	cleaned := map[string]string{
		"dir/file.txt":               "dir/file.txt",
		`dir\file.txt`:               "dir/file.txt",
		"./a//b/./c.txt":             "a/b/c.txt",
		"CON.txt":                    "_CON.txt",
		"sub/nul":                    "sub/_nul",
		"lpt1.tar.gz":                "_lpt1.tar.gz",
		"COM0.mkv":                   "_COM0.mkv",
		"sub/lpt0":                   "sub/_lpt0",
		"com¹.txt":                   "_com¹.txt",
		"LPT³":                       "_LPT³",
		"COM10.mkv":                  "COM10.mkv",
		"what?.mkv":                  "what_.mkv",
		`a<b>c:"d|e*.txt`:            "a_b_c__d_e_.txt",
		"trailing dot. ":             "trailing dot",
		"tab\there\x00.txt":          "tabhere.txt",
		"photo\u202Egpj.exe":         "photogpj.exe",
		"bad\xff\xfename.txt":        "bad_name.txt",
		"emoji 🎬 映画.mkv":             "emoji 🎬 映画.mkv",
		"family 👨‍👩‍👧.txt":           "family 👨‍👩‍👧.txt",
		"private\uE000use\uFFFE.txt": "private_use_.txt",
		"...":                        "_",
	}
	for raw, want := range cleaned {
		got, reason := safeRelPath(raw)
		if reason != "" || got != want {
			t.Errorf("safeRelPath(%q) = %q (%s), want %q", raw, got, reason, want)
		}
	}
}

func TestLongNamesAreCutOnRuneBoundaries(t *testing.T) {
	long := strings.Repeat("映", 120) + ".mkv"
	got, reason := safeRelPath(long)
	if reason != "" || len(got) > 255 || !strings.HasSuffix(got, ".mkv") {
		t.Fatalf("long name not shortened correctly: %d bytes, %s", len(got), reason)
	}
	if strings.ToValidUTF8(got, "") != got {
		t.Fatalf("shortened name is not valid UTF-8")
	}
}

func TestHostileEntriesAreRefused(t *testing.T) {
	payload := []byte("hostile")
	cases := map[string]rarEntry{
		"parent traversal":    {name: "../escape.txt", data: payload},
		"deep traversal":      {name: "a/b/../../../escape.txt", data: payload},
		"backslash traversal": {name: `..\escape.txt`, data: payload},
		"absolute path":       {name: "/tmp/escape.txt", data: payload},
		"drive letter":        {name: "C:/escape.txt", data: payload},
		"symlink record":      {name: "link", linkType: 1, target: "/etc/hostname"},
		"hard link record":    {name: "link", linkType: 4, target: "other"},
		"file copy record":    {name: "link", linkType: 5, target: "other"},
		"symlink by mode":     {name: "link", data: []byte("/etc/hostname"), unixMode: 0o120777},
		"character device":    {name: "dev", unixMode: 0o020666},
		"block device":        {name: "dev", unixMode: 0o060666},
		"named pipe":          {name: "pipe", unixMode: 0o010666},
	}
	for label, hostile := range cases {
		t.Run(label, func(t *testing.T) {
			path := writeRAR5(t, rarEntry{name: "ok.txt", data: []byte("fine")}, hostile)
			root := t.TempDir()
			dest := filepath.Join(root, "job", "out")
			_, err := extract(t, path, Options{Dest: dest})
			wantKind(t, err, KindUnsafe)
			wantUntouched(t, dest)
			if got := tree(t, root); len(got) != 0 {
				t.Fatalf("nothing may be written anywhere, found %v", got)
			}
		})
	}
}

func TestSymlinkStoredByArchiverIsRefused(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	_, err := extract(t, filepath.Join("testdata", "hostile", "symlink5.rar"), Options{Dest: dest})
	wantKind(t, err, KindUnsafe)
	wantUntouched(t, dest)
}

func TestAwkwardNamesAreUnpackedSafely(t *testing.T) {
	path := writeRAR5(t,
		rarEntry{name: "CON.txt", data: []byte("reserved")},
		rarEntry{name: "bad\xff\xfe.txt", data: []byte("not utf-8")},
		rarEntry{name: "photo\u202Egpj.txt", data: []byte("direction override")},
		rarEntry{name: "ctl\x01\x1f.txt", data: []byte("control")},
		rarEntry{name: strings.Repeat("L", 400) + ".txt", data: []byte("long")},
	)
	dest := filepath.Join(t.TempDir(), "out")
	if _, err := extract(t, path, Options{Dest: dest}); err != nil {
		t.Fatalf("extract: %v", err)
	}
	got := tree(t, dest)
	want := []string{strings.Repeat("L", 251) + ".txt", "_CON.txt", "bad_.txt", "ctl.txt", "photogpj.txt"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("unexpected names:\n got %v\nwant %v", got, want)
	}
}

func TestNamesDifferingOnlyByCaseAreAllKept(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	res, err := extract(t, filepath.Join("testdata", "names", "names5.rar"), Options{Dest: dest})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(res.Files) != 6 {
		t.Fatalf("expected 6 files, got %d: %v", len(res.Files), res.Files)
	}
	seen := map[string]bool{}
	contents := map[string]bool{}
	for _, f := range res.Files {
		rel, _ := filepath.Rel(dest, f)
		key := foldKey(filepath.ToSlash(rel))
		if seen[key] {
			t.Fatalf("two files collide when case is ignored: %s", rel)
		}
		seen[key] = true
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		contents[string(data)] = true
	}
	for _, want := range []string{"upper\n", "lower\n", "a\n", "b\n", "unicode\n", "long\n"} {
		if !contents[want] {
			t.Errorf("content %q was lost", want)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "ünïcødé 映画 🎬.txt")); err != nil {
		t.Errorf("unicode name not preserved: %v", err)
	}
	folders := 0
	entries, _ := os.ReadDir(dest)
	for _, ent := range entries {
		if ent.IsDir() {
			folders++
		}
	}
	if folders != 1 {
		t.Errorf("folders differing only by case should be merged into one, found %d", folders)
	}
}

func TestExistingFilesAreNeverOverwritten(t *testing.T) {
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, "Notes.TXT"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{Dest: dest})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "Notes.TXT")); string(got) != "mine" {
		t.Fatalf("existing file was replaced")
	}
	found := false
	for _, f := range res.Files {
		found = found || filepath.Base(f) == "notes (2).txt"
	}
	if !found {
		t.Fatalf("clashing file should get a numbered name, got %v", res.Files)
	}
	if sourceSums(t)["notes.txt"] != fileSum(t, filepath.Join(dest, "notes (2).txt")) {
		t.Fatalf("renamed file has wrong content")
	}
}

func TestSizeAndCountCeilings(t *testing.T) {
	t.Run("entry count", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "out")
		_, err := extract(t, filepath.Join("testdata", "solid", "many5.rar"), Options{Dest: dest, MaxEntries: 20})
		wantKind(t, err, KindTooLarge)
		wantUntouched(t, dest)
	})
	t.Run("total bytes", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "out")
		_, err := extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{Dest: dest, MaxBytes: 1000})
		wantKind(t, err, KindTooLarge)
		wantUntouched(t, dest)
	})
	for _, bomb := range []string{"ratio5.rar", "ratio.7z"} {
		t.Run("compression ratio "+bomb, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, filepath.Join("testdata", "hostile", bomb), Options{Dest: dest, RatioFloor: 1 << 20})
			wantKind(t, err, KindTooLarge)
			wantUntouched(t, dest)
		})
	}
}

func TestFailsBeforeWritingWhenDiskIsTooSmall(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	free := func(string) (uint64, error) { return 4000, nil }
	_, err := extract(t, filepath.Join("testdata", "parts5", "set.part1.rar"), Options{Dest: dest, FreeBytes: free})
	ue := wantKind(t, err, KindDiskFull)
	if !strings.Contains(ue.Error(), "out of disk space") || !strings.Contains(ue.Error(), "6.8 KiB") {
		t.Fatalf("message should say how much is needed: %v", ue)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination must not even be created when space is short")
	}

	reserve := func(string) (uint64, error) { return 10000, nil }
	_, err = extract(t, filepath.Join("testdata", "parts5", "set.part1.rar"), Options{Dest: dest, FreeBytes: reserve, ReserveBytes: 8000})
	wantKind(t, err, KindDiskFull)
}

func TestDiskFullWhileWritingIsReported(t *testing.T) {
	err := classify("a.rar", &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC})
	if err.Kind != KindDiskFull {
		t.Fatalf("expected disk-full, got %d", err.Kind)
	}
}

// scriptedSource is an archive whose headers and data are made up by a test.
type scriptedSource struct {
	entries []entry
	data    func(index int, p []byte) (int, error)
	index   int
}

func (s *scriptedSource) next() (*entry, error) {
	if s.index >= len(s.entries) {
		return nil, io.EOF
	}
	s.index++
	return &s.entries[s.index-1], nil
}

func (s *scriptedSource) Read(p []byte) (int, error) { return s.data(s.index-1, p) }
func (s *scriptedSource) Close() error               { return nil }

func scripted(entries []entry, data func(int, []byte) (int, error)) *archive {
	return &archive{format: "test", name: "scripted", packed: 100, open: func(string) (source, error) {
		return &scriptedSource{entries: entries, data: data}, nil
	}}
}

func TestEntryLargerThanItsHeaderIsStopped(t *testing.T) {
	endless := func(_ int, p []byte) (int, error) { return len(p), nil }
	dest := filepath.Join(t.TempDir(), "out")

	declared := scripted([]entry{{name: "a.bin", size: 10}}, endless)
	_, err := declared.extract(context.Background(), Options{Dest: dest})
	wantKind(t, err, KindCorrupt)
	wantUntouched(t, dest)

	unknown := scripted([]entry{{name: "a.bin", size: -1}}, endless)
	_, err = unknown.extract(context.Background(), Options{Dest: dest, MaxBytes: 4 << 20})
	wantKind(t, err, KindTooLarge)
	wantUntouched(t, dest)
}

func TestCancellationRemovesPartialOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	served := 0
	data := func(_ int, p []byte) (int, error) {
		served++
		if served == 3 {
			cancel()
		}
		return len(p), nil
	}
	dest := filepath.Join(t.TempDir(), "out")
	a := scripted([]entry{{name: "big.bin", size: 64 << 20}}, data)
	_, err := a.extract(ctx, Options{Dest: dest})
	wantKind(t, err, KindCancelled)
	wantUntouched(t, dest)
}

func TestReadErrorRemovesPartialOutput(t *testing.T) {
	data := func(index int, p []byte) (int, error) {
		if index == 0 {
			return 0, io.EOF
		}
		return 0, errors.New("read failed")
	}
	dest := filepath.Join(t.TempDir(), "out")
	a := scripted([]entry{{name: "first.txt", size: 0}, {name: "second.txt", size: 5}}, data)
	if _, err := a.extract(context.Background(), Options{Dest: dest}); err == nil {
		t.Fatal("expected an error")
	}
	wantUntouched(t, dest)
}

func TestStaleStagingFoldersAreRemoved(t *testing.T) {
	dest := t.TempDir()
	stale := filepath.Join(dest, stagePrefix+"old")
	if err := os.MkdirAll(filepath.Join(stale, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{Dest: dest}); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale staging folder should be removed")
	}
}

func TestProgressReportsTotals(t *testing.T) {
	var last Progress
	calls := 0
	_, err := extract(t, filepath.Join("testdata", "parts5", "set.part1.rar"), Options{Progress: func(p Progress) {
		calls++
		last = p
	}})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if calls == 0 || last.BytesDone != 6920 || last.BytesTotal != 6920 || last.EntriesDone != 2 || last.EntriesTotal != 2 {
		t.Fatalf("unexpected final progress after %d calls: %+v", calls, last)
	}
}

func TestUnknownFormatIsUnsupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.rar")
	if err := os.WriteFile(path, []byte("this is plain text, not an archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := extract(t, path, Options{})
	wantKind(t, err, KindUnsupported)
}

func TestFreeSpaceEqualToTheReserveIsRefusedWhenSizesAreUnknown(t *testing.T) {
	served := 0
	data := func(_ int, p []byte) (int, error) {
		if served++; served > 1 {
			return 0, io.EOF
		}
		return len(p), nil
	}
	dest := filepath.Join(t.TempDir(), "out")
	a := scripted([]entry{{name: "a.bin", size: -1}}, data)
	free := func(string) (uint64, error) { return 8000, nil }
	_, err := a.extract(context.Background(), Options{Dest: dest, FreeBytes: free, ReserveBytes: 8000})
	wantKind(t, err, KindDiskFull)
	wantUntouched(t, dest)
}
