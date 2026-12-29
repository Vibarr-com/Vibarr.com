package media

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func testGPU(id string, mem int, hevc bool) GPUDevice {
	f := FormatSupport{H264: "hardware", HEVC: "unavailable", AV1: "unavailable"}
	enc := []string{"h264_nvenc"}
	if hevc {
		f.HEVC = "hardware"
		enc = append(enc, "hevc_nvenc")
	}
	return GPUDevice{ID: id, Name: id, Vendor: "nvidia", Backend: HWNVENC, MemoryMB: mem, Encoders: enc, Formats: f, Available: true}
}

func testCPU() GPUDevice {
	return GPUDevice{ID: "cpu:0", Name: "CPU", Vendor: "cpu", Backend: HWSoftware, Encoders: []string{"libx264"},
		Formats: FormatSupport{H264: "software", HEVC: "unavailable", AV1: "unavailable"}, Available: true}
}

func testPolicy() LiveTranscodePolicy {
	p := DefaultLiveTranscodePolicy()
	p.MaxConcurrent = 32
	return p
}

func TestGPUBalancerWeightedEightyTwenty(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 24000, true), testGPU("cuda:1", 8000, true), testCPU()}
	p := testPolicy()
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 80, MaxStreams: 16},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 20, MaxStreams: 16},
	}
	b := NewLiveGPUBalancer()
	counts := map[string]int{}
	for i := 0; i < 100; i++ {
		w, release, err := b.Acquire(p, inv, "h264")
		if err != nil {
			t.Fatal(err)
		}
		if w.IsCPU {
			t.Fatal("weighted pick must not fall back to the CPU while GPUs are free")
		}
		counts[w.Device.ID]++
		release()
	}
	if counts["cuda:0"] != 80 || counts["cuda:1"] != 20 {
		t.Fatalf("want an 80/20 split, got %v", counts)
	}

	// Held streams follow the same shares: 10 concurrent streams split 8/2.
	b2 := NewLiveGPUBalancer()
	var releases []func()
	for i := 0; i < 10; i++ {
		_, rel, err := b2.Acquire(p, inv, "h264")
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, rel)
	}
	snap := b2.Snapshot()
	if snap.Active["cuda:0"] != 8 || snap.Active["cuda:1"] != 2 || snap.TotalActive != 10 {
		t.Fatalf("want 8/2 active streams, got %+v", snap)
	}
	for _, r := range releases {
		r()
		r() // a second call must not free another slot
	}
	if s := b2.Snapshot(); s.TotalActive != 0 || len(s.Active) != 0 {
		t.Fatalf("all slots should be free, got %+v", s)
	}
}

func TestGPUBalancerWeightedRenormalisesWhenOneGPUIsFull(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 24000, true), testGPU("cuda:1", 8000, true), testGPU("cuda:2", 8000, true)}
	p := testPolicy()
	p.AllowCPUFallback = false
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 60, MaxStreams: 1},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 30, MaxStreams: 16},
		{DeviceID: "cuda:2", Enabled: true, WeightPct: 10, MaxStreams: 16},
	}
	b := NewLiveGPUBalancer()
	w, _, err := b.Acquire(p, inv, "h264")
	if err != nil || w.Device.ID != "cuda:0" {
		t.Fatalf("first stream should go to the heaviest GPU, got %s err=%v", w.Device.ID, err)
	}
	counts := map[string]int{}
	for i := 0; i < 40; i++ {
		w, rel, err := b.Acquire(p, inv, "h264")
		if err != nil {
			t.Fatal(err)
		}
		counts[w.Device.ID]++
		rel()
	}
	if counts["cuda:0"] != 0 || counts["cuda:1"] != 30 || counts["cuda:2"] != 10 {
		t.Fatalf("with cuda:0 full the 30/10 weights must split 75/25, got %v", counts)
	}
}

func TestGPUBalancerSelectedModeSkipsDisabledGPU(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 24000, true), testGPU("cuda:1", 8000, true)}
	p := testPolicy()
	p.HWMode = LiveHWSelected
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: false, WeightPct: 80, MaxStreams: 4},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 20, MaxStreams: 4},
	}
	b := NewLiveGPUBalancer()
	for i := 0; i < 5; i++ {
		w, rel, err := b.Acquire(p, inv, "h264")
		if err != nil {
			t.Fatal(err)
		}
		if w.Device.ID != "cuda:1" {
			t.Fatalf("disabled GPU was used: %s", w.Device.ID)
		}
		rel()
	}
}

func TestGPUBalancerPrimaryOverflowSpill(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 8000, true), testGPU("cuda:1", 24000, true), testGPU("cuda:2", 16000, true), testCPU()}
	p := testPolicy()
	p.BalanceStrategy = BalancePrimaryOverflow
	p.PrimaryGPUID = "cuda:1"
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 50, MaxStreams: 1},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 10, MaxStreams: 2},
		{DeviceID: "cuda:2", Enabled: true, WeightPct: 50, MaxStreams: 1},
	}
	b := NewLiveGPUBalancer()
	want := []string{"cuda:1", "cuda:1", "cuda:2", "cuda:0", "cpu:0"}
	var rels []func()
	for i, id := range want {
		w, rel, err := b.Acquire(p, inv, "h264")
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		if w.Device.ID != id {
			t.Fatalf("stream %d went to %s, want %s (equal weights tie-break on memory)", i, w.Device.ID, id)
		}
		rels = append(rels, rel)
	}
	rels[0]()
	w, _, err := b.Acquire(p, inv, "h264")
	if err != nil || w.Device.ID != "cuda:1" {
		t.Fatalf("a freed primary slot must be used again first, got %s err=%v", w.Device.ID, err)
	}
}

func TestGPUBalancerLeastLoaded(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 24000, true), testGPU("cuda:1", 8000, true)}
	p := testPolicy()
	p.BalanceStrategy = BalanceLeastLoaded
	p.PrimaryGPUID = "cuda:1"
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 50, MaxStreams: 4},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 50, MaxStreams: 2},
	}
	b := NewLiveGPUBalancer()
	// 0/4 vs 0/2: tie, primary wins. Then 0/4 < 1/2. Then 1/4 < 1/2. Then 2/4 == 1/2: primary.
	want := []string{"cuda:1", "cuda:0", "cuda:0", "cuda:1", "cuda:0", "cuda:0"}
	for i, id := range want {
		w, _, err := b.Acquire(p, inv, "h264")
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		if w.Device.ID != id {
			t.Fatalf("stream %d went to %s, want %s", i, w.Device.ID, id)
		}
	}
}

func TestGPUBalancerCodecFiltering(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 24000, false), testGPU("cuda:1", 8000, true), testCPU()}
	p := testPolicy()
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 90, MaxStreams: 4},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 10, MaxStreams: 1},
	}
	b := NewLiveGPUBalancer()
	w, _, err := b.Acquire(p, inv, "hevc")
	if err != nil || w.Device.ID != "cuda:1" || w.Codec != "hevc" {
		t.Fatalf("HEVC must skip the GPU without HEVC, got %+v err=%v", w, err)
	}
	// The HEVC GPU is now full: the preference list falls back to H.264 on the other GPU.
	w, _, err = b.AcquireAny(p, inv, []string{"hevc", "h264"})
	if err != nil || w.Device.ID != "cuda:0" || w.Codec != "h264" {
		t.Fatalf("want an h264 fallback on cuda:0, got %+v err=%v", w, err)
	}
	// HEVC alone with no HEVC GPU free goes to the CPU, which encodes H.264.
	w, _, err = b.Acquire(p, inv, "hevc")
	if err != nil || !w.IsCPU || w.Codec != "h264" {
		t.Fatalf("want a CPU h264 fallback, got %+v err=%v", w, err)
	}
}

func TestGPUBalancerMaxStreamsAndCPUFallback(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 8000, true), testCPU()}
	p := testPolicy()
	p.GPUAllocations = []GPUAllocation{{DeviceID: "cuda:0", Enabled: true, WeightPct: 100, MaxStreams: 2}}
	p.CPUMaxStreams = 1

	t.Run("fallback on", func(t *testing.T) {
		b := NewLiveGPUBalancer()
		for i := 0; i < 2; i++ {
			if w, _, err := b.Acquire(p, inv, "h264"); err != nil || w.IsCPU {
				t.Fatalf("stream %d should use the GPU: %+v %v", i, w, err)
			}
		}
		w, relCPU, err := b.Acquire(p, inv, "h264")
		if err != nil || !w.IsCPU {
			t.Fatalf("third stream should use the CPU: %+v %v", w, err)
		}
		if _, _, err := b.Acquire(p, inv, "h264"); !errors.Is(err, ErrLiveTranscodeBusy) {
			t.Fatalf("want busy once GPU and CPU are full, got %v", err)
		}
		relCPU()
		if w, _, err := b.Acquire(p, inv, "h264"); err != nil || !w.IsCPU {
			t.Fatalf("CPU slot should be free again: %+v %v", w, err)
		}
		snap := b.Snapshot()
		if snap.Active["cuda:0"] != 2 || snap.CPUActive != 1 || snap.TotalActive != 3 {
			t.Fatalf("unexpected snapshot %+v", snap)
		}
	})

	t.Run("fallback off", func(t *testing.T) {
		q := p
		q.AllowCPUFallback = false
		b := NewLiveGPUBalancer()
		for i := 0; i < 2; i++ {
			if _, _, err := b.Acquire(q, inv, "h264"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := b.Acquire(q, inv, "h264"); !errors.Is(err, ErrLiveTranscodeBusy) {
			t.Fatalf("want busy with the GPU full and no CPU fallback, got %v", err)
		}
		if _, _, err := NewLiveGPUBalancer().Acquire(q, []GPUDevice{testCPU()}, "h264"); !errors.Is(err, ErrNoLiveWorker) {
			t.Fatalf("want no worker without any GPU, got %v", err)
		}
	})

	t.Run("cpu only", func(t *testing.T) {
		q := p
		q.HWMode = LiveHWCPUOnly
		q.AllowCPUFallback = false
		w, _, err := NewLiveGPUBalancer().Acquire(q, inv, "h264")
		if err != nil || !w.IsCPU {
			t.Fatalf("cpu_only must use the CPU even with fallback off: %+v %v", w, err)
		}
	})

	t.Run("disabled and remux only", func(t *testing.T) {
		q := p
		q.Enabled = false
		if _, _, err := NewLiveGPUBalancer().Acquire(q, inv, "h264"); !errors.Is(err, ErrLiveTranscodeDisabled) {
			t.Fatalf("want disabled, got %v", err)
		}
		q = p
		q.HWMode = LiveHWRemuxOnly
		if _, _, err := NewLiveGPUBalancer().Acquire(q, inv, "h264"); !errors.Is(err, ErrLiveTranscodeRemux) {
			t.Fatalf("want remux only, got %v", err)
		}
	})

	t.Run("global max concurrent", func(t *testing.T) {
		q := p
		q.MaxConcurrent = 1
		b := NewLiveGPUBalancer()
		if _, _, err := b.Acquire(q, inv, "h264"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Acquire(q, inv, "h264"); !errors.Is(err, ErrLiveTranscodeBusy) {
			t.Fatalf("want busy at the global cap, got %v", err)
		}
	})
}

func TestGPUBalancerConcurrentAcquireRelease(t *testing.T) {
	inv := []GPUDevice{testGPU("cuda:0", 24000, true), testGPU("cuda:1", 8000, true), testCPU()}
	p := testPolicy()
	p.MaxConcurrent = 10
	p.CPUMaxStreams = 2
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 70, MaxStreams: 5},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 30, MaxStreams: 3},
	}
	b := NewLiveGPUBalancer()
	var wg sync.WaitGroup
	var mu sync.Mutex
	maxSeen := 0
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_, rel, err := b.Acquire(p, inv, "h264")
				if err != nil {
					if !errors.Is(err, ErrLiveTranscodeBusy) {
						t.Errorf("unexpected error %v", err)
					}
					continue
				}
				s := b.Snapshot()
				if s.Active["cuda:0"] > 5 || s.Active["cuda:1"] > 3 || s.CPUActive > 2 || s.TotalActive > 10 {
					t.Errorf("limit exceeded: %+v", s)
				}
				mu.Lock()
				if s.TotalActive > maxSeen {
					maxSeen = s.TotalActive
				}
				mu.Unlock()
				rel()
			}
		}()
	}
	wg.Wait()
	if s := b.Snapshot(); s.TotalActive != 0 || s.CPUActive != 0 || len(s.Active) != 0 {
		t.Fatalf("slots leaked: %+v", s)
	}
	if maxSeen == 0 {
		t.Fatal("no stream was ever assigned")
	}
}

func TestGPUBalancerPolicyValidation(t *testing.T) {
	ok := DefaultLiveTranscodePolicy()
	ok.GPUAllocations = []GPUAllocation{{DeviceID: "vaapi:/dev/dri/renderD128", Enabled: true, WeightPct: 20}}
	clean, err := ok.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if clean.GPUAllocations[0].MaxStreams != defaultGPUMaxStreams {
		t.Fatalf("missing max_streams should default, got %d", clean.GPUAllocations[0].MaxStreams)
	}
	bad := []func(p *LiveTranscodePolicy){
		func(p *LiveTranscodePolicy) { p.HWMode = "turbo" },
		func(p *LiveTranscodePolicy) { p.BalanceStrategy = "random" },
		func(p *LiveTranscodePolicy) { p.CPUPreset = "placebo" },
		func(p *LiveTranscodePolicy) { p.CPUThreads = 33 },
		func(p *LiveTranscodePolicy) { p.CPUMaxStreams = 0 },
		func(p *LiveTranscodePolicy) { p.CPUMaxStreams = 9 },
		func(p *LiveTranscodePolicy) { p.MaxConcurrent = 33 },
		func(p *LiveTranscodePolicy) { p.DefaultMaxBitrateKbps = 100 },
		func(p *LiveTranscodePolicy) { p.DefaultMaxBitrateKbps = 200000 },
		func(p *LiveTranscodePolicy) { p.ThrottleBufferSec = 10 },
		func(p *LiveTranscodePolicy) { p.PrimaryGPUID = "cuda:0;rm -rf" },
		func(p *LiveTranscodePolicy) {
			p.GPUAllocations = []GPUAllocation{{DeviceID: "cuda:0", WeightPct: 101, MaxStreams: 1}}
		},
		func(p *LiveTranscodePolicy) {
			p.GPUAllocations = []GPUAllocation{{DeviceID: "cuda:0", WeightPct: 10, MaxStreams: 17}}
		},
		func(p *LiveTranscodePolicy) {
			p.GPUAllocations = []GPUAllocation{{DeviceID: "cuda:0", MaxStreams: 1}, {DeviceID: "cuda:0", MaxStreams: 1}}
		},
		func(p *LiveTranscodePolicy) { p.GPUAllocations = []GPUAllocation{{DeviceID: "", MaxStreams: 1}} },
	}
	for i, mutate := range bad {
		p := DefaultLiveTranscodePolicy()
		mutate(&p)
		if _, err := p.Validate(); err == nil {
			t.Errorf("case %d: invalid policy accepted: %+v", i, p)
		}
	}
}

func TestGPUBalancerLiveEncoderArgs(t *testing.T) {
	cases := []struct {
		hw   HWSelection
		enc  string
		want []string
	}{
		{HWSelection{Family: HWNVENC, DeviceIndex: 1}, "h264_nvenc", []string{"-gpu", "1"}},
		{HWSelection{Family: HWQSV}, "h264_qsv", []string{"-pix_fmt", "nv12"}},
		{HWSelection{Family: HWVAAPI}, "h264_vaapi", []string{"-rc_mode", "VBR"}},
		{HWSelection{Family: HWVideoToolbox}, "h264_videotoolbox", []string{"-realtime", "1"}},
		{HWSelection{Family: HWSoftware}, "libx264", []string{"-threads", "4"}},
	}
	for _, c := range cases {
		enc, args, err := LiveVideoEncoderArgs(c.hw, LiveEncodeOptions{Codec: "h264", BitrateKbps: 8000, CPUPreset: "faster", CPUThreads: 4})
		if err != nil || enc != c.enc {
			t.Fatalf("%s: enc=%s err=%v", c.hw.Family, enc, err)
		}
		if !containsSeq(args, []string{"-maxrate", "8000k"}) || !containsSeq(args, c.want) {
			t.Fatalf("%s: unexpected args %v", c.hw.Family, args)
		}
	}
	_, args, _ := LiveVideoEncoderArgs(HWSelection{Family: HWSoftware}, LiveEncodeOptions{Codec: "h264", BitrateKbps: 8000, CPUPreset: "placebo"})
	if !containsSeq(args, []string{"-preset", "veryfast"}) {
		t.Fatalf("an unknown CPU preset must fall back to veryfast: %v", args)
	}
	_, args, err := LiveVideoEncoderArgs(HWSelection{Family: HWVideoToolbox}, LiveEncodeOptions{Codec: "hevc", BitrateKbps: 6000})
	if err != nil || !containsSeq(args, []string{"-tag:v", "hvc1"}) {
		t.Fatalf("HEVC must carry the hvc1 tag: %v %v", args, err)
	}
	if _, nvArgs, err := LiveVideoEncoderArgs(HWSelection{Family: HWNVENC, DeviceIndex: 0}, LiveEncodeOptions{Codec: "h264", BitrateKbps: 8000}); err != nil || !containsSeq(nvArgs, []string{"-forced-idr", "1"}) {
		t.Fatalf("NVENC live encode must include -forced-idr 1: %v %v", nvArgs, err)
	}
	if _, qsvArgs, err := LiveVideoEncoderArgs(HWSelection{Family: HWQSV}, LiveEncodeOptions{Codec: "h264", BitrateKbps: 8000}); err != nil || !containsSeq(qsvArgs, []string{"-forced-idr", "1"}) {
		t.Fatalf("QSV live encode must include -forced-idr 1: %v %v", qsvArgs, err)
	}
	if _, _, err := LiveVideoEncoderArgs(HWSelection{Family: HWSoftware}, LiveEncodeOptions{Codec: "hevc", BitrateKbps: 6000}); err == nil {
		t.Fatal("CPU HEVC live encode must be refused")
	}
	if _, _, err := LiveVideoEncoderArgs(HWSelection{Family: HWNVENC}, LiveEncodeOptions{Codec: "av1", BitrateKbps: 6000}); err == nil {
		t.Fatal("AV1 live encode must be refused")
	}
}

func containsSeq(args, seq []string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j := range seq {
			if args[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestLiveGPUBalancerCooldownAndZeroWeightExclusion(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	b := NewLiveGPUBalancer()
	b.now = func() time.Time { return now }

	inv := []GPUDevice{testGPU("cuda:0", 24000, true), testGPU("cuda:1", 8000, true), testCPU()}

	// 1. Weight 0% excludes cuda:0 immediately.
	p := DefaultLiveTranscodePolicy()
	p.Enabled = true
	p.HWMode = LiveHWAuto
	p.BalanceStrategy = BalanceWeighted
	p.GPUAllocations = []GPUAllocation{
		{DeviceID: "cuda:0", Enabled: true, WeightPct: 0, MaxStreams: 2},
		{DeviceID: "cuda:1", Enabled: true, WeightPct: 100, MaxStreams: 2},
	}
	w, rel, err := b.Acquire(p, inv, "h264")
	if err != nil || w.Device.ID != "cuda:1" {
		t.Fatalf("expected weight-0 GPU cuda:0 to be skipped in favor of cuda:1, got %+v err=%v", w, err)
	}
	rel()

	// 2. Cooldown excludes cuda:1 until expiry, failing over to CPU when no other GPU is eligible.
	b.MarkUnhealthy("cuda:1", 60*time.Second)
	if !b.IsCoolingDown("cuda:1") {
		t.Fatalf("expected cuda:1 to be cooling down")
	}
	w2, rel2, err := b.Acquire(p, inv, "h264")
	if err != nil || !w2.IsCPU {
		t.Fatalf("expected CPU fallback while cuda:1 is cooling down and cuda:0 has weight 0, got %+v err=%v", w2, err)
	}
	rel2()

	// 3. After cooldown expires, cuda:1 is eligible again.
	now = now.Add(61 * time.Second)
	if b.IsCoolingDown("cuda:1") {
		t.Fatalf("expected cuda:1 cooldown to expire")
	}
	w3, rel3, err := b.Acquire(p, inv, "h264")
	if err != nil || w3.Device.ID != "cuda:1" {
		t.Fatalf("expected cuda:1 to recover after cooldown, got %+v err=%v", w3, err)
	}
	rel3()
}
