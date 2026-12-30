package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	liveTranscodeNamespace = "live_transcode"
	liveTranscodeKey       = "policy"
)

const (
	LiveHWAuto      = "auto"
	LiveHWSelected  = "selected"
	LiveHWCPUOnly   = "cpu_only"
	LiveHWRemuxOnly = "remux_only"

	BalanceWeighted        = "weighted"
	BalancePrimaryOverflow = "primary_overflow"
	BalanceLeastLoaded     = "least_loaded"
)

// Weight and stream limit for a detected GPU that has no allocation of its own.
const (
	defaultGPUWeightPct  = 50
	defaultGPUMaxStreams = 4
	maxGPUAllocations    = 16
)

var (
	ErrLiveTranscodeDisabled = errors.New("live transcoding is turned off in the playback settings")
	ErrLiveTranscodeRemux    = errors.New("live transcoding is limited to remuxing; this video needs a full transcode")
	ErrLiveTranscodeBusy     = errors.New("all live transcode slots are busy; try again shortly")
	ErrNoLiveWorker          = errors.New("no GPU can encode this stream and CPU transcoding is turned off")
)

var liveDeviceIDRe = regexp.MustCompile(`^[A-Za-z0-9:/._-]{1,128}$`)

// GPUAllocation is the owner's share and stream limit for one GPU.
type GPUAllocation struct {
	DeviceID   string `json:"device_id"`
	Enabled    bool   `json:"enabled"`
	WeightPct  int    `json:"weight_pct"`
	MaxStreams int    `json:"max_streams"`
}

// LiveTranscodePolicy controls how playback transcodes are spread over GPUs and the CPU.
type LiveTranscodePolicy struct {
	Enabled               bool            `json:"enabled"`
	HWMode                string          `json:"hw_mode"`
	BalanceStrategy       string          `json:"balance_strategy"`
	PrimaryGPUID          string          `json:"primary_gpu_id"`
	GPUAllocations        []GPUAllocation `json:"gpu_allocations"`
	AllowCPUFallback      bool            `json:"allow_cpu_fallback"`
	CPUPreset             string          `json:"cpu_preset"`
	CPUThreads            int             `json:"cpu_threads"`
	CPUMaxStreams         int             `json:"cpu_max_streams"`
	MaxConcurrent         int             `json:"max_concurrent"`
	DefaultMaxBitrateKbps int             `json:"default_max_bitrate_kbps"`
	PreferHEVCApple       bool            `json:"prefer_hevc_apple"`
	HDRToneMapping        bool            `json:"hdr_tone_mapping"`
	ThrottleBufferSec     int             `json:"throttle_buffer_sec"`
}

// DefaultLiveTranscodePolicy returns the settings used before the owner changes anything.
func DefaultLiveTranscodePolicy() LiveTranscodePolicy {
	return LiveTranscodePolicy{
		Enabled:           true,
		HWMode:            LiveHWAuto,
		BalanceStrategy:   BalanceWeighted,
		GPUAllocations:    []GPUAllocation{},
		AllowCPUFallback:  true,
		CPUPreset:         "veryfast",
		CPUMaxStreams:     2,
		MaxConcurrent:     6,
		PreferHEVCApple:   true,
		HDRToneMapping:    true,
		ThrottleBufferSec: 120,
	}
}

// Validate returns a cleaned copy of p or an error naming the first invalid field.
func (p LiveTranscodePolicy) Validate() (LiveTranscodePolicy, error) {
	out := p
	out.HWMode = strings.ToLower(strings.TrimSpace(p.HWMode))
	switch out.HWMode {
	case LiveHWAuto, LiveHWSelected, LiveHWCPUOnly, LiveHWRemuxOnly:
	default:
		return LiveTranscodePolicy{}, errors.New("hw_mode must be auto, selected, cpu_only or remux_only")
	}
	out.BalanceStrategy = strings.ToLower(strings.TrimSpace(p.BalanceStrategy))
	switch out.BalanceStrategy {
	case BalanceWeighted, BalancePrimaryOverflow, BalanceLeastLoaded:
	default:
		return LiveTranscodePolicy{}, errors.New("balance_strategy must be weighted, primary_overflow or least_loaded")
	}
	out.PrimaryGPUID = strings.TrimSpace(p.PrimaryGPUID)
	if out.PrimaryGPUID != "" && !liveDeviceIDRe.MatchString(out.PrimaryGPUID) {
		return LiveTranscodePolicy{}, errors.New("primary_gpu_id is not a valid device id")
	}
	if len(p.GPUAllocations) > maxGPUAllocations {
		return LiveTranscodePolicy{}, fmt.Errorf("at most %d GPU allocations are allowed", maxGPUAllocations)
	}
	out.GPUAllocations = make([]GPUAllocation, 0, len(p.GPUAllocations))
	seen := map[string]bool{}
	for _, a := range p.GPUAllocations {
		id := strings.TrimSpace(a.DeviceID)
		if !liveDeviceIDRe.MatchString(id) {
			return LiveTranscodePolicy{}, errors.New("gpu_allocations contains an invalid device id")
		}
		if seen[id] {
			return LiveTranscodePolicy{}, fmt.Errorf("gpu_allocations lists %s twice", id)
		}
		seen[id] = true
		if a.WeightPct < 0 || a.WeightPct > 100 {
			return LiveTranscodePolicy{}, fmt.Errorf("weight_pct for %s must be between 0 and 100", id)
		}
		if a.MaxStreams == 0 {
			a.MaxStreams = defaultGPUMaxStreams
		}
		if a.MaxStreams < 1 || a.MaxStreams > 16 {
			return LiveTranscodePolicy{}, fmt.Errorf("max_streams for %s must be between 1 and 16", id)
		}
		out.GPUAllocations = append(out.GPUAllocations, GPUAllocation{DeviceID: id, Enabled: a.Enabled, WeightPct: a.WeightPct, MaxStreams: a.MaxStreams})
	}
	out.CPUPreset = strings.ToLower(strings.TrimSpace(p.CPUPreset))
	switch out.CPUPreset {
	case "ultrafast", "superfast", "veryfast", "faster", "fast":
	default:
		return LiveTranscodePolicy{}, errors.New("cpu_preset must be ultrafast, superfast, veryfast, faster or fast")
	}
	if p.CPUThreads < 0 || p.CPUThreads > 32 {
		return LiveTranscodePolicy{}, errors.New("cpu_threads must be 0 (automatic) or between 1 and 32")
	}
	if p.CPUMaxStreams < 1 || p.CPUMaxStreams > 8 {
		return LiveTranscodePolicy{}, errors.New("cpu_max_streams must be between 1 and 8")
	}
	if p.MaxConcurrent < 1 || p.MaxConcurrent > 32 {
		return LiveTranscodePolicy{}, errors.New("max_concurrent must be between 1 and 32")
	}
	if p.DefaultMaxBitrateKbps != 0 && (p.DefaultMaxBitrateKbps < 500 || p.DefaultMaxBitrateKbps > 100000) {
		return LiveTranscodePolicy{}, errors.New("default_max_bitrate_kbps must be 0 (no limit) or between 500 and 100000")
	}
	if p.ThrottleBufferSec < 30 || p.ThrottleBufferSec > 600 {
		return LiveTranscodePolicy{}, errors.New("throttle_buffer_sec must be between 30 and 600")
	}
	return out, nil
}

func (p LiveTranscodePolicy) allocation(id string) (GPUAllocation, bool) {
	for _, a := range p.GPUAllocations {
		if a.DeviceID == id {
			return a, true
		}
	}
	return GPUAllocation{}, false
}

// LoadLiveTranscodePolicy reads the saved policy; a missing or damaged entry yields the defaults.
func LoadLiveTranscodePolicy(ctx context.Context, dbm *db.Manager) LiveTranscodePolicy {
	def := DefaultLiveTranscodePolicy()
	if dbm == nil {
		return def
	}
	var raw string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		liveTranscodeNamespace, liveTranscodeKey,
	).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return def
	}
	p := DefaultLiveTranscodePolicy()
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return def
	}
	clean, err := p.Validate()
	if err != nil {
		return def
	}
	return clean
}

// SaveLiveTranscodePolicy validates and stores p, returning the stored copy.
func SaveLiveTranscodePolicy(ctx context.Context, dbm *db.Manager, p LiveTranscodePolicy) (LiveTranscodePolicy, error) {
	if dbm == nil {
		return LiveTranscodePolicy{}, errors.New("database unavailable")
	}
	clean, err := p.Validate()
	if err != nil {
		return LiveTranscodePolicy{}, err
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return LiveTranscodePolicy{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			liveTranscodeNamespace, liveTranscodeKey, string(raw), now,
		)
		return e
	})
	if err != nil {
		return LiveTranscodePolicy{}, err
	}
	return clean, nil
}

// AssignedWorker is the GPU or CPU chosen for one live transcode.
type AssignedWorker struct {
	Device GPUDevice `json:"device"`
	IsCPU  bool      `json:"is_cpu"`
	Codec  string    `json:"codec"`
	Reason string    `json:"reason"`
}

// Selection converts the worker into the encoder selection used by the argument builders.
func (a AssignedWorker) Selection() HWSelection {
	if a.IsCPU {
		return HWSelection{Family: HWSoftware, DeviceID: a.Device.ID}
	}
	sel := HWSelection{Family: a.Device.Backend, DeviceID: a.Device.ID, DeviceIndex: a.Device.Index}
	if a.Device.Backend == HWVAAPI || a.Device.Backend == HWQSV {
		sel.VAAPIDevice = a.Device.DevicePath
	}
	return sel
}

// LiveBalancerSnapshot is the balancer's current load, for the owner's telemetry.
type LiveBalancerSnapshot struct {
	Active      map[string]int   `json:"active"`
	Assigned    map[string]int64 `json:"assigned"`
	CPUActive   int              `json:"cpu_active"`
	TotalActive int              `json:"total_active"`
}

// LiveGPUBalancer spreads live transcodes over GPUs and the CPU. It is safe for concurrent use.
type LiveGPUBalancer struct {
	mu       sync.Mutex
	active   map[string]int
	assigned map[string]int64
	current  map[string]int
	cooldown map[string]time.Time
	now      func() time.Time
	cpu      int
	total    int
}

func NewLiveGPUBalancer() *LiveGPUBalancer {
	return &LiveGPUBalancer{
		active:   map[string]int{},
		assigned: map[string]int64{},
		current:  map[string]int{},
		cooldown: map[string]time.Time{},
		now:      time.Now,
	}
}

// MarkUnhealthy puts a GPU into temporary cooldown after a startup failure so subsequent streams
// fail over to another GPU or the CPU instead of retrying the failing device right away.
func (b *LiveGPUBalancer) MarkUnhealthy(deviceID string, d time.Duration) {
	if deviceID == "" || strings.EqualFold(deviceID, "cpu") || d <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cooldown == nil {
		b.cooldown = map[string]time.Time{}
	}
	nowFn := b.now
	if nowFn == nil {
		nowFn = time.Now
	}
	b.cooldown[deviceID] = nowFn().Add(d)
}

// IsCoolingDown reports whether deviceID is currently excluded from selection after a failure.
func (b *LiveGPUBalancer) IsCoolingDown(deviceID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isCoolingDownLocked(deviceID)
}

func (b *LiveGPUBalancer) isCoolingDownLocked(deviceID string) bool {
	until, ok := b.cooldown[deviceID]
	if !ok {
		return false
	}
	nowFn := b.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if !nowFn().Before(until) {
		delete(b.cooldown, deviceID)
		return false
	}
	return true
}

type liveCandidate struct {
	dev        GPUDevice
	weight     int
	maxStreams int
	primary    bool
}

// Acquire assigns a worker able to encode targetCodec. The release function frees the slot and
// may be called more than once.
func (b *LiveGPUBalancer) Acquire(policy LiveTranscodePolicy, inventory []GPUDevice, targetCodec string) (AssignedWorker, func(), error) {
	return b.AcquireAny(policy, inventory, []string{targetCodec})
}

// AcquireAny tries each codec in order on the GPUs before falling back to the CPU, which always
// encodes H.264.
func (b *LiveGPUBalancer) AcquireAny(policy LiveTranscodePolicy, inventory []GPUDevice, codecs []string) (AssignedWorker, func(), error) {
	if !policy.Enabled {
		return AssignedWorker{}, nil, ErrLiveTranscodeDisabled
	}
	if policy.HWMode == LiveHWRemuxOnly {
		return AssignedWorker{}, nil, ErrLiveTranscodeRemux
	}
	if len(codecs) == 0 {
		codecs = []string{"h264"}
	}
	maxConcurrent := policy.MaxConcurrent
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.total >= maxConcurrent {
		return AssignedWorker{}, nil, ErrLiveTranscodeBusy
	}

	gpuFull := false
	if policy.HWMode != LiveHWCPUOnly {
		for _, codec := range codecs {
			cands, full := b.eligible(policy, inventory, codec)
			gpuFull = gpuFull || full
			if len(cands) == 0 {
				continue
			}
			c, reason := b.pick(policy, cands)
			b.active[c.dev.ID]++
			b.assigned[c.dev.ID]++
			b.total++
			w := AssignedWorker{Device: c.dev, Codec: strings.ToLower(codec), Reason: reason}
			return w, b.releaser(c.dev.ID, false), nil
		}
	}

	if policy.HWMode != LiveHWCPUOnly && !policy.AllowCPUFallback {
		if gpuFull {
			return AssignedWorker{}, nil, ErrLiveTranscodeBusy
		}
		return AssignedWorker{}, nil, ErrNoLiveWorker
	}
	cpuMax := policy.CPUMaxStreams
	if cpuMax < 1 {
		cpuMax = 1
	}
	if b.cpu >= cpuMax {
		return AssignedWorker{}, nil, ErrLiveTranscodeBusy
	}
	dev, ok := cpuDevice(inventory)
	if !ok {
		return AssignedWorker{}, nil, ErrNoLiveWorker
	}
	reason := "CPU transcode: no GPU is free for this stream"
	if policy.HWMode == LiveHWCPUOnly {
		reason = "CPU transcode: playback is set to use the CPU only"
	}
	b.cpu++
	b.total++
	b.active[dev.ID]++
	b.assigned[dev.ID]++
	return AssignedWorker{Device: dev, IsCPU: true, Codec: "h264", Reason: reason}, b.releaser(dev.ID, true), nil
}

func (b *LiveGPUBalancer) releaser(id string, cpu bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if n := b.active[id] - 1; n > 0 {
				b.active[id] = n
			} else {
				delete(b.active, id)
			}
			if cpu && b.cpu > 0 {
				b.cpu--
			}
			if b.total > 0 {
				b.total--
			}
		})
	}
}

func cpuDevice(inventory []GPUDevice) (GPUDevice, bool) {
	for _, d := range inventory {
		if isCPUDevice(d) {
			if !d.Available || !d.SupportsCodec("h264") {
				return GPUDevice{}, false
			}
			return d, true
		}
	}
	return GPUDevice{ID: "cpu:0", Name: "CPU", Vendor: "cpu", Backend: HWSoftware, Encoders: []string{"libx264"},
		Formats: FormatSupport{H264: "software", HEVC: "unavailable", AV1: "unavailable"}, Available: true}, true
}

func isCPUDevice(d GPUDevice) bool {
	return d.Vendor == "cpu" || d.Backend == HWSoftware || d.Backend == ""
}

// eligible lists the GPUs that may take one more stream of codec. full reports that at least one
// otherwise suitable GPU was skipped only because it is at its stream limit.
func (b *LiveGPUBalancer) eligible(policy LiveTranscodePolicy, inventory []GPUDevice, codec string) ([]liveCandidate, bool) {
	out := []liveCandidate{}
	full := false
	seen := map[string]bool{}
	for _, d := range inventory {
		if isCPUDevice(d) || !d.Available || seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		if b.isCoolingDownLocked(d.ID) {
			continue
		}
		alloc, has := policy.allocation(d.ID)
		if policy.HWMode == LiveHWSelected && (!has || !alloc.Enabled) {
			continue
		}
		weight, maxStreams := defaultGPUWeightPct, defaultGPUMaxStreams
		if has {
			if alloc.WeightPct == 0 {
				continue
			}
			weight, maxStreams = alloc.WeightPct, alloc.MaxStreams
		}
		if maxStreams < 1 {
			maxStreams = 1
		}
		if !d.SupportsCodec(codec) {
			continue
		}
		if b.active[d.ID] >= maxStreams {
			full = true
			continue
		}
		out = append(out, liveCandidate{dev: d, weight: weight, maxStreams: maxStreams, primary: d.ID == policy.PrimaryGPUID})
	}
	return out, full
}

// preferOrder ranks GPUs by primary first, then weight, then memory, then id.
func preferOrder(a, b liveCandidate) bool {
	if a.primary != b.primary {
		return a.primary
	}
	if a.weight != b.weight {
		return a.weight > b.weight
	}
	if a.dev.MemoryMB != b.dev.MemoryMB {
		return a.dev.MemoryMB > b.dev.MemoryMB
	}
	return a.dev.ID < b.dev.ID
}

func (b *LiveGPUBalancer) pick(policy LiveTranscodePolicy, cands []liveCandidate) (liveCandidate, string) {
	switch policy.BalanceStrategy {
	case BalancePrimaryOverflow:
		for _, c := range cands {
			if c.primary {
				return c, "primary GPU has a free slot"
			}
		}
		sort.SliceStable(cands, func(i, j int) bool {
			if cands[i].weight != cands[j].weight {
				return cands[i].weight > cands[j].weight
			}
			if cands[i].dev.MemoryMB != cands[j].dev.MemoryMB {
				return cands[i].dev.MemoryMB > cands[j].dev.MemoryMB
			}
			return cands[i].dev.ID < cands[j].dev.ID
		})
		if policy.PrimaryGPUID == "" {
			return cands[0], "highest-weight GPU with a free slot"
		}
		return cands[0], "primary GPU is full or unavailable; overflow to the next GPU"
	case BalanceLeastLoaded:
		best := cands[0]
		for _, c := range cands[1:] {
			// Compare active/max ratios without floating point.
			lc := b.active[c.dev.ID] * best.maxStreams
			lb := b.active[best.dev.ID] * c.maxStreams
			if lc < lb || (lc == lb && preferOrder(c, best)) {
				best = c
			}
		}
		return best, "least loaded GPU"
	default:
		return b.pickWeighted(cands), "weighted share across GPUs"
	}
}

// pickWeighted is a smooth weighted round robin over the eligible GPUs only, so the configured
// shares are renormalised whenever a GPU is disabled or at its limit.
func (b *LiveGPUBalancer) pickWeighted(cands []liveCandidate) liveCandidate {
	sort.SliceStable(cands, func(i, j int) bool { return preferOrder(cands[i], cands[j]) })
	total := 0
	for _, c := range cands {
		total += c.weight
	}
	equal := total == 0
	if equal {
		total = len(cands)
	}
	bestIdx := -1
	for i, c := range cands {
		w := c.weight
		if equal {
			w = 1
		}
		b.current[c.dev.ID] += w
		if bestIdx < 0 || b.current[c.dev.ID] > b.current[cands[bestIdx].dev.ID] {
			bestIdx = i
		}
	}
	best := cands[bestIdx]
	b.current[best.dev.ID] -= total
	if len(b.current) > 64 {
		for id := range b.current {
			if b.active[id] == 0 {
				delete(b.current, id)
			}
		}
	}
	return best
}

// Snapshot returns the active streams per device and in total.
func (b *LiveGPUBalancer) Snapshot() LiveBalancerSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	snap := LiveBalancerSnapshot{Active: make(map[string]int, len(b.active)), Assigned: make(map[string]int64, len(b.assigned)), CPUActive: b.cpu, TotalActive: b.total}
	for k, v := range b.active {
		snap.Active[k] = v
	}
	for k, v := range b.assigned {
		snap.Assigned[k] = v
	}
	return snap
}
