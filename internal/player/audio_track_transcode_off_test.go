package player

import (
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func dualAudioMP4() media.InspectResult {
	r := src("mov,mp4,m4a,3gp,3g2,mj2", "h264", 1280, 720, 8, "aac")
	r.RelPath = "Movie (2019)/Movie (2019).mp4"
	r.Video[0].BitrateBps = 2_000_000
	r.Audio = []media.AudioStream{
		{Index: 1, Codec: "aac", Channels: 2, Language: "fra", Default: true},
		{Index: 2, Codec: "aac", Channels: 2, Language: "eng"},
	}
	return r
}

func TestDecidePlaybackPlaysDirectlyWhenTranscodingIsOffAndAnotherAudioTrackIsPreferred(t *testing.T) {
	caps := ClientCaps{ContainerMP4: true, QualityPreset: "auto", PreferredAudioLang: "en"}
	on := media.DefaultLiveTranscodePolicy()
	if d := DecidePlayback(dualAudioMP4(), caps, on); d.Mode != ModeDirectStream || d.AudioStream != 2 {
		t.Fatalf("with transcoding on the English track is remuxed in: got %s, audio stream %d", d.Mode, d.AudioStream)
	}

	off := on
	off.Enabled = false
	d := DecidePlayback(dualAudioMP4(), caps, off)
	if d.Mode != ModeDirectPlay || d.Delivery != DeliveryFile {
		t.Fatalf("with transcoding off the file must still play: got %s (%s)", d.Mode, d.Reason)
	}
	if d.AudioStream != 1 {
		t.Fatalf("the file's first audio track is the one that plays, got stream %d", d.AudioStream)
	}
	if strings.Contains(d.Reason, "container is not supported") {
		t.Fatalf("an MP4 file must not be called an unsupported container: %q", d.Reason)
	}

	picked := 2
	caps.PreferredAudioStream = &picked
	if d := DecidePlayback(dualAudioMP4(), caps, off); d.Mode != ModeDirectPlay || d.AudioStream != 1 {
		t.Fatalf("a chosen second track cannot be served without transcoding; the file still plays: got %s, stream %d", d.Mode, d.AudioStream)
	}

	ac3First := dualAudioMP4()
	ac3First.Audio[0].Codec = "ac3"
	if d := DecidePlayback(ac3First, caps, off); d.Mode != ModeUnavailable {
		t.Fatalf("a first track the browser cannot decode stays unavailable with transcoding off, got %s", d.Mode)
	}
}

func TestDecidePlaybackDoesNotBlameTheContainerForAnAudioTrackRemux(t *testing.T) {
	caps := ClientCaps{ContainerMP4: true, QualityPreset: "auto", PreferredAudioLang: "en"}
	d := DecidePlayback(dualAudioMP4(), caps, media.DefaultLiveTranscodePolicy())
	if strings.Contains(d.Reason, "container is not supported") {
		t.Fatalf("an MP4 file must not be called an unsupported container: %q", d.Reason)
	}
}
