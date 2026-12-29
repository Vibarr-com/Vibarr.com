package player

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
)

const (
	iPhoneUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	macUA    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15"
	chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

func src(container, vcodec string, w, h, depth int, acodec string) media.InspectResult {
	r := media.InspectResult{
		Container:       container,
		DurationSeconds: 5400,
		Video:           []media.VideoStream{{Index: 0, Codec: vcodec, PixFmt: "yuv420p", Width: w, Height: h, BitDepth: depth, BitrateBps: 9_000_000}},
	}
	if depth > 8 {
		r.Video[0].PixFmt = "yuv420p10le"
	}
	if acodec != "" {
		r.Audio = []media.AudioStream{{Index: 1, Codec: acodec, Channels: 6, Default: true}}
	}
	return r
}

func safariCaps(quality string) ClientCaps {
	c := ClientCapsFromUserAgent(iPhoneUA)
	c.QualityPreset = quality
	return c
}

func TestDecidePlaybackUserAgentCaps(t *testing.T) {
	for _, ua := range []string{iPhoneUA, macUA, "AppleCoreMedia/1.0.0.22A3354 (iPhone; U; CPU OS 18_0 like Mac OS X; en_us)"} {
		c := ClientCapsFromUserAgent(ua)
		if !c.IsAppleSafari || !c.SupportsHLS || !c.SupportsHEVC || !c.ContainerMP4 {
			t.Fatalf("Apple client not detected for %q: %+v", ua, c)
		}
	}
	c := ClientCapsFromUserAgent(chromeUA)
	if c.IsAppleSafari || c.SupportsHLS || c.SupportsHEVC || !c.ContainerMP4 {
		t.Fatalf("desktop Chrome caps wrong: %+v", c)
	}
}

func TestDecidePlaybackSafariMKVWithDTSIsDirectStream(t *testing.T) {
	d := DecidePlayback(src("matroska,webm", "h264", 1920, 1080, 8, "dts"), safariCaps("auto"), media.DefaultLiveTranscodePolicy())
	if d.Mode != ModeDirectStream || !d.CopyVideo || d.AudioCopy || d.Delivery != DeliveryHLS {
		t.Fatalf("want a direct stream over HLS with AAC audio, got %+v", d)
	}
	if !strings.Contains(d.Reason, "MATROSKA") || !strings.Contains(d.Reason, "DTS") {
		t.Fatalf("reason should name container and audio: %q", d.Reason)
	}
	// HEVC in MKV on Apple keeps the video and tags it hvc1.
	d = DecidePlayback(src("matroska,webm", "hevc", 3840, 2160, 10, "truehd"), safariCaps("auto"), media.DefaultLiveTranscodePolicy())
	if d.Mode != ModeDirectStream || !d.HVC1Tag {
		t.Fatalf("want HEVC direct stream with hvc1 tag, got %+v", d)
	}
}

func TestDecidePlaybackSafariTranscodes(t *testing.T) {
	pol := media.DefaultLiveTranscodePolicy()
	d := DecidePlayback(src("matroska,webm", "vc1", 1920, 1080, 8, "ac3"), safariCaps("auto"), pol)
	if d.Mode != ModeTranscode || d.CopyVideo || d.TargetHeight != 1080 {
		t.Fatalf("VC-1 must transcode, got %+v", d)
	}
	if len(d.VideoCodecs) != 2 || d.VideoCodecs[0] != "hevc" {
		t.Fatalf("Apple clients should prefer HEVC, got %v", d.VideoCodecs)
	}
	hdr := src("matroska,webm", "hevc", 3840, 2160, 10, "eac3")
	hdr.Video[0].HDR = "HDR10"
	hdr.Video[0].BitrateBps = 60_000_000
	d = DecidePlayback(hdr, safariCaps("1080p"), pol)
	if d.Mode != ModeTranscode || d.TargetHeight != 1080 || d.TargetBitrateKbps != 8000 || !d.ToneMap {
		t.Fatalf("4K HDR at 1080p must downscale, cap and tone-map, got %+v", d)
	}
	d = DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 10, "aac"), safariCaps("auto"), pol)
	if d.Mode != ModeTranscode {
		t.Fatalf("10-bit H.264 must transcode, got %+v", d)
	}
	pol.PreferHEVCApple = false
	d = DecidePlayback(src("matroska,webm", "mpeg2video", 720, 480, 8, "mp2"), safariCaps("auto"), pol)
	if d.Mode != ModeTranscode || len(d.VideoCodecs) != 1 || d.VideoCodecs[0] != "h264" {
		t.Fatalf("MPEG-2 must transcode to H.264 when HEVC is not preferred, got %+v", d)
	}
}

func TestDecidePlaybackSafariMP4IsDirectPlay(t *testing.T) {
	d := DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 8, "aac"), safariCaps("auto"), media.DefaultLiveTranscodePolicy())
	if d.Mode != ModeDirectPlay || d.Delivery != DeliveryFile {
		t.Fatalf("want direct play, got %+v", d)
	}
	// Apple decodes AC-3 natively.
	d = DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 8, "eac3"), safariCaps("original"), media.DefaultLiveTranscodePolicy())
	if d.Mode != ModeDirectPlay {
		t.Fatalf("want direct play for E-AC-3 on Apple, got %+v", d)
	}
}

func TestDecidePlaybackChromeAndPolicy(t *testing.T) {
	chrome := ClientCapsFromUserAgent(chromeUA)
	pol := media.DefaultLiveTranscodePolicy()
	d := DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 8, "ac3"), chrome, pol)
	if d.Mode != ModeDirectStream || d.Delivery != DeliveryFMP4 {
		t.Fatalf("Chrome cannot decode AC-3: want a direct stream over fMP4, got %+v", d)
	}
	d = DecidePlayback(src("matroska,webm", "hevc", 1920, 1080, 10, "aac"), chrome, pol)
	if d.Mode != ModeTranscode || d.VideoCodecs[0] != "h264" || !d.AudioCopy {
		t.Fatalf("HEVC on Chrome must transcode to H.264 and keep AAC, got %+v", d)
	}

	off := pol
	off.Enabled = false
	if d := DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 8, "aac"), safariCaps("480p"), off); d.Mode != ModeDirectPlay {
		t.Fatalf("with transcoding off a compatible file still plays directly, got %+v", d)
	}
	if d := DecidePlayback(src("matroska,webm", "h264", 1920, 1080, 8, "dts"), safariCaps("auto"), off); d.Mode != ModeUnavailable {
		t.Fatalf("with transcoding off an MKV is unavailable, got %+v", d)
	}

	remux := pol
	remux.HWMode = media.LiveHWRemuxOnly
	if d := DecidePlayback(src("matroska,webm", "h264", 1920, 1080, 8, "dts"), safariCaps("auto"), remux); d.Mode != ModeDirectStream {
		t.Fatalf("remux only still allows a direct stream, got %+v", d)
	}
	if d := DecidePlayback(src("matroska,webm", "vc1", 1920, 1080, 8, "dts"), safariCaps("auto"), remux); d.Mode != ModeUnavailable {
		t.Fatalf("remux only refuses a full transcode, got %+v", d)
	}

	capped := pol
	capped.DefaultMaxBitrateKbps = 4000
	if d := DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 8, "aac"), safariCaps("auto"), capped); d.Mode != ModeTranscode || d.TargetHeight != 720 || d.TargetBitrateKbps != 4000 {
		t.Fatalf("auto quality must honour the default bitrate cap, got %+v", d)
	}
	if d := DecidePlayback(src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1920, 1080, 8, "aac"), safariCaps("original"), capped); d.Mode != ModeDirectPlay {
		t.Fatalf("original quality ignores the bitrate cap, got %+v", d)
	}
	if d := DecidePlayback(media.InspectResult{Container: "matroska"}, safariCaps(""), pol); d.Mode != ModeUnavailable {
		t.Fatalf("a file without video is unavailable, got %+v", d)
	}
	opts := QualityOptions(src("matroska,webm", "h264", 1280, 720, 8, "aac"))
	for _, o := range opts {
		if o.ID == "1080p" && o.Available {
			t.Fatal("1080p must not be offered for a 720p source")
		}
		if o.ID == "720p" && !o.Available {
			t.Fatal("720p must be offered for a 720p source")
		}
	}
}

func liveArgsFor(t *testing.T, d PlaybackDecision, s media.InspectResult, w media.AssignedWorker) LiveArgs {
	t.Helper()
	base := t.TempDir()
	if abs, err := filepath.Abs(base); err == nil {
		base = abs
	}
	return LiveArgs{
		InPath: filepath.Join(base, "in.mkv"), OutDir: filepath.Join(base, "out"),
		Source: s, Decision: d, Worker: w, Policy: media.DefaultLiveTranscodePolicy(), StartS: 42.5,
	}
}

func joined(args []string) string { return " " + strings.Join(args, " ") + " " }

func TestLiveTranscodeArgBuilders(t *testing.T) {
	s := src("matroska,webm", "vc1", 3840, 2160, 10, "dts")
	s.Video[0].HDR = "HDR10"
	d := DecidePlayback(s, safariCaps("1080p"), media.DefaultLiveTranscodePolicy())
	gpu := func(backend media.HWFamily, path string, idx int) media.AssignedWorker {
		return media.AssignedWorker{Device: media.GPUDevice{ID: "gpu", Backend: backend, DevicePath: path, Index: idx}, Codec: "h264"}
	}
	cases := []struct {
		name string
		w    media.AssignedWorker
		want []string
	}{
		{"nvenc", gpu(media.HWNVENC, "1", 1), []string{" -c:v h264_nvenc ", " -gpu 1 "}},
		{"qsv", gpu(media.HWQSV, "/dev/dri/renderD129", 0), []string{" -init_hw_device qsv=hw,child_device=/dev/dri/renderD129 -filter_hw_device hw ", " -c:v h264_qsv "}},
		{"vaapi", gpu(media.HWVAAPI, "/dev/dri/renderD128", 0), []string{" -vaapi_device /dev/dri/renderD128 ", "format=nv12,hwupload ", " -c:v h264_vaapi "}},
		{"videotoolbox", gpu(media.HWVideoToolbox, "", 0), []string{" -c:v h264_videotoolbox ", " -realtime 1 "}},
		{"software", media.AssignedWorker{Device: media.GPUDevice{ID: "cpu:0", Backend: media.HWSoftware}, IsCPU: true, Codec: "h264"}, []string{" -c:v libx264 ", " -preset veryfast "}},
	}
	for _, c := range cases {
		a := liveArgsFor(t, d, s, c.w)
		a.ToneMapFilter = true
		args, err := BuildHLSArgs(a)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		j := joined(args)
		for _, want := range append(c.want,
			" -ss 42.500 -protocol_whitelist file -f matroska -i file:",
			" -map 0:0 -map 0:1 ", "scale=-2:1080", "tonemap=tonemap=hable",
			" -maxrate 8000k ", " -force_key_frames expr:gte(t,n_forced*4) ",
			" -af aresample=async=1:first_pts=0 -c:a aac -ac 2 -b:a 192k -ar 48000 ",
			" -f hls -hls_time 4 -hls_list_size 0 -hls_playlist_type event -hls_flags independent_segments+temp_file -hls_segment_type fmp4 -hls_fmp4_init_filename init.mp4 ",
			"seg_%05d.m4s ", "index.m3u8 ",
		) {
			if !strings.Contains(j, want) {
				t.Fatalf("%s: missing %q in %v", c.name, want, args)
			}
		}
		if strings.Index(j, " -ss ") > strings.Index(j, " -i ") {
			t.Fatalf("%s: -ss must come before -i for a fast seek", c.name)
		}
	}

	// Without the zscale filter the output is still forced to 8-bit.
	a := liveArgsFor(t, d, s, cases[4].w)
	args, _ := BuildHLSArgs(a)
	if j := joined(args); strings.Contains(j, "tonemap") || !strings.Contains(j, "format=yuv420p") {
		t.Fatalf("fallback without zscale is wrong: %v", args)
	}

	// HEVC encodes use fMP4 segments with an init segment and the hvc1 tag.
	hv := liveArgsFor(t, d, s, media.AssignedWorker{Device: media.GPUDevice{Backend: media.HWVideoToolbox}, Codec: "hevc"})
	args, err := BuildHLSArgs(hv)
	if err != nil {
		t.Fatal(err)
	}
	if j := joined(args); !strings.Contains(j, " -hls_segment_type fmp4 -hls_fmp4_init_filename init.mp4 ") || !strings.Contains(j, "seg_%05d.m4s ") || !strings.Contains(j, " -tag:v hvc1 ") {
		t.Fatalf("HEVC HLS args wrong: %v", args)
	}

	// A CPU worker never encodes above 1080p.
	s.Video[0].BitrateBps = 60_000_000
	big := DecidePlayback(s, safariCaps("original"), media.DefaultLiveTranscodePolicy())
	args, _ = BuildFMP4Args(liveArgsFor(t, big, s, cases[4].w))
	if j := joined(args); !strings.Contains(j, "scale=-2:1080") || !strings.Contains(j, " -maxrate 10000k ") {
		t.Fatalf("CPU 4K transcode must be capped to 1080p: %v", args)
	}
}

func TestLiveTranscodeRemuxAndFMP4Args(t *testing.T) {
	s := src("matroska,webm", "h264", 1920, 1080, 8, "truehd")
	d := DecidePlayback(s, safariCaps("auto"), media.DefaultLiveTranscodePolicy())
	args, err := BuildHLSArgs(liveArgsFor(t, d, s, media.AssignedWorker{}))
	if err != nil {
		t.Fatal(err)
	}
	j := joined(args)
	if !strings.Contains(j, " -c:v copy ") || strings.Contains(j, "-vf") || strings.Contains(j, "-force_key_frames") || !strings.Contains(j, " -c:a aac -ac 2 -b:a 192k ") {
		t.Fatalf("remux args wrong: %v", args)
	}
	hs := src("matroska,webm", "hevc", 3840, 2160, 10, "aac")
	hd := DecidePlayback(hs, safariCaps("auto"), media.DefaultLiveTranscodePolicy())
	args, _ = BuildHLSArgs(liveArgsFor(t, hd, hs, media.AssignedWorker{}))
	if j := joined(args); !strings.Contains(j, " -c:v copy -tag:v hvc1 ") || !strings.Contains(j, " -c:a copy ") || !strings.Contains(j, " -hls_segment_type fmp4 ") {
		t.Fatalf("HEVC remux must copy into fMP4 segments with hvc1: %v", args)
	}
	args, err = BuildFMP4Args(liveArgsFor(t, d, s, media.AssignedWorker{}))
	if err != nil {
		t.Fatal(err)
	}
	if j := joined(args); !strings.HasSuffix(j, " -movflags frag_keyframe+empty_moov+default_base_moof -f mp4 pipe:1 ") {
		t.Fatalf("fMP4 output args wrong: %v", args)
	}

	bad := liveArgsFor(t, d, s, media.AssignedWorker{})
	bad.InPath = "relative/in.mkv"
	if _, err := BuildHLSArgs(bad); err == nil {
		t.Fatal("relative input path accepted")
	}
	bad = liveArgsFor(t, d, s, media.AssignedWorker{})
	bad.InPath = filepath.Join(filepath.Dir(bad.InPath), "in.wmv")
	if _, err := BuildHLSArgs(bad); err == nil {
		t.Fatal("unsupported container accepted")
	}
	bad = liveArgsFor(t, d, s, media.AssignedWorker{})
	bad.OutDir += "/../escape"
	if _, err := BuildHLSArgs(bad); err == nil {
		t.Fatal("unclean output folder accepted")
	}
	td := DecidePlayback(src("matroska,webm", "vc1", 1920, 1080, 8, "dts"), safariCaps("auto"), media.DefaultLiveTranscodePolicy())
	vaapi := liveArgsFor(t, td, s, media.AssignedWorker{Device: media.GPUDevice{Backend: media.HWVAAPI, DevicePath: "/dev/sda"}, Codec: "h264"})
	if _, err := BuildHLSArgs(vaapi); err == nil {
		t.Fatal("a non render-node VAAPI device was accepted")
	}
	td.AudioStream = 7
	if _, err := BuildHLSArgs(liveArgsFor(t, td, s, media.AssignedWorker{Device: media.GPUDevice{Backend: media.HWSoftware}, IsCPU: true, Codec: "h264"})); err == nil {
		t.Fatal("an audio stream missing from the source was accepted")
	}
}

func TestHLSSegmentNameValidation(t *testing.T) {
	good := []string{"init.mp4", "seg_00000.ts", "seg_01234.m4s", "seg_99999.ts"}
	bad := []string{"", "index.m3u8", "../index.m3u8", "seg_1.ts", "seg_000001.ts", "SEG_00001.TS", "seg_00001.ts/../../etc/passwd",
		"..%2fseg_00001.ts", "seg_00001.mp4", "seg_00001.ts\x00", "/seg_00001.ts", `..\seg_00001.ts`, "init.mp4.tmp", "seg_00001.ts.tmp"}
	for _, n := range good {
		if !ValidSegmentName(n) {
			t.Errorf("valid segment rejected: %q", n)
		}
	}
	for _, n := range bad {
		if ValidSegmentName(n) {
			t.Errorf("unsafe segment accepted: %q", n)
		}
	}
	raw := "#EXTM3U\n#EXT-X-MAP:URI=\"/tmp/vibarr-hls-x/init.mp4\"\n#EXTINF:4.0,\n/tmp/vibarr-hls-x/seg_00000.m4s\n#EXTINF:4.0,\n../../secret.txt\n"
	got := string(sanitizePlaylist([]byte(raw), 0))
	if strings.Contains(got, "/tmp") || strings.Contains(got, "secret") || !strings.Contains(got, "URI=\"init.mp4\"") || !strings.Contains(got, "\nseg_00000.m4s\n") {
		t.Fatalf("playlist not sanitised: %q", got)
	}
}

// fakeFFmpeg writes a script that imitates ffmpeg: for HLS output it writes a playlist and one
// segment and then waits; for pipe output it prints a few bytes; with fail it exits at once.
func fakeFFmpeg(t *testing.T, fail bool) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in needs a POSIX shell")
	}
	script := `#!/bin/sh
for a; do last="$a"; done
if [ "$last" = "pipe:1" ]; then printf 'ftypisom-fake-fragment'; exit 0; fi
dir=$(dirname "$last")
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.000000,\n%s/seg_00000.ts\n' "$dir" > "$dir/index.m3u8"
printf 'segment' > "$dir/seg_00000.ts"
exec sleep 30
`
	if fail {
		script = "#!/bin/sh\necho 'Invalid data found when processing input' >&2\nexit 1\n"
	}
	p := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func newTestManager(t *testing.T, bin string) (*LiveTranscodeManager, string) {
	t.Helper()
	base := t.TempDir()
	m := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir: base, FFmpegPath: bin, IdleTimeout: time.Hour, ReapInterval: time.Hour, StartTimeout: 5 * time.Second,
		MaxPerUser: 2, MaxSessions: 3,
		Inventory: func(context.Context) []media.GPUDevice {
			return []media.GPUDevice{{ID: "cpu:0", Vendor: "cpu", Backend: media.HWSoftware, Available: true, Formats: media.FormatSupport{H264: "software"}}}
		},
		ToneMap: func(context.Context) bool { return false },
	})
	t.Cleanup(m.Shutdown)
	return m, base
}

func startReq(t *testing.T, user int64, name, vcodec string) LiveStartRequest {
	t.Helper()
	s := src("matroska,webm", vcodec, 1920, 1080, 8, "dts")
	in, err := filepath.Abs(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	pol := media.DefaultLiveTranscodePolicy()
	return LiveStartRequest{UserID: user, Username: "viewer", AbsPath: in, RelPath: "Movies/" + name, Source: s,
		Decision: DecidePlayback(s, safariCaps("auto"), pol), Policy: pol}
}

func TestHLSSessionLifecycleAndOwnership(t *testing.T) {
	m, base := newTestManager(t, fakeFFmpeg(t, false))
	info, err := m.StartHLS(context.Background(), startReq(t, 7, "a.mkv", "vc1"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode != ModeTranscode || info.WorkerBackend != "software" || info.Codec != "h264" || info.PlaylistURL != "/api/v1/player/hls/"+info.ID+"/index.m3u8" {
		t.Fatalf("unexpected session info %+v", info)
	}
	dir := filepath.Join(base, "vibarr-hls-"+info.ID)
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("session folder must exist with 0700, got %v %v", fi, err)
	}
	if snap := m.Balancer().Snapshot(); snap.CPUActive != 1 {
		t.Fatalf("transcode must hold a CPU slot, got %+v", snap)
	}

	if _, err := m.ServeHLSPlaylist(info.ID, 8); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("another user must not read the playlist, got %v", err)
	}
	pl, err := m.ServeHLSPlaylist(info.ID, 7)
	if err != nil || strings.Contains(string(pl), base) || !strings.Contains(string(pl), "\nseg_00000.ts\n") {
		t.Fatalf("playlist wrong or leaks the folder: %q %v", pl, err)
	}
	if _, _, err := m.ServeHLSSegment(info.ID, 7, "../index.m3u8"); !errors.Is(err, ErrInvalidSegmentName) {
		t.Fatalf("traversal must be rejected, got %v", err)
	}
	if _, _, err := m.ServeHLSSegment(info.ID, 8, "seg_00000.ts"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("another user must not read segments, got %v", err)
	}
	f, _, err := m.ServeHLSSegment(info.ID, 7, "seg_00000.ts")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(f)
	f.Close()
	if string(body) != "segment" {
		t.Fatalf("segment body %q", body)
	}
	if _, _, err := m.ServeHLSSegment(info.ID, 7, "seg_00001.ts"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing segment should be not found, got %v", err)
	}
	if _, err := m.ServeHLSPlaylist("../../etc", 7); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("bad id must be rejected, got %v", err)
	}

	if err := m.StopSession(info.ID, 8); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("another user must not stop the session, got %v", err)
	}
	if err := m.StopSession(info.ID, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("session folder must be removed, got %v", err)
	}
	if n := len(m.ListActiveSessions()); n != 0 {
		t.Fatalf("no session should remain, got %d", n)
	}
	if snap := m.Balancer().Snapshot(); snap.TotalActive != 0 {
		t.Fatalf("worker slot leaked: %+v", snap)
	}
}

func TestHLSSessionCapsReplaceAndReaper(t *testing.T) {
	m, base := newTestManager(t, fakeFFmpeg(t, false))
	first, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "h264"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Mode != ModeDirectStream || first.WorkerBackend != "copy" {
		t.Fatalf("want a stream copy, got %+v", first)
	}
	if _, err := m.StartHLS(context.Background(), startReq(t, 1, "b.mkv", "h264")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartHLS(context.Background(), startReq(t, 1, "c.mkv", "h264")); !errors.Is(err, ErrTooManyUserSessions) {
		t.Fatalf("want the per-user cap, got %v", err)
	}
	if _, err := m.StartHLS(context.Background(), startReq(t, 2, "d.mkv", "h264")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartHLS(context.Background(), startReq(t, 3, "e.mkv", "h264")); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("want the global cap, got %v", err)
	}

	// A seek in the same file replaces the user's earlier session instead of counting against the cap.
	seek := startReq(t, 2, "d.mkv", "h264")
	for _, s := range m.ListActiveSessions() {
		if s.UserID == 2 {
			m.mu.Lock()
			seek.AbsPath = m.sessions[s.ID].absPath
			m.mu.Unlock()
		}
	}
	seek.StartS = 600
	again, err := m.StartHLS(context.Background(), seek)
	if err != nil {
		t.Fatal(err)
	}
	user2 := 0
	for _, s := range m.ListActiveSessions() {
		if s.UserID == 2 {
			user2++
			if s.ID != again.ID || s.StartS != 600 {
				t.Fatalf("old session should be replaced, got %+v", s)
			}
		}
	}
	if user2 != 1 {
		t.Fatalf("want one session for user 2, got %d", user2)
	}

	m.cfg.IdleTimeout = 50 * time.Millisecond
	time.Sleep(120 * time.Millisecond)
	if n := m.ReapIdle(); n != 3 {
		t.Fatalf("want 3 idle sessions reaped, got %d", n)
	}
	entries, _ := os.ReadDir(base)
	if len(entries) != 0 {
		t.Fatalf("session folders left behind: %v", entries)
	}
}

func TestHLSStartFailureCleansUp(t *testing.T) {
	m, base := newTestManager(t, fakeFFmpeg(t, true))
	if _, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "vc1")); !errors.Is(err, ErrLiveProcessFailed) {
		t.Fatalf("want a process failure, got %v", err)
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Fatalf("failed start left folders: %v", entries)
	}
	if snap := m.Balancer().Snapshot(); snap.TotalActive != 0 {
		t.Fatalf("failed start leaked a worker slot: %+v", snap)
	}
	var buf bytes.Buffer
	if err := m.StreamFMP4(context.Background(), &buf, startReq(t, 1, "a.mkv", "vc1")); !errors.Is(err, ErrLiveProcessFailed) || buf.Len() != 0 {
		t.Fatalf("a failed fMP4 stream must write nothing and report an error, got %v (%d bytes)", err, buf.Len())
	}
}

func TestHLSShutdownStopsEverything(t *testing.T) {
	m, base := newTestManager(t, fakeFFmpeg(t, false))
	if _, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "vc1")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartHLS(context.Background(), startReq(t, 2, "b.mkv", "h264")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := m.StreamFMP4(context.Background(), &buf, startReq(t, 3, "c.mkv", "vc1")); err != nil || !strings.HasPrefix(buf.String(), "ftyp") {
		t.Fatalf("fMP4 stream failed: %v %q", err, buf.String())
	}
	done := make(chan struct{})
	go func() { m.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("shutdown hung")
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Fatalf("shutdown left folders: %v", entries)
	}
	if n := len(m.ListActiveSessions()); n != 0 {
		t.Fatalf("shutdown left %d sessions", n)
	}
	if snap := m.Balancer().Snapshot(); snap.TotalActive != 0 {
		t.Fatalf("shutdown leaked worker slots: %+v", snap)
	}
	if _, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "h264")); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("want closed after shutdown, got %v", err)
	}
}

func TestHLSStaleFolderCleanup(t *testing.T) {
	base := t.TempDir()
	stale := filepath.Join(base, "vibarr-hls-0123456789abcdef0123456789abcdef")
	fresh := filepath.Join(base, "vibarr-hls-fedcba9876543210fedcba9876543210")
	other := filepath.Join(base, "vibarr-hls-not-ours")
	for _, d := range []string{stale, fresh, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(stale, old, old)
	_ = os.Chtimes(other, old, old)
	cleanStaleHLSDirs(base, 30*time.Minute)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale session folder was kept")
	}
	for _, d := range []string{fresh, other} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s must be kept: %v", d, err)
		}
	}
}

// makeSample writes a short test clip with lavfi sources; it skips when ffmpeg is missing.
func makeSample(t *testing.T, name string, codecArgs ...string) string {
	t.Helper()
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	out, _ := filepath.Abs(filepath.Join(t.TempDir(), name))
	args := append([]string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=25:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6"}, codecArgs...)
	args = append(args, "-y", out)
	if b, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
		t.Skipf("could not make sample: %v %s", err, b)
	}
	return out
}

func realRequest(t *testing.T, path string, caps ClientCaps, pol media.LiveTranscodePolicy) LiveStartRequest {
	t.Helper()
	ir, err := media.InspectFile(context.Background(), path, filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	return LiveStartRequest{UserID: 1, AbsPath: path, RelPath: filepath.Base(path), Source: ir, Decision: DecidePlayback(ir, caps, pol), Policy: pol}
}

func TestLiveTranscodeRealFFmpegHLSAndFMP4(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	remuxSrc := makeSample(t, "remux.mkv", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "flac")
	encSrc := makeSample(t, "legacy.mkv", "-c:v", "mpeg2video", "-q:v", "5", "-c:a", "mp2")

	base := t.TempDir()
	pol := media.DefaultLiveTranscodePolicy()
	pol.HWMode = media.LiveHWCPUOnly
	pol.CPUPreset = "ultrafast"
	m := NewLiveTranscodeManager(LiveManagerConfig{BaseDir: base, IdleTimeout: time.Hour, ReapInterval: time.Hour, StartTimeout: 20 * time.Second})
	t.Cleanup(m.Shutdown)

	req := realRequest(t, remuxSrc, safariCaps("auto"), pol)
	if req.Decision.Mode != ModeDirectStream {
		t.Fatalf("H.264 + FLAC in MKV should direct stream, got %+v", req.Decision)
	}
	info, err := m.StartHLS(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := m.ServeHLSPlaylist(info.ID, 1)
	if err != nil || !strings.Contains(string(pl), "seg_00000.m4s") || !strings.Contains(string(pl), `URI="init.mp4"`) || strings.Contains(string(pl), base) {
		t.Fatalf("playlist: %q %v", pl, err)
	}
	initF, initFI, err := m.ServeHLSSegment(info.ID, 1, "init.mp4")
	if err != nil || initFI.Size() == 0 {
		t.Fatalf("init segment: %v", err)
	}
	initHead := make([]byte, 32)
	_, _ = initF.Read(initHead)
	initF.Close()
	if !bytes.Contains(initHead, []byte("ftyp")) {
		t.Fatalf("init segment is not fMP4 (head %x)", initHead[:12])
	}
	f, fi, err := m.ServeHLSSegment(info.ID, 1, "seg_00000.m4s")
	if err != nil || fi.Size() == 0 {
		t.Fatalf("first segment: %v", err)
	}
	head := make([]byte, 64)
	_, _ = f.Read(head)
	f.Close()
	if !bytes.Contains(head, []byte("moof")) && !bytes.Contains(head, []byte("styp")) {
		t.Fatalf("segment is not fMP4 (head %x)", head[:16])
	}
	if err := m.StopSession(info.ID, 1); err != nil {
		t.Fatal(err)
	}

	req = realRequest(t, encSrc, safariCaps("auto"), pol)
	if req.Decision.Mode != ModeTranscode {
		t.Fatalf("MPEG-2 should transcode, got %+v", req.Decision)
	}
	req.StartS = 1
	var buf bytes.Buffer
	if err := m.StreamFMP4(context.Background(), &buf, req); err != nil {
		t.Fatal(err)
	}
	if buf.Len() < 1024 || !bytes.Contains(buf.Bytes()[:64], []byte("ftyp")) || !bytes.Contains(buf.Bytes(), []byte("moof")) {
		t.Fatalf("not a fragmented MP4 (%d bytes)", buf.Len())
	}
	if snap := m.Balancer().Snapshot(); snap.TotalActive != 0 {
		t.Fatalf("worker slot leaked: %+v", snap)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.StreamFMP4(ctx, io.Discard, req); err == nil {
		t.Log("cancelled stream ended cleanly")
	}
	if n := len(m.ListActiveSessions()); n != 0 {
		t.Fatalf("cancelled stream left %d sessions", n)
	}
}

func TestDecidePlaybackSelectsPreferredLanguageOverForeignDefault(t *testing.T) {
	src := media.InspectResult{
		Container: "matroska,webm",
		Video: []media.VideoStream{
			{Index: 0, Codec: "h264", Width: 1920, Height: 1080, Default: true},
		},
		Audio: []media.AudioStream{
			{Index: 1, Codec: "eac3", Channels: 2, Language: "por", Default: true},
			{Index: 2, Codec: "eac3", Channels: 2, Language: "eng", Default: false},
			{Index: 3, Codec: "aac", Channels: 2, Language: "eng", Title: "Director Commentary", Default: false},
		},
	}
	policy := media.DefaultLiveTranscodePolicy()
	enCaps := ClientCaps{ContainerMP4: true, PreferredAudioLang: "en"}
	dEN := DecidePlayback(src, enCaps, policy)
	if dEN.AudioStream != 2 {
		t.Fatalf("expected English track index 2 (skipping Portuguese default and commentary), got %d", dEN.AudioStream)
	}

	ptCaps := ClientCaps{ContainerMP4: true, PreferredAudioLang: "pt-BR"}
	dPT := DecidePlayback(src, ptCaps, policy)
	if dPT.AudioStream != 1 {
		t.Fatalf("expected Portuguese track index 1 for pt-BR viewer, got %d", dPT.AudioStream)
	}

	// MP4 with foreign track 0 and English track 2 must remux rather than direct-play track 0.
	mp4Src := src
	mp4Src.Container = "mov,mp4,m4a,3gp,3g2,mj2"
	mp4Src.Audio[0].Codec = "aac"
	mp4Src.Audio[1].Codec = "aac"
	dMP4 := DecidePlayback(mp4Src, enCaps, policy)
	if dMP4.AudioStream != 2 || dMP4.Mode != ModeDirectStream {
		t.Fatalf("expected direct_stream selecting English track 2 on dual-audio MP4, got mode=%s audio=%d", dMP4.Mode, dMP4.AudioStream)
	}
}

func TestSanitizePlaylistInjectsStartAtZeroForEventHLS(t *testing.T) {
	raw := []byte("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXTINF:4.0,\nseg_00000.m4s\n")
	got := string(sanitizePlaylist(raw, 0))
	if !strings.Contains(got, "#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES\n") {
		t.Fatalf("expected EXT-X-START=0.01 tag in sanitized EVENT playlist, got:\n%s", got)
	}
}
