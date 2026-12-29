//go:build !windows

package media

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunKeepsVibarrSettingsOutOfTheEncoderEnvironment(t *testing.T) {
	t.Setenv("VIBARR_MASTER_KEY", "not-for-child-processes")
	t.Setenv("VIBARR_MASTER_PASSPHRASE", "also-not-for-children")
	t.Setenv("LIBVA_DRIVER_NAME", "iHD")

	dir := t.TempDir()
	fake := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nenv > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(dir, "env.txt")
	if _, err := (Runner{FFmpeg: fake}).Run(context.Background(), []string{dump}, 0, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "VIBARR_") || strings.Contains(got, "not-for-child-processes") || strings.Contains(got, "also-not-for-children") {
		t.Errorf("the encoder was started with Vibarr's own settings in its environment")
	}
	for _, want := range []string{"PATH=", "LIBVA_DRIVER_NAME=iHD", "CUDA_DEVICE_ORDER=PCI_BUS_ID", "LC_NUMERIC=C"} {
		if !strings.Contains(got, want) {
			t.Errorf("encoder environment lost %q", want)
		}
	}
}

func TestProbeKeepsVibarrSettingsOutOfTheProbeEnvironment(t *testing.T) {
	t.Setenv("VIBARR_MASTER_KEY", "not-for-child-processes")

	dir := t.TempDir()
	dump := filepath.Join(dir, "env.txt")
	fake := filepath.Join(dir, "ffprobe")
	script := "#!/bin/sh\nenv > '" + dump + "'\necho '{\"format\":{\"format_name\":\"matroska,webm\",\"duration\":\"1.0\"},\"streams\":[]}'\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "a.mkv")
	if err := os.WriteFile(video, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runHardenedFFprobe(context.Background(), fake, video, ""); err != nil {
		t.Fatalf("probe: %v", err)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "VIBARR_") || strings.Contains(got, "not-for-child-processes") {
		t.Errorf("ffprobe was started with Vibarr's own settings in its environment")
	}
	for _, want := range []string{"PATH=", "LC_NUMERIC=C"} {
		if !strings.Contains(got, want) {
			t.Errorf("ffprobe environment lost %q", want)
		}
	}
}
