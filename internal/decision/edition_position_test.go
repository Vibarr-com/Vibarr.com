package decision

import "testing"

// Edition and fix tags are read wherever a release name carries them: before the year on movies and
// between the episode number and the resolution on episodes. Title words are left alone.
func TestEditionTagBeforeYearOrResolution(t *testing.T) {
	editions := map[string]string{
		"The.Long.Journey.EXTENDED.2001.1080p.BluRay.x264-GRP":    "Extended",
		"The Long Journey EXTENDED (2001) 1080p BluRay x264-GRP":  "Extended",
		"Movie.Title.REMASTERED.1999.1080p.BluRay.x264-GRP":       "Remastered",
		"Movie.Title.UNRATED.2009.720p.BluRay.x264-GRP":           "Unrated",
		"Movie.Title.IMAX.2010.1080p.BluRay.x264-GRP":             "IMAX",
		"Blade.Runner.2049.EXTENDED.2017.1080p.BluRay.x264-GRP":   "Extended",
		"Show.Name.S01E01.EXTENDED.1080p.WEB.h264-GRP":            "Extended",
		"Show.Name.S01E01.UNCUT.1080p.BluRay.x264-GRP":            "Uncut",
		"Show.Name.2024.11.05.Guest.Name.EXTENDED.1080p.WEB.h264": "Extended",
		"Extended.Family.2023.1080p.WEB-DL.H.264-GRP":             "Standard",
		"Uncut.Gems.2019.1080p.BluRay.x264-GRP":                   "Standard",
		"Extended.2019.1080p.WEB-DL.H.264-GRP":                    "Standard",
		"Show.Name.S01E04.Extended.Family.1080p.WEB.h264-GRP":     "Standard",
		"Show.Name.S01E04.Uncut.Gems.Night.720p.HDTV.x264-GRP":    "Standard",
		"Movie.Title.2019.Extended.Cut.2160p.UHD.BluRay.x265-GRP": "Extended",
		"Movie.Title.2019.1080p.BluRay.x264-GRP":                  "Standard",
		"Show.Name.S01E01.Episode.Title.1080p.WEB.h264-GRP":       "Standard",
	}
	for name, want := range editions {
		if got := Parse(name, 0).Edition; got != want {
			t.Errorf("%q: edition %q, want %q", name, got, want)
		}
	}
	if p := Parse("Movie.Title.PROPER.2012.720p.BluRay.x264-GRP", 0); !containsSlice(p.Flags, "proper") || p.Revision != 2 {
		t.Errorf("PROPER before the year: flags %v revision %d", p.Flags, p.Revision)
	}
	if p := Parse("Show.Name.S01E01.UNCENSORED.1080p.WEB.h264-GRP", 0); !containsSlice(p.Flags, "uncensored") {
		t.Errorf("UNCENSORED before the resolution: flags %v", p.Flags)
	}
	if p := Parse("Proper.Manors.2012.720p.WEB-DL.H.264-GRP", 0); len(p.Flags) != 0 || p.Revision != 1 {
		t.Errorf("a title word was read as a fix tag: flags %v revision %d", p.Flags, p.Revision)
	}
}
