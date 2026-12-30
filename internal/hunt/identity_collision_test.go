package hunt

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

// Near-collision titles: a wrong grab is worse than a missed one, so every reject here must hold.
func TestMatchIdentityNearCollisions(t *testing.T) {
	movie := func(title string, year int) TargetIdentity {
		return TargetIdentity{Kind: TargetMovieSlot, Title: title, Year: year}
	}
	ep := func(title string, year, season, episode, absolute int) TargetIdentity {
		return TargetIdentity{Kind: TargetEpisode, Title: title, Year: year, Season: season, Episode: episode, Absolute: absolute}
	}
	cases := []struct {
		name    string
		release string
		tgt     TargetIdentity
		want    bool
	}{
		// Same title, different year.
		{"remake rejected", "Dune.1984.1080p.BluRay.x264-GRP", movie("Dune", 2021), false},
		{"original accepted", "Dune.2021.2160p.WEB-DL.DDP5.1.HEVC-GRP", movie("Dune", 2021), true},
		{"festival year tolerance", "Parasite.2020.1080p.BluRay.x264-GRP", movie("Parasite", 2019), true},
		{"two years off rejected", "Parasite.2021.1080p.BluRay.x264-GRP", movie("Parasite", 2019), false},
		// Sequels.
		{"sequel is not the original", "Frozen.II.2019.1080p.BluRay.x264-GRP", movie("Frozen", 2019), false},
		{"original is not the sequel", "Frozen.2013.1080p.BluRay.x264-GRP", movie("Frozen II", 2019), false},
		{"numbered sequel is not the original", "Top.Gun.2.2022.1080p.WEB-DL.H264-GRP", movie("Top Gun", 2022), false},
		{"roman numeral equals digit", "Rocky.2.1979.1080p.BluRay.x264-GRP", movie("Rocky II", 1979), true},
		{"digit equals roman numeral", "Rocky.III.1982.1080p.BluRay.x264-GRP", movie("Rocky 3", 1982), true},
		{"part word equals digit", "Dune.Part.2.2024.2160p.WEB-DL.HEVC-GRP", movie("Dune: Part Two", 2024), true},
		{"part one is not part two", "Dune.Part.One.2021.2160p.WEB-DL.HEVC-GRP", movie("Dune: Part Two", 2024), false},
		{"longer title rejected", "Alien.Resurrection.1997.1080p.BluRay.x264-GRP", movie("Alien", 1997), false},
		{"shorter title rejected", "Alien.1979.1080p.BluRay.x264-GRP", movie("Aliens", 1986), false},
		{"plural is another film", "Aliens.1986.1080p.BluRay.x264-GRP", movie("Alien", 1986), false},
		// Punctuation, ampersand, articles, diacritics, Unicode forms.
		{"ampersand equals and", "Fast.and.Furious.2009.1080p.BluRay.x264-GRP", movie("Fast & Furious", 2009), true},
		{"and equals ampersand", "Pride.&.Prejudice.2005.1080p.BluRay.x264-GRP", movie("Pride and Prejudice", 2005), true},
		{"leading article dropped", "Matrix.1999.1080p.BluRay.x264-GRP", movie("The Matrix", 1999), true},
		{"apostrophe dropped", "Oceans.Eleven.2001.1080p.BluRay.x264-GRP", movie("Ocean's Eleven", 2001), true},
		{"colon and dash dropped", "Mission.Impossible.Dead.Reckoning.Part.One.2023.1080p.WEB-DL.H264-GRP", movie("Mission: Impossible - Dead Reckoning Part One", 2023), true},
		{"slash in title", "Face.Off.1997.1080p.BluRay.x264-GRP", movie("Face/Off", 1997), true},
		{"diacritics folded", "Amelie.2001.1080p.BluRay.x264-GRP", movie("Amélie", 2001), true},
		{"decomposed accents", "Amélie.2001.1080p.BluRay.x264-GRP", movie("Amélie", 2001), true},
		{"composed release, decomposed target", "Amélie.2001.1080p.BluRay.x264-GRP", movie("Amélie", 2001), true},
		{"german umlaut transliterated", "Das.Maedchen.2019.1080p.BluRay.x264-GRP", movie("Das Mädchen", 2019), true},
		{"dotted acronym", "S.W.A.T.2003.1080p.BluRay.x264-GRP", movie("S.W.A.T.", 2003), true},
		{"year inside the title", "Blade.Runner.2049.2017.1080p.BluRay.x264-GRP", movie("Blade Runner 2049", 2017), true},
		{"year-like title is not the original", "Blade.Runner.2049.2017.1080p.BluRay.x264-GRP", movie("Blade Runner", 1982), false},
		{"title year without release year", "Wonder.Woman.1984.2160p.WEB-DL.DDP5.1.HEVC-GRP", movie("Wonder Woman 1984", 2020), true},
		{"title year does not leak to the earlier film", "Wonder.Woman.1984.2160p.WEB-DL.DDP5.1.HEVC-GRP", movie("Wonder Woman", 2017), false},
		// Show versus movie with the same name.
		{"episode is not the movie", "Fargo.S01E01.1080p.BluRay.x264-GRP", movie("Fargo", 1996), false},
		{"season pack is not the movie", "Fargo.S01.1080p.BluRay.x264-GRP", movie("Fargo", 1996), false},
		{"movie is not the episode", "Fargo.1996.1080p.BluRay.x264-GRP", ep("Fargo", 2014, 1, 1, 0), false},
		// Series reboots that share a title.
		{"reboot year rejected for the original", "Doctor.Who.2005.S01E01.1080p.BluRay.x264-GRP", ep("Doctor Who", 1963, 1, 1, 0), false},
		{"original year rejected for the reboot", "Doctor.Who.1963.S01E01.DVDRip.x264-GRP", ep("Doctor Who", 2005, 1, 1, 0), false},
		{"reboot year accepted for the reboot", "Doctor.Who.2005.S01E01.1080p.BluRay.x264-GRP", ep("Doctor Who", 2005, 1, 1, 0), true},
		{"no year accepted", "Doctor.Who.S01E01.1080p.BluRay.x264-GRP", ep("Doctor Who", 2005, 1, 1, 0), true},
		{"reboot season pack rejected for the original", "The.Flash.2014.S01.1080p.BluRay.x264-GRP", ep("The Flash", 1990, 1, 1, 0), false},
		{"series year in the title", "Space.1999.S01E01.1080p.BluRay.x264-GRP", ep("Space: 1999", 1975, 1, 1, 0), true},
		{"unknown series year keeps matching", "Doctor.Who.2005.S01E01.1080p.BluRay.x264-GRP", ep("Doctor Who", 0, 1, 1, 0), true},
		// Episode numbering.
		{"wrong episode", "Show.Name.S01E06.1080p.WEB.h264-GRP", ep("Show Name", 0, 1, 5, 0), false},
		{"wrong season", "Show.Name.S02E05.1080p.WEB.h264-GRP", ep("Show Name", 0, 1, 5, 0), false},
		{"multi-episode covers target", "Show.Name.S01E05E06.1080p.WEB.h264-GRP", ep("Show Name", 0, 1, 6, 0), true},
		{"special matches special", "Show.Name.S00E10.1080p.WEB.h264-GRP", ep("Show Name", 0, 0, 10, 0), true},
		{"special is not a regular episode", "Show.Name.S00E10.1080p.WEB.h264-GRP", ep("Show Name", 0, 1, 10, 0), false},
		{"regular episode is not a special", "Show.Name.S01E10.1080p.WEB.h264-GRP", ep("Show Name", 0, 0, 10, 0), false},
		{"season pack does not cover specials", "Show.Name.S01.1080p.WEB.h264-GRP", ep("Show Name", 0, 0, 10, 0), false},
		{"absolute number", "[Grp] Show Name - 17 (1080p) [ABCD1234]", ep("Show Name", 0, 2, 5, 17), true},
		{"absolute number is not the season number", "[Grp] Show Name - 05 (1080p) [ABCD1234]", ep("Show Name", 0, 2, 5, 17), false},
		{"season-relative fansub number", "[Grp] Show Name S2 - 05 (1080p) [ABCD1234]", ep("Show Name", 0, 2, 5, 17), true},
		{"season-relative number is not absolute", "[Grp] Show Name S2 - 05 (1080p) [ABCD1234]", ep("Show Name", 0, 1, 5, 5), false},
		{"sequel season is another series entry", "[Grp] Show Name 2nd Season - 05 (1080p)", ep("Show Name", 0, 1, 5, 5), false},
		{"spin-off rejected", "Show.Name.Origins.S01E05.1080p.WEB.h264-GRP", ep("Show Name", 0, 1, 5, 0), false},
	}
	for _, tc := range cases {
		ok, reason := MatchIdentity(tc.release, tc.tgt)
		if ok != tc.want {
			t.Errorf("%s: MatchIdentity(%q, %q %d S%02dE%02d) = %v (%s), want %v", tc.name, tc.release, tc.tgt.Title, tc.tgt.Year, tc.tgt.Season, tc.tgt.Episode, ok, reason, tc.want)
		}
		if !ok && reason == "" {
			t.Errorf("%s: rejection carries no reason", tc.name)
		}
	}
}

// An episode search must not accept a release of the reboot that shares the series title.
func TestSearchEpisodeRejectsSameTitleSeriesFromAnotherYear(t *testing.T) {
	fs := &fakeSearcher{results: []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Doctor.Who.2005.S01E01.1080p.WEB-DL.x264-GRP", SizeGB: 2, Link: nzbLink("idx/1")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Doctor.Who.1963.S01E01.1080p.WEB-DL.x264-GRP", SizeGB: 2, Link: nzbLink("idx/2")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Doctor.Who.S01E01.1080p.WEB-DL.x264-GRP", SizeGB: 2, Link: nzbLink("idx/3")},
	}}
	_, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Doctor Who", Year: 1963, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	out, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[0].ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	accepted := 0
	for _, c := range out.Candidates {
		if !c.Accepted {
			continue
		}
		accepted++
		if strings.Contains(c.ReleaseTitle, "2005") {
			t.Fatalf("accepted the 2005 series for the 1963 series: %q", c.ReleaseTitle)
		}
	}
	if accepted != 2 {
		t.Fatalf("want the 1963 and the undated release accepted, got %d of %+v", accepted, out.Candidates)
	}
}
