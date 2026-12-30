package unpack

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func writeParts(t *testing.T, dir, stem string, data []byte, partSize int) {
	t.Helper()
	for n := 1; len(data) > 0; n++ {
		size := partSize
		if size > len(data) {
			size = len(data)
		}
		name := filepath.Join(dir, stem+"."+string([]byte{'0', '0' + byte(n/10), '0' + byte(n%10)}))
		if err := os.WriteFile(name, data[:size], 0o644); err != nil {
			t.Fatal(err)
		}
		data = data[size:]
	}
}

func TestJoinSplitFiles(t *testing.T) {
	dir := t.TempDir()
	whole := bytes.Repeat([]byte("split video stream "), 500)
	writeParts(t, dir, "movie.mkv", whole, 3000)
	res, err := JoinSplitFiles(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if len(res.Joined) != 1 {
		t.Fatalf("expected one joined file, got %+v", res)
	}
	got, err := os.ReadFile(filepath.Join(dir, "movie.mkv"))
	if err != nil || !bytes.Equal(got, whole) {
		t.Fatalf("joined file is wrong: %v", err)
	}
	if files := tree(t, dir); len(files) != 1 {
		t.Fatalf("parts should be removed after joining, found %v", files)
	}
}

func TestJoinSplitFilesNamesMissingPart(t *testing.T) {
	dir := t.TempDir()
	writeParts(t, dir, "movie.mkv", bytes.Repeat([]byte("x"), 9000), 3000)
	if err := os.Remove(filepath.Join(dir, "movie.mkv.002")); err != nil {
		t.Fatal(err)
	}
	_, err := JoinSplitFiles(context.Background(), dir, nil)
	ue := wantKind(t, err, KindMissingVolume)
	if ue.Volume != "movie.mkv.002" {
		t.Fatalf("expected movie.mkv.002, got %q", ue.Volume)
	}
	if files := tree(t, dir); len(files) != 2 {
		t.Fatalf("parts must be kept and nothing half-joined left: %v", files)
	}
}

func TestJoinSplitFilesChecksFreeSpaceFirst(t *testing.T) {
	dir := t.TempDir()
	writeParts(t, dir, "movie.mkv", bytes.Repeat([]byte("x"), 9000), 3000)
	_, err := JoinSplitFiles(context.Background(), dir, func(string) (uint64, error) { return 100, nil })
	wantKind(t, err, KindDiskFull)
	if files := tree(t, dir); len(files) != 3 {
		t.Fatalf("parts must be untouched: %v", files)
	}
}

func TestJoinSplitFilesLeavesArchivesAndUnrelatedFilesAlone(t *testing.T) {
	dir := fixture(t, "sevenzip")
	for _, name := range []string{"lonely.001", "taken.mkv", "taken.mkv.001", "taken.mkv.002"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := tree(t, dir)
	res, err := JoinSplitFiles(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if len(res.Joined) != 0 || len(res.Archives) != 1 || filepath.Base(res.Archives[0]) != "split.7z.001" {
		t.Fatalf("unexpected result %+v", res)
	}
	if after := tree(t, dir); len(after) != len(before) {
		t.Fatalf("no file should be added or removed: %v", after)
	}
}

func TestJoinSplitFilesSkipsBlockedExtensions(t *testing.T) {
	dir := t.TempDir()
	writeParts(t, dir, "payload.exe", bytes.Repeat([]byte("MZ"), 2000), 1500)
	writeParts(t, dir, "script.PS1", bytes.Repeat([]byte("echo hi\n"), 200), 500)
	writeParts(t, dir, "setup.exe.", bytes.Repeat([]byte("MZ"), 2000), 1500)
	before := tree(t, dir)

	res, err := JoinSplitFiles(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if len(res.Joined) != 0 || len(res.Archives) != 0 {
		t.Fatalf("blocked extensions should not be joined, got %+v", res)
	}
	for _, blocked := range []string{"payload.exe", "script.PS1", "setup.exe."} {
		if _, err := os.Lstat(filepath.Join(dir, blocked)); !os.IsNotExist(err) {
			t.Fatalf("%s should not be created", blocked)
		}
	}
	if after := tree(t, dir); len(after) != len(before) {
		t.Fatalf("blocked parts should be untouched: %v", after)
	}
}

func TestCheckSFV(t *testing.T) {
	dir := fixture(t, "parts5")
	list := "; generated list\nset.part1.rar " + crcHex(t, filepath.Join(dir, "set.part1.rar")) +
		"\nset.part2.rar " + crcHex(t, filepath.Join(dir, "set.part2.rar")) + "\nabsent.rar 00000000\n../outside.rar 00000000\n"
	if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 100, 4)
	report, err := CheckSFV(context.Background(), dir)
	wantKind(t, err, KindCorrupt)
	if report.Checked != 3 || len(report.Damaged) != 1 || report.Damaged[0] != "set.part2.rar" || len(report.Missing) != 1 {
		t.Fatalf("unexpected report %+v", report)
	}

	clean := fixture(t, "parts5")
	if err := os.WriteFile(filepath.Join(clean, "set.sfv"), []byte("set.part1.rar "+crcHex(t, filepath.Join(clean, "set.part1.rar"))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if report, err := CheckSFV(context.Background(), clean); err != nil || report.Checked != 1 {
		t.Fatalf("intact file reported as damaged: %+v, %v", report, err)
	}
}

func crcHex(t *testing.T, path string) string {
	t.Helper()
	sum, err := fileCRC32(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	const digits = "0123456789ABCDEF"
	out := make([]byte, 8)
	for i := range out {
		out[i] = digits[(sum>>(28-4*uint(i)))&0xf]
	}
	return string(out)
}
