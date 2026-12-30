package worker

import (
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestStreamCopyDoesNotReserveGPUSlot(t *testing.T) {
	inv := media.GPUInventoryResponse{
		GPUs: []media.GPUDevice{
			{
				ID:        "cuda:0",
				Index:     0,
				Name:      "NVIDIA GeForce RTX 5090",
				Backend:   media.HWNVENC,
				Encoders:  []string{"av1_nvenc", "hevc_nvenc", "h264_nvenc"},
				Formats:   media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "hardware"},
				Available: true,
			},
		},
		Policies: []media.GPUWorkerPolicy{
			{DeviceID: "cuda:0", Enabled: true, MaxWorkers: 1},
		},
	}

	// Free GPU: videoCodec="copy" must NOT claim cuda:0.
	if g, got, eligible := pickGPUSlotFromInventory(inv, map[string]int{}, media.HWAuto, "copy"); got || eligible || g.ID != "" {
		t.Fatalf("expected stream-copy to skip GPU slot reservation, got device=%q got=%v eligible=%v", g.ID, got, eligible)
	}

	// Busy GPU: videoCodec="copy" must NOT look like all-GPU-slots-busy (eligible must be false so it never defers).
	if g, got, eligible := pickGPUSlotFromInventory(inv, map[string]int{"cuda:0": 1}, media.HWAuto, "copy"); got || eligible || g.ID != "" {
		t.Fatalf("expected stream-copy not to defer behind busy GPU, got device=%q got=%v eligible=%v", g.ID, got, eligible)
	}

	// Sanity check: real AV1 encode still claims cuda:0 when free and reports eligible when busy.
	if g, got, eligible := pickGPUSlotFromInventory(inv, map[string]int{}, media.HWAuto, "av1"); !got || !eligible || g.ID != "cuda:0" {
		t.Fatalf("expected AV1 encode to claim cuda:0, got device=%q got=%v eligible=%v", g.ID, got, eligible)
	}
	if _, got, eligible := pickGPUSlotFromInventory(inv, map[string]int{"cuda:0": 1}, media.HWAuto, "av1"); got || !eligible {
		t.Fatalf("expected AV1 encode to see cuda:0 as busy/eligible, got got=%v eligible=%v", got, eligible)
	}
}
