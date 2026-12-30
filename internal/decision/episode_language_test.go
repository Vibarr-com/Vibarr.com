package decision

import (
	"reflect"
	"testing"
)

// Language tags sit between the episode number and the resolution in TV release names.
func TestEpisodeLanguageTagsBeforeResolution(t *testing.T) {
	cases := []struct {
		title string
		want  []string
	}{
		{"Dark.S03E08.GERMAN.1080p.NF.WEB-DL.DDP5.1.x264-GRP", []string{"german"}},
		{"Babylon.Berlin.S04E12.German.DL.1080p.BluRay.x264-GRP", []string{"german", "dual"}},
		{"Lupin.S03E07.FRENCH.1080p.NF.WEB-DL.DDP5.1.H.264-GRP", []string{"french"}},
		{"Show.S01E02.MULTi.1080p.WEB.H264-GRP", []string{"multi"}},
		{"Show.S01E02.iTALiAN.PROPER.720p.WEB.H264-GRP", []string{"italian"}},
		{"Show.2024.05.14.GERMAN.720p.HDTV.x264-GRP", []string{"german"}},
		{"Show.S01E02.Episode.Name.GERMAN.DL.1080p.WEB.H264-GRP", []string{"german", "dual"}},
		// Episode titles that merely end in a language word are not language tags.
		{"Show.S02E03.Going.Dutch.1080p.WEB.H264-GRP", nil},
		{"Show.S01E05.The.French.1080p.WEB.H264-GRP", nil},
		{"The.Bear.S03E05.1080p.WEB.h264-ETHEL", nil},
	}
	for _, tc := range cases {
		got := Parse(tc.title, 1.5).Languages
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q).Languages = %v, want %v", tc.title, got, tc.want)
		}
	}
}

// A German-only episode must not tie with the English original on a profile without language wishes.
func TestDubbedEpisodeRanksBelowOriginal(t *testing.T) {
	prof, _ := FindProfile("1080p-direct")
	ranked := Rank([]CandidateInput{
		{Title: "Dark.S03E08.GERMAN.1080p.NF.WEB-DL.DDP5.1.H.264-GRP", SizeGB: 1.5},
		{Title: "Dark.S03E08.1080p.WEB.H264-GRP", SizeGB: 1.5},
	}, prof)
	if ranked[0].Release.Raw != "Dark.S03E08.1080p.WEB.H264-GRP" {
		t.Fatalf("top pick %q, want the original-language episode", ranked[0].Release.Raw)
	}
}
