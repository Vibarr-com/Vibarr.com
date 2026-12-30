package importer

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestLanguageNamedSubtitlesNextToASingleVideoAreCarried(t *testing.T) {
	root := t.TempDir()
	media := filepath.Join(root, "media")
	rel := filepath.Join(root, "staging", "Night.of.the.Living.Dead.1968.1080p.BluRay-GRP")
	_ = os.MkdirAll(rel, 0o755)
	video := filepath.Join(rel, "Night.of.the.Living.Dead.1968.1080p.BluRay-GRP.mkv")
	_ = os.WriteFile(video, []byte("video"), 0o644)
	for _, n := range []string{"English.srt", "Spanish.Forced.srt", "eng.sdh.srt", "readme.srt"} {
		_ = os.WriteFile(filepath.Join(rel, n), []byte("1"), 0o644)
	}
	dst := filepath.Join(media, "Movies", "Night of the Living Dead (1968)", "Night of the Living Dead (1968).mkv")
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	_ = os.WriteFile(dst, []byte("video"), 0o644)

	n := importSidecarSubtitles(context.Background(), media, video, dst, false)
	var got []string
	ents, _ := os.ReadDir(filepath.Dir(dst))
	for _, e := range ents {
		got = append(got, e.Name())
	}
	sort.Strings(got)
	want := []string{
		"Night of the Living Dead (1968).en.sdh.srt",
		"Night of the Living Dead (1968).en.srt",
		"Night of the Living Dead (1968).es.forced.srt",
		"Night of the Living Dead (1968).mkv",
	}
	if n != 3 || len(got) != len(want) {
		t.Fatalf("imported %d, folder holds %v, want %v", n, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("folder holds %v, want %v", got, want)
		}
	}
}

func TestLanguageNamedSubtitlesAreNotSpreadOverASeasonPack(t *testing.T) {
	root := t.TempDir()
	media := filepath.Join(root, "media")
	pack := filepath.Join(root, "staging", "Show.S01.1080p.WEB-DL-GRP")
	_ = os.MkdirAll(pack, 0o755)
	video := filepath.Join(pack, "Show.S01E01.1080p.WEB-DL-GRP.mkv")
	_ = os.WriteFile(video, []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(pack, "Show.S01E02.1080p.WEB-DL-GRP.mkv"), []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(pack, "English.srt"), []byte("1"), 0o644)
	dst := filepath.Join(media, "TV", "Show", "Season 01", "Show - S01E01.mkv")
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	if n := importSidecarSubtitles(context.Background(), media, video, dst, false); n != 0 {
		t.Fatalf("a bare English.srt in a pack cannot be told apart per episode, imported %d", n)
	}
}
