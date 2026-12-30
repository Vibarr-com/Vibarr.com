package decision

import (
	"reflect"
	"testing"
)

// Episode and daily-show names often carry the HDR / Dolby Vision tag before the resolution.
// It must be read the same as when it follows the source.
func TestEpisodeDynamicRangeTagBeforeResolution(t *testing.T) {
	cases := []struct {
		before, after string
		hdr           []string
	}{
		{"Show.Name.S01E01.HDR.2160p.WEB.H265-GRP", "Show.Name.S01E01.2160p.WEB.HDR.H265-GRP", []string{"HDR10"}},
		{"Show.Name.S01E01.DV.2160p.WEB.H265-GRP", "Show.Name.S01E01.2160p.WEB.DV.H265-GRP", []string{"DV"}},
		{"Show.Name.S01E01.DV.HDR.2160p.WEB.H265-GRP", "Show.Name.S01E01.2160p.WEB.DV.HDR.H265-GRP", []string{"DV", "HDR10"}},
		{"Show.Name.S01E01.Episode.Title.HDR10Plus.2160p.WEB.H265-GRP", "Show.Name.S01E01.Episode.Title.2160p.WEB.HDR10Plus.H265-GRP", []string{"HDR10+"}},
		{"Show.Name.2024.03.01.Guest.Name.HDR.2160p.WEB.H265-GRP", "Show.Name.2024.03.01.Guest.Name.2160p.WEB.HDR.H265-GRP", []string{"HDR10"}},
		{"Show.Name.S01E01.REPACK.DV.HDR.2160p.WEB.H265-GRP", "Show.Name.S01E01.REPACK.2160p.WEB.DV.HDR.H265-GRP", []string{"DV", "HDR10"}},
	}
	for _, prof := range allTestProfiles() {
		for _, c := range cases {
			b, a := Parse(c.before, 6), Parse(c.after, 6)
			if !reflect.DeepEqual(b.HDR, c.hdr) {
				t.Errorf("%q: HDR %v, want %v", c.before, b.HDR, c.hdr)
			}
			if !reflect.DeepEqual(b.Flags, a.Flags) || b.Revision != a.Revision {
				t.Errorf("%q: flags %v revision %d, want %v revision %d", c.before, b.Flags, b.Revision, a.Flags, a.Revision)
			}
			vb, va := Evaluate(b, prof), Evaluate(a, prof)
			if vb.Accepted != va.Accepted || vb.Score != va.Score {
				t.Errorf("%s: %q accepted=%v score=%d, but %q accepted=%v score=%d",
					prof.ID, c.before, vb.Accepted, vb.Score, c.after, va.Accepted, va.Score)
			}
		}
	}
	// A Dolby Vision release with no HDR10 layer must still be refused by a profile that rejects it.
	prof := IntentProfile{AllowedRes: []string{"2160p"}, PreferredRes: "2160p", HardRejectFlags: []string{"dv_no_fallback"}}
	if v := Evaluate(Parse("Show.Name.S01E01.DV.2160p.WEB.H265-GRP", 6), prof); v.Accepted {
		t.Errorf("Dolby Vision without an HDR10 layer was accepted: %+v", v.Reasons)
	}
	// Episode titles are still left alone.
	for _, name := range []string{"Show.Name.S01E01.Hybrid.720p.HDTV.x264-GRP", "Show.Name.S01E01.The.Cam.Girl.1080p.WEB.h264-GRP"} {
		if p := Parse(name, 1); len(p.HDR) != 0 || len(p.Flags) != 0 {
			t.Errorf("%q: unexpected HDR %v flags %v", name, p.HDR, p.Flags)
		}
	}
}

// The tag is also read when a fix tag sits between it and the resolution.
func TestEpisodeDynamicRangeTagBeforeFixTag(t *testing.T) {
	for name, want := range map[string][]string{
		"Show.Name.S01E01.DV.PROPER.2160p.WEB.H265-GRP":       {"DV"},
		"Show.Name.S01E01.DV.HDR.REPACK.2160p.WEB.H265-GRP":   {"DV", "HDR10"},
		"Show.Name.S01E01.HDR.REAL.PROPER.2160p.WEB.H265-GRP": {"HDR10"},
	} {
		p := Parse(name, 6)
		if !reflect.DeepEqual(p.HDR, want) {
			t.Errorf("%q: HDR %v, want %v", name, p.HDR, want)
		}
		if p.Revision < 2 {
			t.Errorf("%q: fix tag lost, revision %d", name, p.Revision)
		}
	}
	prof := IntentProfile{AllowedRes: []string{"2160p"}, PreferredRes: "2160p", HardRejectFlags: []string{"dv_no_fallback"}}
	if v := Evaluate(Parse("Show.Name.S01E01.DV.PROPER.2160p.WEB.H265-GRP", 6), prof); v.Accepted {
		t.Errorf("Dolby Vision without an HDR10 layer was accepted: %+v", v.Reasons)
	}
}
