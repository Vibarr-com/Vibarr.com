package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSubtitleTagIgnoresTitleLanguageWordsAndMatchesObfuscatedUsenet(t *testing.T) {
	// 1. Title words like "It", "No", "French", "Hi" must never hijack subtitle language tags.
	tagCases := map[string]string{
		"It.Always.Sunny.S01E01.1080p.WEB-DL.en":                  "en",
		"No.Ordinary.Family.S01E01.en.forced":                     "en.forced",
		"The.French.Connection.1971.1080p.BluRay.x264-GRP.en.sdh": "en.sdh",
		"Hi.Bye.Mama.S01E01.1080p.WEB-DL.eng":                     "en",
		"Portuguese_Brazil":                                       "pt-BR",
		"2_English":                                               "en",
		"3_Eng_Forced":                                            "en.forced",
	}
	for raw, want := range tagCases {
		got := normalizeSubtitleTag(subtitleSuffixFromFullStem(raw))
		if got != want {
			t.Errorf("subtitle tag(%q) = %q, want %q", raw, got, want)
		}
	}

	// 2. Obfuscated Usenet episode video recovers S01E02 from parent folder and imports both
	// nested Subs/<ReleaseFolder>/2_English.srt and sibling Severance.S01E02.es.forced.srt!
	root := t.TempDir()
	srcDir := filepath.Join(root, "staging", "Severance.S01E02.1080p.WEB-DL")
	subDir := filepath.Join(srcDir, "Subs", "Severance.S01E02.1080p.WEB-DL")
	mediaDir := filepath.Join(root, "media")
	dstDir := filepath.Join(mediaDir, "TV", "Severance", "Season 01")
	_ = os.MkdirAll(subDir, 0o755)
	_ = os.MkdirAll(dstDir, 0o755)

	obfVid := filepath.Join(srcDir, "9f8e7d6c5b4a3210fedcba9876543210.mkv")
	_ = os.WriteFile(obfVid, []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(subDir, "2_English.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "Severance.S01E02.es.forced.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHola\n"), 0o644)

	dstAbs := filepath.Join(dstDir, "Severance - S01E02.mkv")
	n := importSidecarSubtitles(context.Background(), mediaDir, obfVid, dstAbs, false)
	if n != 2 {
		t.Fatalf("expected 2 subtitles imported for obfuscated Usenet episode, got %d", n)
	}
	for _, wantFile := range []string{"Severance - S01E02.en.srt", "Severance - S01E02.es.forced.srt"} {
		if _, err := os.Stat(filepath.Join(dstDir, wantFile)); err != nil {
			t.Fatalf("expected subtitle %s to exist: %v", wantFile, err)
		}
	}

	// 3. Movie in Subs/ with title containing "French" must import as .en.sdh.srt, not .fr.sdh.srt.
	movSrc := filepath.Join(root, "staging", "The.French.Connection.1971.1080p.BluRay")
	movSub := filepath.Join(movSrc, "Subs")
	movDstDir := filepath.Join(mediaDir, "Movies", "The French Connection (1971)")
	_ = os.MkdirAll(movSub, 0o755)
	_ = os.MkdirAll(movDstDir, 0o755)
	movVid := filepath.Join(movSrc, "The.French.Connection.1971.1080p.BluRay.mkv")
	_ = os.WriteFile(movVid, []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(movSub, "The.French.Connection.1971.1080p.BluRay.x264-GRP.en.sdh.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644)

	movDst := filepath.Join(movDstDir, "The French Connection (1971).mkv")
	if got := importSidecarSubtitles(context.Background(), mediaDir, movVid, movDst, false); got != 1 {
		t.Fatalf("expected 1 movie subtitle imported, got %d", got)
	}
	if _, err := os.Stat(filepath.Join(movDstDir, "The French Connection (1971).en.sdh.srt")); err != nil {
		t.Fatalf("expected .en.sdh.srt (not .fr.sdh.srt): %v", err)
	}
}
