package tv_test

import (
	"context"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/tv"
)

func TestCycle60AddSeriesUnicodeCaseDedup(t *testing.T) {
	_, svc := newTVTestDB(t)
	ctx := context.Background()
	first, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "AMÉLIE", Year: 2001, InitialSeasons: 1, EpsPerSeason: 1})
	if err != nil {
		t.Fatal(err)
	}
	var dup *tv.ErrDuplicateSeries
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "amélie", Year: 2001}); !errors.As(err, &dup) || dup.ExistingID != first.ID {
		t.Fatalf("'amélie' must dedupe against 'AMÉLIE' (%d), got %v", first.ID, err)
	}
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "ДОКТОР", Year: 2015, InitialSeasons: 1, EpsPerSeason: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "доктор", Year: 2015}); !errors.As(err, &dup) {
		t.Fatalf("Cyrillic case duplicate must be refused, got %v", err)
	}
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "amélie", Year: 2003}); err != nil {
		t.Fatalf("different year must be allowed: %v", err)
	}
}
