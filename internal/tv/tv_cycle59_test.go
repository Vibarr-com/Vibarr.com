package tv_test

import (
	"context"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/tv"
)

func TestCycle59AddSeriesTitleYearDedup(t *testing.T) {
	_, svc := newTVTestDB(t)
	ctx := context.Background()
	first, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "1923", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatal(err)
	}
	var dup *tv.ErrDuplicateSeries
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: " 1923", Year: 2022}); !errors.As(err, &dup) || dup.ExistingID != first.ID {
		t.Fatalf("retried add must be ErrDuplicateSeries(%d), got %v", first.ID, err)
	}
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "the office", Year: 2005}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "The Office", Year: 2005}); !errors.As(err, &dup) {
		t.Fatalf("case-insensitive duplicate must be refused, got %v", err)
	}
	// Same name, different year (UK 2001 vs US 2005) is a different show.
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "The Office", Year: 2001}); err != nil {
		t.Fatalf("different-year series must be allowed: %v", err)
	}
	// Distinct TMDB ids with the same title+year are both allowed.
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Twin", Year: 2020, TMDBID: 11}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Twin", Year: 2020, TMDBID: 12}); err != nil {
		t.Fatalf("distinct TMDB ids must not collide: %v", err)
	}
}
