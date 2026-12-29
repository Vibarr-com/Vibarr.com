package player

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
)

type ffprobePackets struct {
	Packets []struct {
		CodecType    string `json:"codec_type"`
		PTSTime      string `json:"pts_time"`
		DurationTime string `json:"duration_time"`
	} `json:"packets"`
}

func probeCombinedFMP4Segment(t *testing.T, ffprobeBin, initPath, segPath string) (vStart, vDur, aStart, aDur float64) {
	t.Helper()
	initB, err := os.ReadFile(initPath)
	if err != nil {
		t.Fatalf("read init.mp4: %v", err)
	}
	segB, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(segPath), err)
	}
	combo := filepath.Join(t.TempDir(), "combo.mp4")
	if err := os.WriteFile(combo, append(initB, segB...), 0o600); err != nil {
		t.Fatalf("write combo: %v", err)
	}
	out, err := exec.Command(ffprobeBin, "-v", "error", "-show_entries", "packet=codec_type,pts_time,duration_time", "-of", "json", combo).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", filepath.Base(segPath), err)
	}
	var pkts ffprobePackets
	if err := json.Unmarshal(out, &pkts); err != nil {
		t.Fatalf("parse ffprobe json: %v", err)
	}
	vMin, vMax := math.MaxFloat64, -1.0
	aMin, aMax := math.MaxFloat64, -1.0
	for _, p := range pkts.Packets {
		pts, err := strconv.ParseFloat(p.PTSTime, 64)
		if err != nil {
			continue
		}
		dur, _ := strconv.ParseFloat(p.DurationTime, 64)
		end := pts + dur
		switch p.CodecType {
		case "video":
			if pts < vMin {
				vMin = pts
			}
			if end > vMax {
				vMax = end
			}
		case "audio":
			if pts < aMin {
				aMin = pts
			}
			if end > aMax {
				aMax = end
			}
		}
	}
	if vMax < 0 || aMax < 0 {
		t.Fatalf("%s missing video or audio packets", filepath.Base(segPath))
	}
	return vMin, vMax - vMin, aMin, aMax - aMin
}

func TestRealFFmpegFMP4HLSContinuityAcrossCodecs(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}

	tmp := t.TempDir()
	cases := []struct {
		name        string
		ffmpegInput []string
		outExt      string
		wantCopy    bool
		caps        ClientCaps
	}{
		{
			name:   "h264_eac3_mkv_remux",
			outExt: ".mkv",
			ffmpegInput: []string{
				"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=20",
				"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=20",
				"-c:v", "libx264", "-g", "48", "-keyint_min", "48", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
				"-c:a", "eac3", "-ac", "2", "-b:a", "192k",
			},
			wantCopy: true,
			caps:     safariCaps("auto"),
		},
		{
			name:   "h264_aac_mkv_copy",
			outExt: ".mkv",
			ffmpegInput: []string{
				"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=20",
				"-f", "lavfi", "-i", "sine=frequency=523:sample_rate=48000:duration=20",
				"-c:v", "libx264", "-g", "48", "-keyint_min", "48", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
				"-c:a", "aac", "-ac", "2", "-b:a", "128k",
			},
			wantCopy: true,
			caps:     safariCaps("auto"),
		},
		{
			name:   "h264_eac3_nonzero_pts_offset",
			outExt: ".mkv",
			ffmpegInput: []string{
				"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=16",
				"-f", "lavfi", "-i", "sine=frequency=330:sample_rate=48000:duration=16",
				"-output_ts_offset", "3.5",
				"-c:v", "libx264", "-g", "48", "-keyint_min", "48", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
				"-c:a", "eac3", "-ac", "2", "-b:a", "192k",
			},
			wantCopy: true,
			caps:     safariCaps("auto"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inPath := filepath.Join(tmp, tc.name+tc.outExt)
			genArgs := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, tc.ffmpegInput...)
			genArgs = append(genArgs, inPath)
			if out, err := exec.Command(ffmpegBin, genArgs...).CombinedOutput(); err != nil {
				t.Fatalf("generate test clip: %v (%s)", err, string(out))
			}

			ir, err := media.InspectFile(context.Background(), inPath, filepath.Base(inPath))
			if err != nil {
				t.Fatalf("inspect clip: %v", err)
			}
			pol := media.DefaultLiveTranscodePolicy()
			d := DecidePlayback(ir, tc.caps, pol)
			if tc.wantCopy && !d.CopyVideo {
				t.Fatalf("expected CopyVideo=true, got %+v", d)
			}

			baseDir := t.TempDir()
			mgr := NewLiveTranscodeManager(LiveManagerConfig{
				BaseDir:      baseDir,
				FFmpegPath:   ffmpegBin,
				StartTimeout: 20 * time.Second,
				Inventory:    func(context.Context) []media.GPUDevice { return nil },
				ToneMap:      func(context.Context) bool { return false },
			})
			defer mgr.Shutdown()

			info, err := mgr.StartHLS(context.Background(), LiveStartRequest{
				UserID:   1,
				Username: "tester",
				AbsPath:  inPath,
				RelPath:  filepath.Base(inPath),
				Source:   ir,
				Decision: d,
				Policy:   pol,
			})
			if err != nil {
				t.Fatalf("StartHLS failed: %v", err)
			}

			// Wait up to 8s for ffmpeg to finish writing all segments (#EXT-X-ENDLIST).
			var plText string
			deadline := time.Now().Add(8 * time.Second)
			for time.Now().Before(deadline) {
				pl, perr := mgr.ServeHLSPlaylist(info.ID, 1)
				if perr == nil && strings.Contains(string(pl), "#EXT-X-ENDLIST") {
					plText = string(pl)
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if plText == "" {
				t.Fatalf("playlist never reached #EXT-X-ENDLIST")
			}
			if !strings.Contains(plText, "#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES") {
				t.Fatalf("missing EXT-X-START tag:\n%s", plText)
			}
			if !strings.Contains(plText, `#EXT-X-MAP:URI="init.mp4"`) {
				t.Fatalf("missing fMP4 init.mp4 map:\n%s", plText)
			}

			sessDir := filepath.Join(baseDir, "vibarr-hls-"+info.ID)
			initPath := filepath.Join(sessDir, "init.mp4")

			var segNames []string
			for _, line := range strings.Split(plText, "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "seg_") && strings.HasSuffix(line, ".m4s") {
					segNames = append(segNames, line)
				}
			}
			if len(segNames) < 3 {
				t.Fatalf("expected >= 3 segments, got %d (%v)", len(segNames), segNames)
			}

			var prevVEnd, prevAEnd float64
			for i, name := range segNames {
				vs, vd, as, ad := probeCombinedFMP4Segment(t, ffprobeBin, initPath, filepath.Join(sessDir, name))
				if i == 0 {
					// First segment must start near 0.0 (not 1.48s MPEG-TS offset or 3.5s raw PTS).
					if vs > 0.25 || as > 0.25 {
						t.Fatalf("%s starts too late: video=%.3fs audio=%.3fs", name, vs, as)
					}
				} else {
					// Zero-gap A/V continuity across segment boundaries.
					vGap := math.Abs(vs - prevVEnd)
					aGap := math.Abs(as - prevAEnd)
					if vGap > 0.15 {
						t.Fatalf("%s video discontinuity gap=%.3fs (prevEnd=%.3f curStart=%.3f)", name, vGap, prevVEnd, vs)
					}
					if aGap > 0.15 {
						t.Fatalf("%s audio discontinuity gap=%.3fs (prevEnd=%.3f curStart=%.3f)", name, aGap, prevAEnd, as)
					}
				}
				if math.Abs(vd-ad) > 0.25 {
					t.Fatalf("%s A/V duration drift too wide: video=%.3fs audio=%.3fs", name, vd, ad)
				}
				prevVEnd = vs + vd
				prevAEnd = as + ad
			}
		})
	}
}

func TestAudioLanguageWordBoundariesAndUntaggedFallback(t *testing.T) {
	// "Dolby Digital" contains "ita" as a substring and "Normal" contains "nor" — neither may false-match!
	srcDolby := media.InspectResult{
		Container: "matroska,webm",
		Video:     []media.VideoStream{{Index: 0, Codec: "h264", Width: 1920, Height: 1080, Default: true}},
		Audio: []media.AudioStream{
			{Index: 1, Codec: "eac3", Channels: 6, Language: "eng", Title: "Dolby Digital 5.1", Default: true},
			{Index: 2, Codec: "aac", Channels: 2, Language: "ita", Title: "Italian", Default: false},
		},
	}
	dIT := DecidePlayback(srcDolby, ClientCaps{ContainerMP4: true, PreferredAudioLang: "it"}, media.DefaultLiveTranscodePolicy())
	if dIT.AudioStream != 2 {
		t.Fatalf("expected Italian track 2 (not Dolby Digital false match on track 1), got %d", dIT.AudioStream)
	}

	// DUAL release where foreign dub is tagged ger+default while English track is untagged/und.
	srcDualUnd := media.InspectResult{
		Container: "matroska,webm",
		Video:     []media.VideoStream{{Index: 0, Codec: "h264", Width: 1920, Height: 1080, Default: true}},
		Audio: []media.AudioStream{
			{Index: 1, Codec: "ac3", Channels: 6, Language: "ger", Title: "German", Default: true},
			{Index: 2, Codec: "eac3", Channels: 6, Language: "und", Title: "Normal 5.1", Default: false},
		},
	}
	dEN := DecidePlayback(srcDualUnd, ClientCaps{ContainerMP4: true, PreferredAudioLang: "en"}, media.DefaultLiveTranscodePolicy())
	if dEN.AudioStream != 2 {
		t.Fatalf("expected untagged/und track 2 over explicit German default track 1 for English viewer, got %d", dEN.AudioStream)
	}
	dNO := DecidePlayback(srcDualUnd, ClientCaps{ContainerMP4: true, PreferredAudioLang: "no"}, media.DefaultLiveTranscodePolicy())
	if dNO.AudioStream != 2 {
		t.Fatalf("expected fallback track 2 for Norwegian (no crash/false match), got %d", dNO.AudioStream)
	}
}
