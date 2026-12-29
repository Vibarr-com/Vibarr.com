package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNvidiaAV1EncodeModelMatrix(t *testing.T) {
	cases := map[string]bool{
		"NVIDIA GeForce RTX 4090":            true,
		"NVIDIA GeForce RTX 4060 Laptop GPU": true,
		"NVIDIA GeForce RTX 5090":            true,
		"NVIDIA RTX 4000 Ada Generation":     true,
		"NVIDIA RTX 6000 Ada Generation":     true,
		"NVIDIA RTX PRO 6000 Blackwell":      true,
		"NVIDIA L4":                          true,
		"NVIDIA L40S":                        true,
		"NVIDIA B200":                        true,
		"NVIDIA GeForce RTX 3080":            false,
		"NVIDIA GeForce RTX 2080 Ti":         false,
		"NVIDIA RTX A4000":                   false,
		"NVIDIA RTX A6000":                   false,
		"Quadro RTX 4000":                    false, // Turing: shares the "RTX 40" prefix but has no AV1 NVENC
		"Quadro RTX 5000":                    false,
		"Quadro RTX 6000":                    false,
		"NVIDIA Tesla T4":                    false,
		"NVIDIA GeForce GTX 1650":            false,
	}
	for name, want := range cases {
		if got := nvidiaModelSupportsAV1Encode(name); got != want {
			t.Errorf("nvidiaModelSupportsAV1Encode(%q) = %v, want %v", name, got, want)
		}
	}

	gpus := parseNvidiaSMIOutput("0, Quadro RTX 5000, 16384, 550.54\n", []string{"av1_nvenc", "hevc_nvenc", "h264_nvenc"})
	if len(gpus) != 1 || gpus[0].Formats.AV1 != "unavailable" || gpus[0].Formats.HEVC != "hardware" {
		t.Fatalf("Quadro RTX 5000 must not advertise hardware AV1: %+v", gpus)
	}
}

func TestPickVAAPIRenderNodeSkipsNvidia(t *testing.T) {
	sys := t.TempDir()
	writeVendor := func(node, vendor string) {
		dir := filepath.Join(sys, node, "device")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "vendor"), []byte(vendor+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeVendor("renderD128", "0x10de") // NVIDIA (no VAAPI encode)
	writeVendor("renderD129", "0x8086") // Intel iGPU

	nodes := []string{"/dev/dri/renderD128", "/dev/dri/renderD129"}
	if got := pickVAAPIRenderNode(sys, nodes); got != "/dev/dri/renderD129" {
		t.Fatalf("expected Intel renderD129, got %s", got)
	}
	// Unknown vendor (sysfs unreadable) is still a usable candidate.
	if got := pickVAAPIRenderNode(sys, []string{"/dev/dri/renderD130"}); got != "/dev/dri/renderD130" {
		t.Fatalf("expected renderD130, got %s", got)
	}
	// No nodes or only NVIDIA: fall back to the conventional default.
	if got := pickVAAPIRenderNode(sys, nil); got != "/dev/dri/renderD128" {
		t.Fatalf("expected default renderD128, got %s", got)
	}
	if got := pickVAAPIRenderNode(sys, nodes[:1]); got != "/dev/dri/renderD128" {
		t.Fatalf("expected default when only NVIDIA nodes exist, got %s", got)
	}
}
