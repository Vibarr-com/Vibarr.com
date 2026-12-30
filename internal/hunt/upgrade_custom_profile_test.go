package hunt

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// The main database has a single connection, so resolving a custom profile while the upgrade
// query is still open must not block.
func TestUpgradeHuntResolvesCustomProfilesWithoutBlocking(t *testing.T) {
	fs := &fakeSearcher{results: []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Custom.Profile.Movie.2021.1080p.BluRay.x264-GRP", SizeGB: 9, Link: nzbLink("idx/1")},
	}}
	dbm, movSvc, _, _, h := newTestEnv(t, fs)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	prof, err := decision.NewStore(dbm).Create(ctx, decision.IntentProfile{
		ID: "custom-bluray", Name: "Custom BluRay", PreferredRes: "1080p", AllowedRes: []string{"1080p"},
		PreferredSources: []string{"bluray", "web-dl"}, MaxSizeGB: 20, HardRejectFlags: []string{"cam", "sample"},
	})
	if err != nil {
		t.Fatalf("create profile: %v", err)
	}
	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Custom Profile Movie", Year: 2021, Slots: []movies.SlotInput{{Label: "main", Profile: prof.ID}}})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	// Only the custom profile, whose top source is BluRay, rates the BluRay release a big enough upgrade.
	if _, err := dbm.Main.ExecContext(ctx,
		`UPDATE slots SET status = 'available', file_path = 'Movies/Custom Profile Movie (2021)/Custom Profile Movie (2021).mkv', file_size_bytes = 5000000000, measured_quality = '{"resolution":"1080p","source":"webrip","codec":"h264"}' WHERE id = ?`,
		m.Slots[0].ID); err != nil {
		t.Fatalf("seed slot: %v", err)
	}

	type result struct {
		rep AutoHuntReport
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 5, IncludeUpgrades: true})
		done <- result{rep, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("AutoHunt: %v", r.err)
		}
		if r.rep.WouldGrab != 1 || len(r.rep.Items) != 1 || r.rep.Items[0].Release != fs.results[0].Title {
			t.Fatalf("want the BluRay upgrade picked under the custom profile, got %+v", r.rep)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AutoHunt blocked while resolving a custom profile for an upgrade target")
	}
}
