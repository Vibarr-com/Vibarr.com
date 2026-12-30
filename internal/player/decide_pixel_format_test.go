package player

import (
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

// Browsers decode 4:2:0 video only, and HEVC up to 10 bits; anything else shows a black picture.
func TestDecidePlaybackConvertsPixelFormatsBrowsersCannotShow(t *testing.T) {
	pol := media.DefaultLiveTranscodePolicy()
	caps := ClientCaps{ContainerMP4: true, SupportsHEVC: true, SupportsAV1: true, QualityPreset: "original"}
	cases := []struct {
		name, codec, pix string
		depth            int
	}{
		{"HEVC 4:2:2 10-bit camera file", "hevc", "yuv422p10le", 10},
		{"HEVC 4:4:4", "hevc", "yuv444p", 8},
		{"HEVC 12-bit", "hevc", "yuv420p12le", 12},
		{"AV1 4:4:4", "av1", "yuv444p10le", 10},
		{"H.264 RGB screen recording", "h264", "gbrp", 8},
	}
	for _, tc := range cases {
		s := src("mov,mp4,m4a,3gp,3g2,mj2", tc.codec, 1920, 1080, tc.depth, "aac")
		s.Video[0].PixFmt = tc.pix
		d := DecidePlayback(s, caps, pol)
		if d.Mode != ModeTranscode || d.CopyVideo {
			t.Errorf("%s: mode %q copy=%v, want a full transcode", tc.name, d.Mode, d.CopyVideo)
		}
	}
	for _, tc := range []struct {
		codec string
		depth int
	}{{"hevc", 8}, {"hevc", 10}, {"av1", 8}, {"av1", 10}, {"h264", 8}} {
		s := src("mov,mp4,m4a,3gp,3g2,mj2", tc.codec, 1920, 1080, tc.depth, "aac")
		if d := DecidePlayback(s, caps, pol); d.Mode != ModeDirectPlay {
			t.Errorf("%s %d-bit 4:2:0: mode %q (%s), want direct play", tc.codec, tc.depth, d.Mode, d.Reason)
		}
	}
	s := src("mov,mp4,m4a,3gp,3g2,mj2", "hevc", 1920, 1080, 8, "aac")
	s.Video[0].PixFmt = ""
	if d := DecidePlayback(s, caps, pol); d.Mode != ModeDirectPlay {
		t.Errorf("unknown pixel format: mode %q, want direct play", d.Mode)
	}
}
