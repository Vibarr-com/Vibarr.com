package media

import (
	"context"
	"testing"
)

func TestParseNvidiaSMIMultiGPU(t *testing.T) {
	sample := `0, NVIDIA GeForce RTX 4090, 24564, 560.35.03
1, NVIDIA RTX 4000 Ada Generation, 20475, 560.35.03
`
	gpus := parseNvidiaSMIOutput(sample, []string{"hevc_nvenc", "h264_nvenc", "libx265"})
	if len(gpus) != 2 {
		t.Fatalf("expected 2 NVIDIA GPUs, got %d", len(gpus))
	}
	if gpus[0].ID != "cuda:0" || gpus[0].MemoryMB != 24564 || !gpus[0].Available {
		t.Fatalf("unexpected GPU 0: %+v", gpus[0])
	}
	if gpus[1].ID != "cuda:1" || gpus[1].Index != 1 || gpus[1].Backend != HWNVENC {
		t.Fatalf("unexpected GPU 1: %+v", gpus[1])
	}
	if len(gpus[0].Encoders) != 2 {
		t.Fatalf("expected 2 nvenc encoders, got %v", gpus[0].Encoders)
	}

	// Mixed multi-GPU host: RTX 3080 (Ampere, no AV1 encode) + RTX 4090 (Ada, has AV1 encode).
	mixed := `0, NVIDIA GeForce RTX 3080, 10240, 560.35.03
1, NVIDIA GeForce RTX 4090, 24564, 560.35.03
`
	mgpus := parseNvidiaSMIOutput(mixed, []string{"av1_nvenc", "hevc_nvenc", "h264_nvenc"})
	if len(mgpus) != 2 {
		t.Fatalf("expected 2 mixed GPUs, got %d", len(mgpus))
	}
	if mgpus[0].Formats.AV1 != "unavailable" || mgpus[0].Formats.HEVC != "hardware" {
		t.Fatalf("RTX 3080 should NOT advertise hardware AV1, got %+v", mgpus[0].Formats)
	}
	if mgpus[1].Formats.AV1 != "hardware" || mgpus[1].Formats.HEVC != "hardware" {
		t.Fatalf("RTX 4090 SHOULD advertise hardware AV1 + HEVC, got %+v", mgpus[1].Formats)
	}
}

func TestDetectGPUsAlwaysReturnsAtLeastCPU(t *testing.T) {
	// An empty PATH keeps the probe from running real hardware-encoder smoke tests on the test host.
	t.Setenv("PATH", t.TempDir())
	gpus := DetectGPUs(context.Background())
	if len(gpus) == 0 {
		t.Fatal("expected at least CPU fallback entry from DetectGPUs")
	}
	foundCPU := false
	for _, g := range gpus {
		if g.ID == "cpu:0" {
			foundCPU = true
		}
	}
	if !foundCPU {
		t.Fatalf("expected cpu:0 fallback in %+v", gpus)
	}
}
