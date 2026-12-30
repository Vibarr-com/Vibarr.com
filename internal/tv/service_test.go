package tv_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCanonicalEpisodeResolution(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := tv.NewService(dbm)
	ctx := context.Background()

	series, err := svc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "Attack on Titan",
		Year:           2013,
		TVDBID:         267440,
		AniDBID:        9541,
		InitialSeasons: 2,
		EpsPerSeason:   12,
	})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	if len(series.Episodes) != 24 {
		t.Fatalf("expected 24 canonical episodes, got %d", len(series.Episodes))
	}

	// S02E01 and Absolute #13 must resolve to the exact same canonical episode ID!
	bySE, err := svc.ResolveEpisode(ctx, series.ID, 2, 1, 0)
	if err != nil {
		t.Fatalf("ResolveEpisode S02E01: %v", err)
	}
	byAbs, err := svc.ResolveEpisode(ctx, series.ID, 0, 0, 13)
	if err != nil {
		t.Fatalf("ResolveEpisode Abs 13: %v", err)
	}
	if bySE.ID != byAbs.ID {
		t.Fatalf("expected identical canonical ID for S02E01 (%d) and Abs 13 (%d)", bySE.ID, byAbs.ID)
	}
}

func TestUpdateEpisodeAndAirDateHelpers(t *testing.T) {
	if !tv.ValidAirDate("") || !tv.ValidAirDate("2026-12-15") {
		t.Fatal("expected valid air dates accepted")
	}
	for _, bad := range []string{"2026-02-30", "2026-13-01", "2026-1-5", "12/15/2026", "2026-12-15T00:00:00Z"} {
		if tv.ValidAirDate(bad) {
			t.Fatalf("expected invalid air date rejected: %q", bad)
		}
	}
	if !tv.IsUnaired("2026-12-20", "2026-12-15") || tv.IsUnaired("2026-12-15", "2026-12-15") || tv.IsUnaired("", "2026-12-15") {
		t.Fatal("IsUnaired logic mismatch")
	}

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := tv.NewService(dbm)
	ctx := context.Background()
	sr1, _ := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	sr2, _ := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Silo", Year: 2023, InitialSeasons: 1, EpsPerSeason: 1})

	// Empty patch rejected
	if _, err := svc.UpdateEpisode(ctx, sr1.ID, sr1.Episodes[0].ID, tv.EpisodePatch{}); !errors.Is(err, tv.ErrEmptyPatch) {
		t.Fatalf("expected ErrEmptyPatch, got %v", err)
	}
	// Bad date rejected
	badDate := "2026-02-30"
	if _, err := svc.UpdateEpisode(ctx, sr1.ID, sr1.Episodes[0].ID, tv.EpisodePatch{AirDate: &badDate}); !errors.Is(err, tv.ErrInvalidAirDate) {
		t.Fatalf("expected ErrInvalidAirDate, got %v", err)
	}
	// Control char or >200 char name rejected
	badName := "Bad\nName"
	if _, err := svc.UpdateEpisode(ctx, sr1.ID, sr1.Episodes[0].ID, tv.EpisodePatch{Name: &badName}); !errors.Is(err, tv.ErrInvalidName) {
		t.Fatalf("expected ErrInvalidName for newline, got %v", err)
	}
	longName := strings.Repeat("x", 201)
	if _, err := svc.UpdateEpisode(ctx, sr1.ID, sr1.Episodes[0].ID, tv.EpisodePatch{Name: &longName}); !errors.Is(err, tv.ErrInvalidName) {
		t.Fatalf("expected ErrInvalidName for >200 chars, got %v", err)
	}
	// Cross-series mismatch -> ErrNoRows
	okDate := "2026-12-20"
	if _, err := svc.UpdateEpisode(ctx, sr2.ID, sr1.Episodes[0].ID, tv.EpisodePatch{AirDate: &okDate}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows on wrong titleID, got %v", err)
	}
	// Valid update + clear air_date
	epName := "  Good News About Hell  "
	upd, err := svc.UpdateEpisode(ctx, sr1.ID, sr1.Episodes[0].ID, tv.EpisodePatch{Name: &epName, AirDate: &okDate})
	if err != nil || upd.Name != "Good News About Hell" || upd.AirDate != "2026-12-20" {
		t.Fatalf("UpdateEpisode unexpected: %+v err=%v", upd, err)
	}
	clearDate := ""
	upd2, err := svc.UpdateEpisode(ctx, sr1.ID, sr1.Episodes[0].ID, tv.EpisodePatch{AirDate: &clearDate})
	if err != nil || upd2.AirDate != "" || upd2.Name != "Good News About Hell" {
		t.Fatalf("clear air_date unexpected: %+v err=%v", upd2, err)
	}
}
