package player

import (
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

// Audio a browser cannot decode must be re-encoded to AAC, whatever the container.
func TestDecidePlaybackNeverPassesUnplayableAudioThrough(t *testing.T) {
	pol := media.DefaultLiveTranscodePolicy()
	chrome := ClientCapsFromUserAgent(chromeUA)
	chrome.QualityPreset = "original"
	safari := safariCaps("original")
	codecs := []string{"eac3", "ac3", "dts", "truehd", "opus", "flac", "alac", "pcm_s16le", "mp2", "vorbis", "wmav2", "aac_latm", ""}
	for _, container := range []string{"mov,mp4,m4a,3gp,3g2,mj2", "matroska,webm", "mpegts"} {
		for _, codec := range codecs {
			for name, caps := range map[string]ClientCaps{"chrome": chrome, "safari": safari} {
				s := src(container, "h264", 1920, 1080, 8, "aac")
				s.Audio[0].Codec = codec
				d := DecidePlayback(s, caps, pol)
				apple := name == "safari" && (codec == "ac3" || codec == "eac3")
				if apple && isMP4Family(container) {
					if d.Mode != ModeDirectPlay {
						t.Errorf("%s %s in MP4: mode %q, want direct play", name, codec, d.Mode)
					}
					continue
				}
				if d.Mode == ModeDirectPlay || d.Mode == ModeUnavailable {
					t.Errorf("%s %q audio in %s: mode %q", name, codec, container, d.Mode)
				}
				if d.AudioCopy {
					t.Errorf("%s %q audio in %s is copied to the player unchanged", name, codec, container)
				}
				args, err := BuildFMP4Args(LiveArgs{InPath: "/media/a.mkv", Source: s, Decision: d, Policy: pol})
				if err != nil {
					t.Fatalf("%s %q audio in %s: %v", name, codec, container, err)
				}
				if j := joined(args); !strings.Contains(j, " -c:a aac ") || strings.Contains(j, " -c:a copy ") {
					t.Errorf("%s %q audio in %s: args do not encode AAC: %s", name, codec, container, j)
				}
			}
		}
	}
}
