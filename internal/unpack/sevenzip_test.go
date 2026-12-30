package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSevenZipPlain(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	res, err := extract(t, filepath.Join("testdata", "sevenzip", "plain.7z"), Options{Dest: dest})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if res.Format != "7z" {
		t.Fatalf("unexpected format %q", res.Format)
	}
	wantSources(t, dest, "payload.bin", "notes.txt")
}

func TestSevenZipSplitFromAnyPart(t *testing.T) {
	for _, part := range []string{"split.7z.001", "split.7z.002", "split.7z.004"} {
		t.Run(part, func(t *testing.T) {
			dir := fixture(t, "sevenzip")
			dest := filepath.Join(t.TempDir(), "out")
			res, err := extract(t, filepath.Join(dir, part), Options{Dest: dest})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if len(res.Volumes) != 4 {
				t.Fatalf("expected 4 parts, got %v", res.Volumes)
			}
			wantSources(t, dest, "payload.bin", "notes.txt")
		})
	}
}

func TestSevenZipMissingPartIsNamed(t *testing.T) {
	for _, missing := range []string{"split.7z.001", "split.7z.002", "split.7z.004"} {
		t.Run(missing, func(t *testing.T) {
			dir := fixture(t, "sevenzip")
			if err := os.Remove(filepath.Join(dir, missing)); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, filepath.Join(dir, "split.7z.003"), Options{Dest: dest})
			ue := wantKind(t, err, KindMissingVolume)
			if ue.Volume != missing {
				t.Fatalf("expected %q to be named, got %q", missing, ue.Volume)
			}
			wantUntouched(t, dest)
		})
	}
}

func TestSevenZipDamagedData(t *testing.T) {
	dir := fixture(t, "sevenzip")
	flipBytes(t, filepath.Join(dir, "split.7z.002"), 700, 16)
	dest := filepath.Join(t.TempDir(), "out")
	_, err := extract(t, filepath.Join(dir, "split.7z.001"), Options{Dest: dest})
	wantKind(t, err, KindCorrupt)
	wantUntouched(t, dest)
}

func TestSevenZipTruncatedFile(t *testing.T) {
	dir := fixture(t, "sevenzip")
	if err := os.Truncate(filepath.Join(dir, "plain.7z"), 3000); err != nil {
		t.Fatal(err)
	}
	_, err := extract(t, filepath.Join(dir, "plain.7z"), Options{})
	wantKind(t, err, KindCorrupt)
}
