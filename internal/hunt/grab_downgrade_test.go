package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func candidateByTitle(t *testing.T, out SearchOutcome, title string) Candidate {
	t.Helper()
	for _, c := range out.Candidates {
		if c.ReleaseTitle == title {
			return c
		}
	}
	t.Fatalf("release %q not in search results", title)
	return Candidate{}
}

func TestMovieGrabDowngradeComparesReleaseWithFileOnDisk(t *testing.T) {
	const (
		lower  = "Sintel.2010.720p.WEB-DL.x264-GRP"
		same   = "Sintel.2010.1080p.BluRay.x264-OTHER"
		lesser = "Sintel.2010.1080p.HDTV.x264-GRP"
		better = "Sintel.2010.2160p.WEB-DL.x265-GRP"
	)
	fs := &fakeSearcher{results: []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: lower, SizeGB: 2, Link: nzbLink("idx/1")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: same, SizeGB: 8, Link: nzbLink("idx/2")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: lesser, SizeGB: 6, Link: nzbLink("idx/3")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: better, SizeGB: 15, Link: nzbLink("idx/4")},
	}}
	dbm, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	slotID := m.Slots[0].ID
	out, err := h.SearchMovie(ctx, m.ID, slotID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}

	if down, err := h.MovieGrabDowngrade(ctx, m.ID, slotID, candidateByTitle(t, out, lower).ID); err != nil || down != nil {
		t.Fatalf("an empty slot has nothing to downgrade, got %+v err=%v", down, err)
	}

	if _, err := dbm.Main.ExecContext(ctx,
		`UPDATE slots SET status = 'available', file_path = 'Movies/Sintel (2010)/Sintel (2010).mkv', file_size_bytes = 8000000000, measured_quality = '{"resolution":"1080p","source":"bluray","codec":"h264"}' WHERE id = ?`,
		slotID); err != nil {
		t.Fatalf("seed slot: %v", err)
	}

	down, err := h.MovieGrabDowngrade(ctx, m.ID, slotID, candidateByTitle(t, out, lower).ID)
	if err != nil || down == nil {
		t.Fatalf("720p over a 1080p file must be reported as a downgrade, got %+v err=%v", down, err)
	}
	if down.Current != "1080p BluRay" || down.Candidate != "720p WEB" {
		t.Fatalf("want 1080p BluRay -> 720p WEB, got %q -> %q", down.Current, down.Candidate)
	}
	if down, err := h.MovieGrabDowngrade(ctx, m.ID, slotID, candidateByTitle(t, out, lesser).ID); err != nil || down == nil || down.Candidate != "1080p HDTV" {
		t.Fatalf("HDTV over BluRay at the same resolution must be reported as a downgrade, got %+v err=%v", down, err)
	}
	for _, title := range []string{same, better} {
		if down, err := h.MovieGrabDowngrade(ctx, m.ID, slotID, candidateByTitle(t, out, title).ID); err != nil || down != nil {
			t.Fatalf("%s is not a downgrade, got %+v err=%v", title, down, err)
		}
	}
	if down, err := h.MovieGrabDowngrade(ctx, m.ID, slotID, "no-such-candidate"); err != nil || down != nil {
		t.Fatalf("an unknown candidate is left to the grab itself, got %+v err=%v", down, err)
	}
}

func TestEpisodeAndSeasonGrabDowngrade(t *testing.T) {
	const (
		single = "Severance.S01E01.720p.WEB-DL.x264-GRP"
		pack   = "Severance.S01.720p.WEB-DL.x264-GRP"
	)
	fs := &fakeSearcher{results: []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: single, SizeGB: 1, Link: nzbLink("idx/1")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: pack, SizeGB: 8, Link: nzbLink("idx/2")},
	}}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	first, second := sr.Episodes[0], sr.Episodes[1]
	if _, err := dbm.Main.ExecContext(ctx,
		`UPDATE episodes SET status = 'available', file_path = 'TV/Severance/Season 01/Severance - S01E02.mkv', file_size_bytes = 3000000000, measured_quality = '{"resolution":"1080p","source":"web-dl","codec":"h264"}' WHERE id = ?`,
		second.ID); err != nil {
		t.Fatalf("seed episode: %v", err)
	}
	out, err := h.SearchEpisode(ctx, sr.ID, first.ID, "any")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	candID := candidateByTitle(t, out, single).ID

	if down, err := h.EpisodeGrabDowngrade(ctx, sr.ID, first.ID, candID); err != nil || down != nil {
		t.Fatalf("a missing episode has nothing to downgrade, got %+v err=%v", down, err)
	}
	// The pack would also replace the second episode's 1080p file.
	if down, err := h.EpisodeGrabDowngrade(ctx, sr.ID, first.ID, candidateByTitle(t, out, pack).ID); err != nil || down == nil || down.Current != "1080p WEB" {
		t.Fatalf("a 720p season pack grabbed for a missing episode must be reported when it covers a 1080p episode, got %+v err=%v", down, err)
	}
	down, err := h.SeasonGrabDowngrade(ctx, sr.ID, first.SeasonNumber, candID)
	if err != nil || down == nil || down.Current != "1080p WEB" || down.Candidate != "720p WEB" {
		t.Fatalf("a 720p release over a season holding a 1080p episode must be reported, got %+v err=%v", down, err)
	}

	if _, err := dbm.Main.ExecContext(ctx,
		`UPDATE episodes SET status = 'available', file_path = 'TV/Severance/Season 01/Severance - S01E01.mkv', file_size_bytes = 3000000000, measured_quality = '{"resolution":"1080p","source":"web-dl","codec":"h264"}' WHERE id = ?`,
		first.ID); err != nil {
		t.Fatalf("seed episode: %v", err)
	}
	if down, err := h.EpisodeGrabDowngrade(ctx, sr.ID, first.ID, candID); err != nil || down == nil {
		t.Fatalf("720p over a 1080p episode must be reported as a downgrade, got %+v err=%v", down, err)
	}
}

// Automatic hunts pick their own release, so nobody can confirm: they must leave a better file alone.
func TestAutoHuntNeverGrabsALowerQualityRelease(t *testing.T) {
	fs := &fakeSearcher{results: []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Sintel.2010.720p.WEB-DL.x264-GRP", SizeGB: 2, Link: nzbLink("idx/1")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Sintel.2010.1080p.HDTV.x264-GRP", SizeGB: 6, Link: nzbLink("idx/2")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Sintel.2010.480p.DVDRip.x264-GRP", SizeGB: 1, Link: nzbLink("idx/3")},
	}}
	dbm, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider")
	for _, profile := range []string{"any", "1080p-direct", "2160p-dv-remux"} {
		m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: profile, Profile: profile}}})
		if err != nil {
			t.Fatalf("AddMovie %s: %v", profile, err)
		}
		const filePath = "Movies/Sintel (2010)/Sintel (2010).mkv"
		if _, err := dbm.Main.ExecContext(ctx,
			`UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = 8000000000, measured_quality = '{"resolution":"1080p","source":"bluray","codec":"h264"}' WHERE id = ?`,
			filePath, m.Slots[0].ID); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
		rep, err := h.AutoHunt(ctx, AutoHuntOptions{MaxItems: 5, IncludeUpgrades: true})
		if err != nil {
			t.Fatalf("AutoHunt %s: %v", profile, err)
		}
		if profile != "any" && rep.Searched == 0 {
			t.Fatalf("profile %s: the hunt never looked for an upgrade, so this proves nothing: %+v", profile, rep)
		}
		if rep.Grabbed != 0 {
			t.Fatalf("profile %s: automatic hunt grabbed a release worse than the 1080p BluRay file: %+v", profile, rep.Items)
		}
		list, _ := dl.ListDownloads(ctx, 10)
		if len(list) != 0 {
			t.Fatalf("profile %s: want no downloads, got %+v", profile, list)
		}
		got, _ := mov.GetMovie(ctx, m.ID)
		if got.Slots[0].Status != "available" || got.Slots[0].FilePath != filePath {
			t.Fatalf("profile %s: slot changed: %+v", profile, got.Slots[0])
		}
		if err := mov.DeleteMovie(ctx, m.ID); err != nil {
			t.Fatalf("DeleteMovie: %v", err)
		}
	}
}
