package media_test

import (
	"path/filepath"
	"strconv"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func mappedStreams(t *testing.T, presetID string, src media.InspectResult, audio, subs []int) map[string]bool {
	t.Helper()
	preset, ok := media.FindPreset(presetID)
	if !ok {
		t.Fatalf("no preset %q", presetID)
	}
	dir := t.TempDir()
	args, _, err := media.BuildFFmpegArgs(preset, media.HWSelection{Family: media.HWSoftware},
		filepath.Join(dir, "in.mkv"), filepath.Join(dir, ".tmp.mkv"),
		media.TranscodeOptions{Source: src, AudioIndexes: audio, SubtitleIndexes: subs})
	if err != nil {
		t.Fatalf("%s audio %v subtitles %v: %v", presetID, audio, subs, err)
	}
	got := map[string]bool{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-map" {
			got[args[i+1]] = true
		}
	}
	return got
}

func TestNamedTracksBeatTheEnglishOnlyProfile(t *testing.T) {
	src := sampleInspect("", 0, 1080)
	if got := mappedStreams(t, "strip-non-english", src, nil, nil); got["0:2"] {
		t.Fatal("without a list the profile should drop the Japanese track")
	}
	if got := mappedStreams(t, "strip-non-english", src, []int{1, 2}, nil); !got["0:1"] || !got["0:2"] {
		t.Fatalf("a named track was dropped: %v", got)
	}
}

// Films with subtitles in many languages carry more than 32 tracks.
func TestEveryTrackOfAManyLanguageFileCanBeNamed(t *testing.T) {
	src := sampleInspect("", 0, 1080)
	src.Audio, src.Subtitles = nil, nil
	var audio, subs []int
	for i := 1; i <= 40; i++ {
		src.Audio = append(src.Audio, media.AudioStream{Index: i, Codec: "aac", Channels: 2, Language: "jpn"})
		src.Subtitles = append(src.Subtitles, media.SubtitleStream{Index: 100 + i, Codec: "subrip", Language: "jpn"})
		audio, subs = append(audio, i), append(subs, 100+i)
	}
	got := mappedStreams(t, "strip-non-english", src, audio, subs)
	for _, idx := range append(audio, subs...) {
		if !got["0:"+strconv.Itoa(idx)] {
			t.Errorf("track %d is missing", idx)
		}
	}
}
