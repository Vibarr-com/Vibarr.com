package media

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCustomPresetsCRUDAndRuleFallback(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	saved, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{
		Name:          "4K Archival HEVC Q20",
		Description:   "Keep 4K HDR10 with Q20 and AAC 5.1",
		Container:     "mkv",
		VideoCodec:    "hevc",
		MaxHeight:     2160,
		Quality:       20,
		SpeedPreset:   "slow",
		BitDepth:      10,
		AudioAction:   "aac_51",
		AudioBitrateK: 448,
		SubtitleMode:  "english_only",
	})
	if err != nil {
		t.Fatalf("SaveCustomPreset: %v", err)
	}
	if saved.ID != "custom-4k-archival-hevc-q20" || saved.Builtin {
		t.Fatalf("unexpected saved preset: %+v", saved)
	}

	got, ok := ResolvePreset(ctx, dbm, saved.ID)
	if !ok || got.Quality != 20 || got.SpeedPreset != "slow" || got.MaxHeight != 2160 || got.SubtitleMode != "english_only" {
		t.Fatalf("ResolvePreset mismatch: ok=%v got=%+v", ok, got)
	}

	// Point ConvertRules at the custom preset, then delete custom preset -> rule safely reverts.
	rule, err := SaveConvertRules(ctx, dbm, ConvertRules{
		Enabled:           true,
		TargetPreset:      saved.ID,
		MinSizeGB:         8,
		SkipAlreadyTarget: true,
		ProtectHDR:        true,
	})
	if err != nil || rule.TargetPreset != saved.ID {
		t.Fatalf("SaveConvertRules with custom preset failed: rule=%+v err=%v", rule, err)
	}

	if err := DeleteCustomPreset(ctx, dbm, "1080p-hevc-direct"); err != ErrPresetBuiltin {
		t.Fatalf("expected ErrPresetBuiltin deleting builtin, got %v", err)
	}
	if err := DeleteCustomPreset(ctx, dbm, saved.ID); err != nil {
		t.Fatalf("DeleteCustomPreset: %v", err)
	}
	reverted := LoadConvertRules(ctx, dbm)
	if reverted.TargetPreset != "1080p-hevc-direct" {
		t.Fatalf("expected ConvertRules to revert to 1080p-hevc-direct, got %q", reverted.TargetPreset)
	}
}

func TestBuildFFmpegArgsCustomQualitySpeedAndSampleClip(t *testing.T) {
	custom := OptimizerPreset{
		ID:            "custom-compact-720",
		Name:          "Compact 720p HEVC",
		Container:     "mp4",
		VideoCodec:    "hevc",
		MaxHeight:     720,
		Quality:       28,
		SpeedPreset:   "slow",
		BitDepth:      10,
		AudioAction:   "aac_stereo",
		AudioBitrateK: 160,
		SubtitleMode:  "drop",
	}
	src := InspectResult{
		DurationSeconds: 7200,
		Video: []VideoStream{{
			Index: 0, Codec: "h264", Width: 3840, Height: 2160, BitDepth: 10,
			HDR: "HDR10", ColorPrimaries: "bt2020", ColorTransfer: "smpte2084", ColorSpace: "bt2020nc",
		}},
		Audio:     []AudioStream{{Index: 1, Codec: "truehd", Channels: 6, Language: "eng"}},
		Subtitles: []SubtitleStream{{Index: 2, Codec: "subrip", Language: "eng"}},
	}

	// 1. NVENC custom Q28 + slow (p7) + 720p downscale + drop subs + 30s sample clip starting at 15% (capped at 300s)
	args, plan, err := BuildFFmpegArgs(custom, HWSelection{Family: HWNVENC, DeviceIndex: 0}, "/media/movie.mkv", "/media/.tmp.mp4", TranscodeOptions{
		Source:            src,
		SampleDurationSec: 30,
	})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs NVENC custom: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-ss 300.00",
		"-t 30.00",
		"scale=-2:720:flags=lanczos",
		"-c:v hevc_nvenc",
		"-preset p7",
		"-cq 28",
		"-b:a:0 160k",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in ffmpeg args, got: %s", want, joined)
		}
	}
	if strings.Contains(joined, "-map 0:2") {
		t.Fatalf("subtitle_mode=drop must not map subtitle stream 0:2, got: %s", joined)
	}
	if plan.SampleStartSec != 300 || plan.SampleDurationSec != 30 {
		t.Fatalf("unexpected sample timing in plan: %+v", plan)
	}

	// 2. VideoToolbox uses -q:v mapped from CRF instead of fixed bitrate when Quality > 0
	vtArgs, _, err := BuildFFmpegArgs(custom, HWSelection{Family: HWVideoToolbox}, "/media/movie.mkv", "/media/.tmp.mp4", TranscodeOptions{
		Source: src,
	})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs VideoToolbox custom: %v", err)
	}
	vtJoined := strings.Join(vtArgs, " ")
	if !strings.Contains(vtJoined, "-q:v 58") {
		t.Fatalf("expected VideoToolbox -q:v 58 for CRF 28, got: %s", vtJoined)
	}
}
