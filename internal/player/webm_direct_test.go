package player

import (
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func webmSrc(vcodec, acodec string) media.InspectResult {
	r := src("matroska,webm", vcodec, 1280, 720, 8, acodec)
	r.RelPath = "Movie (2015)/Movie (2015).webm"
	r.Video[0].BitrateBps = 1_000_000
	return r
}

func webmCaps() ClientCaps {
	return ClientCaps{ContainerMP4: true, ContainerWebM: true, SupportsAV1: true, SupportsHLS: true, QualityPreset: "auto"}
}

func TestDecidePlaybackWebMPlaysDirectlyWhenClientSupportsIt(t *testing.T) {
	policy := media.DefaultLiveTranscodePolicy()
	for _, tc := range []struct{ v, a string }{{"vp9", "opus"}, {"vp8", "vorbis"}, {"av1", "opus"}, {"vp9", ""}} {
		d := DecidePlayback(webmSrc(tc.v, tc.a), webmCaps(), policy)
		if d.Mode != ModeDirectPlay || d.Delivery != DeliveryFile {
			t.Fatalf("%s/%s WebM: want direct play, got %s (%s)", tc.v, tc.a, d.Mode, d.Reason)
		}
	}
}

func TestDecidePlaybackWebMStillTranscodesWhenNotDirectlyPlayable(t *testing.T) {
	policy := media.DefaultLiveTranscodePolicy()
	noWebM := webmCaps()
	noWebM.ContainerWebM = false
	if d := DecidePlayback(webmSrc("vp9", "opus"), noWebM, policy); d.Mode != ModeTranscode {
		t.Fatalf("client without WebM support: want transcode, got %s", d.Mode)
	}
	mkv := webmSrc("vp9", "opus")
	mkv.RelPath = "Movie (2015)/Movie (2015).mkv"
	if d := DecidePlayback(mkv, webmCaps(), policy); d.Mode == ModeDirectPlay {
		t.Fatalf("VP9 in an .mkv file must not be sent to the browser as a file")
	}
	if d := DecidePlayback(webmSrc("vp9", "eac3"), webmCaps(), policy); d.Mode == ModeDirectPlay {
		t.Fatalf("WebM with E-AC3 audio must not direct play")
	}
	forced := webmCaps()
	forced.ForceTranscode = true
	if d := DecidePlayback(webmSrc("vp9", "opus"), forced, policy); d.Mode != ModeTranscode {
		t.Fatalf("forced transcode: want transcode, got %s", d.Mode)
	}
	two := webmSrc("vp9", "opus")
	two.Audio = append(two.Audio, media.AudioStream{Index: 2, Codec: "opus", Channels: 2, Language: "spa"})
	pick := webmCaps()
	idx := 2
	pick.PreferredAudioStream = &idx
	if d := DecidePlayback(two, pick, policy); d.Mode == ModeDirectPlay || d.AudioStream != 2 {
		t.Fatalf("second WebM audio track must not direct play (browser would play the first): %s audio=%d", d.Mode, d.AudioStream)
	}
}
