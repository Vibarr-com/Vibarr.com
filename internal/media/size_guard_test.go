package media_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestSpaceSavingPresetsGuardTheOriginalByDefault(t *testing.T) {
	want := map[string]string{
		"1080p-hevc-direct": media.SizeGuardKeepSmaller,
		"1080p-av1-compact": media.SizeGuardKeepSmaller,
		"1080p-h264-compat": media.SizeGuardOff,
		"audio-aac-remux":   media.SizeGuardOff,
		"strip-non-english": media.SizeGuardOff,
	}
	for _, p := range media.BuiltinOptimizerPresets() {
		if p.SizeGuard != want[p.ID] {
			t.Errorf("built-in %s: size guard %q, want %q", p.ID, p.SizeGuard, want[p.ID])
		}
	}
	for codec, guard := range map[string]string{"hevc": media.SizeGuardKeepSmaller, "av1": media.SizeGuardKeepSmaller, "h264": media.SizeGuardOff, "copy": media.SizeGuardOff} {
		p, err := media.ValidatePreset(media.OptimizerPreset{Name: "Mine", VideoCodec: codec})
		if err != nil {
			t.Fatal(err)
		}
		if p.SizeGuard != guard {
			t.Errorf("custom %s profile without a choice: size guard %q, want %q", codec, p.SizeGuard, guard)
		}
	}
	off, err := media.ValidatePreset(media.OptimizerPreset{Name: "Mine", VideoCodec: "hevc", SizeGuard: "off"})
	if err != nil || off.SizeGuard != media.SizeGuardOff {
		t.Fatalf("an explicit choice must be kept: %+v err=%v", off, err)
	}
	if _, err := media.ValidatePreset(media.OptimizerPreset{Name: "Mine", VideoCodec: "hevc", SizeGuard: "sometimes"}); err == nil {
		t.Fatal("an unknown size_guard value must be rejected")
	}
}

func TestDryRunPlanSaysWhenTheOriginalIsKept(t *testing.T) {
	dir := t.TempDir()
	build := func(id string) media.Plan {
		p, _ := media.FindPreset(id)
		_, plan, err := media.BuildFFmpegArgs(p, media.HWSelection{Family: media.HWSoftware}, filepath.Join(dir, "in.mkv"), filepath.Join(dir, ".out.tmp"), media.TranscodeOptions{Source: sdrSource()})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	guarded := build("1080p-hevc-direct")
	if !guarded.KeepsOriginalIfNotSmaller || !strings.Contains(strings.Join(guarded.Warnings, "\n"), "original is kept") {
		t.Fatalf("the plan for a space-saving preset must say the original is kept when nothing is saved: %+v", guarded)
	}
	compat := build("1080p-h264-compat")
	if compat.KeepsOriginalIfNotSmaller || strings.Contains(strings.Join(compat.Warnings, "\n"), "original is kept") {
		t.Fatalf("a compatibility preset is not size-guarded: %+v", compat)
	}
}

func TestReplaceConflictIsFoundBeforeEncoding(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(src, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := media.ReplaceConflict(src, ".mkv"); err != nil {
		t.Fatalf("same-container replace has no conflict: %v", err)
	}
	if err := media.ReplaceConflict(src, ".mp4"); err != nil {
		t.Fatalf("no Movie.mp4 yet, so no conflict: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Movie.mp4"), []byte("another version"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := media.ReplaceConflict(src, ".mp4")
	if err == nil || !strings.Contains(err.Error(), `"Movie.mp4" already exists`) {
		t.Fatalf("an existing Movie.mp4 must be reported by name, got %v", err)
	}
	_ = os.Remove(filepath.Join(dir, "Movie.mp4"))
	if err := os.WriteFile(src+media.BackupSuffix, []byte("older original"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = media.ReplaceConflict(src, ".mkv")
	if err == nil || !strings.Contains(err.Error(), "Movie.mkv.vibarr.bak") {
		t.Fatalf("a leftover backup must be reported by name, got %v", err)
	}
}
