package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/procutil"
)

// FormatSupport shows at a glance which video codecs a GPU/worker supports ("hardware", "software", or "unavailable").
type FormatSupport struct {
	H264 string `json:"h264"`
	HEVC string `json:"hevc"`
	AV1  string `json:"av1"`
}

// GPUDevice describes a single physical GPU (or CPU worker fallback) available for parallel transcoding.
type GPUDevice struct {
	ID         string        `json:"id"`                    // e.g. "cuda:0", "cuda:1", "vaapi:/dev/dri/renderD128", "videotoolbox:0", "cpu:0"
	Index      int           `json:"index"`                 // 0-based index within backend
	Name       string        `json:"name"`                  // e.g. "NVIDIA GeForce RTX 4090", "Apple M5 Ultra", "Intel Arc / Quick Sync"
	Vendor     string        `json:"vendor"`                // nvidia | intel | amd | apple | cpu
	Backend    HWFamily      `json:"backend"`               // nvenc | qsv | vaapi | videotoolbox | software
	DevicePath string        `json:"device_path,omitempty"` // e.g. "/dev/dri/renderD128" or "0"
	MemoryMB   int           `json:"memory_mb,omitempty"`
	Driver     string        `json:"driver,omitempty"`
	Encoders   []string      `json:"encoders"`
	Formats    FormatSupport `json:"formats"`
	Available  bool          `json:"available"`
}

// SupportsCodec reports whether this GPU/CPU device can encode the given preset video codec
// ("h264", "hevc", "av1", or "copy"). Prevents multi-GPU hosts (e.g. RTX 3080 + RTX 4090 or
// Apple VideoToolbox + CPU SVT-AV1) from routing AV1 jobs to a GPU that lacks AV1 encode.
func (g GPUDevice) SupportsCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "", "copy":
		return true
	case "h264":
		return g.Formats.H264 != "" && g.Formats.H264 != "unavailable"
	case "hevc":
		return g.Formats.HEVC != "" && g.Formats.HEVC != "unavailable"
	case "av1":
		return g.Formats.AV1 != "" && g.Formats.AV1 != "unavailable"
	default:
		return true
	}
}

// GPUWorkerPolicy controls whether a detected GPU (or CPU fallback) participates in parallel transcode jobs.
type GPUWorkerPolicy struct {
	DeviceID   string `json:"device_id"`
	Enabled    bool   `json:"enabled"`
	MaxWorkers int    `json:"max_workers"` // 1..4 concurrent jobs on this GPU
}

// GPUInventoryResponse is returned by GET /api/v1/media/gpus.
type GPUInventoryResponse struct {
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	GPUs          []GPUDevice       `json:"gpus"`
	Policies      []GPUWorkerPolicy `json:"policies"`
	Formats       FormatSupport     `json:"formats"`
	TotalWorkers  int               `json:"total_workers"`
	DockerSupport string            `json:"docker_support"`
}

func computeDeviceFormats(encoders []string, isCPU bool) FormatSupport {
	mode := "hardware"
	if isCPU {
		mode = "software"
	}
	fs := FormatSupport{H264: "unavailable", HEVC: "unavailable", AV1: "unavailable"}
	for _, e := range encoders {
		switch {
		case strings.HasPrefix(e, "h264_") || e == "libx264":
			fs.H264 = mode
		case strings.HasPrefix(e, "hevc_") || e == "libx265":
			fs.HEVC = mode
		case strings.HasPrefix(e, "av1_") || e == "libsvtav1":
			fs.AV1 = mode
		}
	}
	return fs
}

func mergeFormatSupport(gpus []GPUDevice) FormatSupport {
	rank := func(s string) int {
		switch s {
		case "hardware":
			return 2
		case "software":
			return 1
		default:
			return 0
		}
	}
	best := func(a, b string) string {
		if rank(b) > rank(a) {
			return b
		}
		return a
	}
	out := FormatSupport{H264: "unavailable", HEVC: "unavailable", AV1: "unavailable"}
	for _, g := range gpus {
		if !g.Available {
			continue
		}
		out.H264 = best(out.H264, g.Formats.H264)
		out.HEVC = best(out.HEVC, g.Formats.HEVC)
		out.AV1 = best(out.AV1, g.Formats.AV1)
	}
	return out
}

// DetectGPUs enumerates all physical GPUs (including multi-GPU NVIDIA / Linux DRM / Apple Silicon) plus CPU fallback.
func DetectGPUs(ctx context.Context) []GPUDevice {
	caps := DetectHardware(ctx)
	stamp := strconv.FormatBool(caps.FFmpegAvailable) + "|" + strings.Join(caps.WorkingEncoders, ",")
	gpuCacheMu.Lock()
	defer gpuCacheMu.Unlock()
	if stamp == gpuCacheStamp && time.Now().Before(gpuCacheExpiry) {
		return cloneDevices(gpuCache)
	}
	devices := enumerateGPUs(ctx, caps)
	// A cancelled request cuts the system queries short; never remember a partial list.
	if ctx.Err() == nil {
		gpuCache, gpuCacheStamp, gpuCacheExpiry = devices, stamp, time.Now().Add(gpuCacheTTL)
	}
	return cloneDevices(devices)
}

// gpuCacheTTL bounds how long a device list is reused. Listing devices starts system tools that take
// around a second, and the convert lane asks for the list every few seconds while it has work.
const gpuCacheTTL = 2 * time.Minute

var (
	gpuCacheMu     sync.Mutex
	gpuCache       []GPUDevice
	gpuCacheStamp  string
	gpuCacheExpiry time.Time
)

func cloneDevices(in []GPUDevice) []GPUDevice {
	out := make([]GPUDevice, len(in))
	for i, d := range in {
		d.Encoders = slices.Clone(d.Encoders)
		out[i] = d
	}
	return out
}

func enumerateGPUs(ctx context.Context, caps HardwareCapabilities) []GPUDevice {
	devices := []GPUDevice{}

	// 1. NVIDIA Multi-GPU via nvidia-smi (Linux, Windows, Docker with nvidia-container-toolkit)
	if nvGPUs := detectNvidiaGPUs(ctx, caps); len(nvGPUs) > 0 {
		devices = append(devices, nvGPUs...)
	}

	// 2. Linux Multi-GPU DRI render nodes (/dev/dri/renderD128, renderD129, ...) for Intel QSV / AMD VAAPI
	if runtime.GOOS == "linux" {
		if driGPUs := detectLinuxDRIGPUs(caps); len(driGPUs) > 0 {
			devices = append(devices, driGPUs...)
		}
	}

	// 3. macOS Apple Silicon / VideoToolbox
	if runtime.GOOS == "darwin" {
		if macGPUs := detectMacGPUs(ctx, caps); len(macGPUs) > 0 {
			devices = append(devices, macGPUs...)
		}
	}

	// 4. Always expose CPU Software worker option so users can run CPU alongside or instead of GPUs
	swEnc := []string{}
	for _, e := range caps.WorkingEncoders {
		if e == "libx265" || e == "libx264" || e == "libsvtav1" {
			swEnc = append(swEnc, e)
		}
	}
	if len(swEnc) == 0 && caps.FFmpegAvailable {
		swEnc = []string{"libx265", "libx264"}
	}
	devices = append(devices, GPUDevice{
		ID:        "cpu:0",
		Index:     0,
		Name:      fmt.Sprintf("CPU Software Worker (%d logical cores)", runtime.NumCPU()),
		Vendor:    "cpu",
		Backend:   HWSoftware,
		Encoders:  swEnc,
		Formats:   computeDeviceFormats(swEnc, true),
		Available: caps.FFmpegAvailable,
	})
	return devices
}

// nvidiaAV1EncodeRe matches NVIDIA GPU generations with hardware AV1 NVENC:
// GeForce RTX 40xx/50xx/60xx (4-digit model numbers), Ada/Blackwell workstation cards,
// and L4 / L40 / L40S / B100 / B200 / GB10 / GB200 data-center parts.
var nvidiaAV1EncodeRe = regexp.MustCompile(`\brtx\s?(40|50|60)\d{2}\b|\bada\b|\bblackwell\b|\brtx pro\b|\bl4\b|\bl40s?\b|\bb[12]00\b|\bgb(10|200)\b`)

// nvidiaModelSupportsAV1Encode reports whether an NVIDIA GPU generation includes hardware AV1 NVENC
// (Ada Lovelace RTX 40xx / L4 / L40 / Ada Workstation, Blackwell RTX 50xx / B100 / B200).
// Prevents mixed multi-GPU hosts (e.g. RTX 3080 + RTX 4090) from advertising AV1 on pre-Ada cards.
// Turing-era "Quadro RTX 4000/5000/6000" share the 4-digit numbers but have no AV1 encoder.
func nvidiaModelSupportsAV1Encode(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if strings.Contains(low, "quadro") && !strings.Contains(low, "ada") && !strings.Contains(low, "blackwell") {
		return false
	}
	return nvidiaAV1EncodeRe.MatchString(low)
}

func parseNvidiaSMIOutput(raw string, workingEncoders []string) []GPUDevice {
	nvEnc := []string{}
	for _, e := range workingEncoders {
		if strings.HasSuffix(e, "_nvenc") {
			nvEnc = append(nvEnc, e)
		}
	}
	out := []GPUDevice{}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || idx < 0 {
			continue
		}
		name := strings.TrimSpace(parts[1])
		memMB := 0
		if len(parts) >= 3 {
			memMB, _ = strconv.Atoi(strings.TrimSpace(parts[2]))
		}
		drv := ""
		if len(parts) >= 4 {
			drv = strings.TrimSpace(parts[3])
		}
		cardEnc := make([]string, 0, len(nvEnc))
		canAV1 := nvidiaModelSupportsAV1Encode(name)
		for _, e := range nvEnc {
			if e == "av1_nvenc" && !canAV1 {
				continue
			}
			cardEnc = append(cardEnc, e)
		}
		out = append(out, GPUDevice{
			ID:         fmt.Sprintf("cuda:%d", idx),
			Index:      idx,
			Name:       name,
			Vendor:     "nvidia",
			Backend:    HWNVENC,
			DevicePath: strconv.Itoa(idx),
			MemoryMB:   memMB,
			Driver:     drv,
			Encoders:   cardEnc,
			Formats:    computeDeviceFormats(cardEnc, false),
			Available:  len(cardEnc) > 0,
		})
	}
	return out
}

func detectNvidiaGPUs(ctx context.Context, caps HardwareCapabilities) []GPUDevice {
	bin, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin,
		"--query-gpu=index,name,memory.total,driver_version",
		"--format=csv,noheader,nounits",
	)
	procutil.Configure(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseNvidiaSMIOutput(string(out), caps.WorkingEncoders)
}

func detectLinuxDRIGPUs(caps HardwareCapabilities) []GPUDevice {
	matches, err := filepath.Glob("/dev/dri/renderD*")
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)

	qsvEnc := []string{}
	vaapiEnc := []string{}
	for _, e := range caps.WorkingEncoders {
		if strings.HasSuffix(e, "_qsv") {
			qsvEnc = append(qsvEnc, e)
		} else if strings.HasSuffix(e, "_vaapi") {
			vaapiEnc = append(vaapiEnc, e)
		}
	}

	out := []GPUDevice{}
	for i, devPath := range matches {
		base := filepath.Base(devPath)
		vendorHex := ""
		if b, err := os.ReadFile(filepath.Join("/sys/class/drm", base, "device", "vendor")); err == nil {
			vendorHex = strings.ToLower(strings.TrimSpace(string(b)))
		}
		vendor := "gpu"
		name := "Linux DRI GPU (" + base + ")"
		backend := HWVAAPI
		encs := vaapiEnc
		switch vendorHex {
		case "0x8086":
			vendor = "intel"
			name = "Intel Quick Sync / Arc GPU (" + base + ")"
			if len(qsvEnc) > 0 {
				backend = HWQSV
				encs = qsvEnc
			}
		case "0x1002":
			vendor = "amd"
			name = "AMD Radeon VAAPI GPU (" + base + ")"
		case "0x10de":
			// Skip NVIDIA render node if nvidia-smi already detected CUDA NVENC
			continue
		}
		out = append(out, GPUDevice{
			ID:         fmt.Sprintf("%s:%s", backend, devPath),
			Index:      i,
			Name:       name,
			Vendor:     vendor,
			Backend:    backend,
			DevicePath: devPath,
			Encoders:   encs,
			Formats:    computeDeviceFormats(encs, false),
			Available:  len(encs) > 0,
		})
	}
	return out
}

func detectMacGPUs(ctx context.Context, caps HardwareCapabilities) []GPUDevice {
	vtEnc := []string{}
	for _, e := range caps.WorkingEncoders {
		if strings.HasSuffix(e, "_videotoolbox") {
			vtEnc = append(vtEnc, e)
		}
	}
	name := "Apple Silicon Media Engine"
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, "system_profiler", "SPDisplaysDataType")
	procutil.Configure(cmd)
	if out, err := cmd.Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "Chipset Model:") {
				v := strings.TrimSpace(strings.TrimPrefix(t, "Chipset Model:"))
				if v != "" {
					name = v + " (VideoToolbox)"
					break
				}
			}
		}
	}
	return []GPUDevice{
		{
			ID:        "videotoolbox:0",
			Index:     0,
			Name:      name,
			Vendor:    "apple",
			Backend:   HWVideoToolbox,
			Encoders:  vtEnc,
			Formats:   computeDeviceFormats(vtEnc, false),
			Available: len(vtEnc) > 0,
		},
	}
}

const gpuPolicyNamespace = "transcode_gpus"
const gpuPolicyKey = "policies"

// LoadGPUInventory returns all detected GPUs merged with persisted per-GPU worker policies.
func LoadGPUInventory(ctx context.Context, dbm *db.Manager) GPUInventoryResponse {
	gpus := DetectGPUs(ctx)
	saved := map[string]GPUWorkerPolicy{}
	if dbm != nil {
		var raw string
		if err := dbm.Main.QueryRowContext(
			ctx,
			"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
			gpuPolicyNamespace, gpuPolicyKey,
		).Scan(&raw); err == nil && raw != "" {
			var list []GPUWorkerPolicy
			if json.Unmarshal([]byte(raw), &list) == nil {
				for _, p := range list {
					saved[p.DeviceID] = p
				}
			}
		}
	}

	hasHWGPU := false
	for _, g := range gpus {
		if g.Vendor != "cpu" && g.Available {
			hasHWGPU = true
			break
		}
	}

	policies := make([]GPUWorkerPolicy, 0, len(gpus))
	totalWorkers := 0
	for _, g := range gpus {
		if p, ok := saved[g.ID]; ok {
			if p.MaxWorkers < 1 {
				p.MaxWorkers = 1
			}
			if p.MaxWorkers > 4 {
				p.MaxWorkers = 4
			}
			policies = append(policies, p)
			if p.Enabled && g.Available {
				totalWorkers += p.MaxWorkers
			}
			continue
		}
		// Smart default: enable all available hardware GPUs (1 worker each), or CPU if no HW GPU exists.
		en := (g.Vendor != "cpu" && g.Available) || (!hasHWGPU && g.Vendor == "cpu" && g.Available)
		policies = append(policies, GPUWorkerPolicy{
			DeviceID:   g.ID,
			Enabled:    en,
			MaxWorkers: 1,
		})
		if en {
			totalWorkers++
		}
	}

	return GPUInventoryResponse{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		GPUs:          gpus,
		Policies:      policies,
		Formats:       mergeFormatSupport(gpus),
		TotalWorkers:  totalWorkers,
		DockerSupport: "Debian Trixie runtime with NVIDIA NVENC (multi-GPU) + Intel QSV / AMD VAAPI (/dev/dri) support",
	}
}

// SaveGPUWorkerPolicies validates and persists per-GPU worker enablement and concurrency limits.
func SaveGPUWorkerPolicies(ctx context.Context, dbm *db.Manager, policies []GPUWorkerPolicy) (GPUInventoryResponse, error) {
	if dbm == nil {
		return GPUInventoryResponse{}, fmt.Errorf("database unavailable")
	}
	clean := make([]GPUWorkerPolicy, 0, len(policies))
	seen := map[string]bool{}
	for _, p := range policies {
		id := strings.TrimSpace(p.DeviceID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		w := p.MaxWorkers
		if w < 1 {
			w = 1
		}
		if w > 4 {
			w = 4
		}
		clean = append(clean, GPUWorkerPolicy{
			DeviceID:   id,
			Enabled:    p.Enabled,
			MaxWorkers: w,
		})
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return GPUInventoryResponse{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(
			ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			gpuPolicyNamespace, gpuPolicyKey, string(raw), now,
		)
		return e
	})
	if err != nil {
		return GPUInventoryResponse{}, err
	}
	return LoadGPUInventory(ctx, dbm), nil
}
