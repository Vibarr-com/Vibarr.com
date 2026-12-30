package worker

import (
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestPickGPUSlotFromInventoryRoutesAV1ToCapableGPU(t *testing.T) {
	inv := media.GPUInventoryResponse{
		GPUs: []media.GPUDevice{
			{
				ID:        "cuda:0",
				Index:     0,
				Name:      "NVIDIA GeForce RTX 3080",
				Backend:   media.HWNVENC,
				Available: true,
				Formats:   media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "unavailable"},
			},
			{
				ID:        "cuda:1",
				Index:     1,
				Name:      "NVIDIA GeForce RTX 4090",
				Backend:   media.HWNVENC,
				Available: true,
				Formats:   media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "hardware"},
			},
		},
		Policies: []media.GPUWorkerPolicy{
			{DeviceID: "cuda:0", Enabled: true, MaxWorkers: 2},
			{DeviceID: "cuda:1", Enabled: true, MaxWorkers: 1},
		},
	}

	// AV1 must skip cuda:0 (RTX 3080) and land on cuda:1 (RTX 4090)
	slot, ok, eligible := pickGPUSlotFromInventory(inv, map[string]int{}, media.HWAuto, "av1")
	if !ok || !eligible || slot.ID != "cuda:1" {
		t.Fatalf("expected AV1 to pick cuda:1, got slot=%+v ok=%v eligible=%v", slot, ok, eligible)
	}

	// When cuda:1 is busy, AV1 must report eligible=true, ok=false (defer) rather than falling onto cuda:0
	slot, ok, eligible = pickGPUSlotFromInventory(inv, map[string]int{"cuda:1": 1}, media.HWAuto, "av1")
	if ok || !eligible {
		t.Fatalf("expected busy cuda:1 to defer AV1 (ok=false, eligible=true), got slot=%+v ok=%v eligible=%v", slot, ok, eligible)
	}

	// HEVC can still pick cuda:0 immediately
	slot, ok, eligible = pickGPUSlotFromInventory(inv, map[string]int{"cuda:1": 1}, media.HWAuto, "hevc")
	if !ok || !eligible || slot.ID != "cuda:0" {
		t.Fatalf("expected HEVC to pick idle cuda:0, got slot=%+v ok=%v eligible=%v", slot, ok, eligible)
	}
}

func TestPickGPUSlotFromInventoryAppleSiliconAV1FallsBackToCPU(t *testing.T) {
	inv := media.GPUInventoryResponse{
		GPUs: []media.GPUDevice{
			{
				ID:        "videotoolbox:0",
				Backend:   media.HWVideoToolbox,
				Available: true,
				Formats:   media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "unavailable"},
			},
			{
				ID:        "cpu:0",
				Backend:   media.HWSoftware,
				Available: true,
				Formats:   media.FormatSupport{H264: "software", HEVC: "software", AV1: "software"},
			},
		},
		Policies: []media.GPUWorkerPolicy{
			{DeviceID: "videotoolbox:0", Enabled: true, MaxWorkers: 2},
			{DeviceID: "cpu:0", Enabled: true, MaxWorkers: 1},
		},
	}

	// Auto AV1 on Apple Silicon must skip videotoolbox:0 and select cpu:0 (libsvtav1)
	slot, ok, eligible := pickGPUSlotFromInventory(inv, map[string]int{}, media.HWAuto, "av1")
	if !ok || !eligible || slot.ID != "cpu:0" {
		t.Fatalf("expected Apple Silicon AV1 auto to select cpu:0, got slot=%+v ok=%v eligible=%v", slot, ok, eligible)
	}

	// If cpu:0 is disabled, no enabled device supports AV1: must report eligible=false so worker does not infinite-defer
	inv.Policies[1].Enabled = false
	slot, ok, eligible = pickGPUSlotFromInventory(inv, map[string]int{}, media.HWAuto, "av1")
	if ok || eligible {
		t.Fatalf("expected no eligible AV1 slot when cpu:0 disabled, got slot=%+v ok=%v eligible=%v", slot, ok, eligible)
	}
}
