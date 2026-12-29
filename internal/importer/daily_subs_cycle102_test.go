package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestImportSidecarSubtitlesDailyNestedSubDirsDoNotCrossMatch(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "stage", "The.Daily.Show.2026.12.11.1080p.WEB-DL")
	mediaRoot := filepath.Join(dir, "media")
	if err := os.MkdirAll(filepath.Join(stageDir, "Subs", "The.Daily.Show.2026.12.10"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stageDir, "Subs", "The.Daily.Show.2026.12.11"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaRoot, "TV", "The Daily Show", "Season 01"), 0o755); err != nil {
		t.Fatal(err)
	}

	vidPath := filepath.Join(stageDir, "The.Daily.Show.2026.12.11.1080p.WEB-DL.mkv")
	if err := os.WriteFile(vidPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	wrongSub := filepath.Join(stageDir, "Subs", "The.Daily.Show.2026.12.10", "2_English.srt")
	rightSub := filepath.Join(stageDir, "Subs", "The.Daily.Show.2026.12.11", "3_Spanish.srt")
	if err := os.WriteFile(wrongSub, []byte("WRONG_DAY"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rightSub, []byte("RIGHT_DAY"), 0o644); err != nil {
		t.Fatal(err)
	}

	dstAbs := filepath.Join(mediaRoot, "TV", "The Daily Show", "Season 01", "The Daily Show - S01E11.mkv")
	n := importSidecarSubtitles(context.Background(), mediaRoot, vidPath, dstAbs, false)
	if n != 1 {
		t.Fatalf("expected exactly 1 matching daily subtitle imported, got %d", n)
	}
	importedES := filepath.Join(mediaRoot, "TV", "The Daily Show", "Season 01", "The Daily Show - S01E11.es.srt")
	b, err := os.ReadFile(importedES)
	if err != nil || string(b) != "RIGHT_DAY" {
		t.Fatalf("expected 2026-12-11 Spanish subtitle imported, got %q err=%v", string(b), err)
	}
	importedEN := filepath.Join(mediaRoot, "TV", "The Daily Show", "Season 01", "The Daily Show - S01E11.en.srt")
	if _, err := os.Stat(importedEN); !os.IsNotExist(err) {
		t.Fatalf("wrong day's subtitle (2026-12-10) must NOT be imported into 2026-12-11")
	}
}
