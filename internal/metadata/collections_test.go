package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestExtractDigitalReleaseDatePreferredRegionFallbackAndEmpty(t *testing.T) {
	countries := []TMDBReleaseCountry{
		{
			ISO3166_1: "US",
			ReleaseDates: []TMDBReleaseDateEntry{
				{ReleaseDate: "2026-03-01T00:00:00.000Z", Type: 3}, // Theatrical (ignored)
				{ReleaseDate: "2026-05-19T00:00:00.000Z", Type: 5}, // Physical
				{ReleaseDate: "2026-04-21T00:00:00.000Z", Type: 4}, // Digital (earliest!)
			},
		},
		{
			ISO3166_1: "DE",
			ReleaseDates: []TMDBReleaseDateEntry{
				{ReleaseDate: "2026-03-02T00:00:00.000Z", Type: 3},
				{ReleaseDate: "2026-05-01T00:00:00.000Z", Type: 4},
			},
		},
		{
			ISO3166_1: "FR",
			ReleaseDates: []TMDBReleaseDateEntry{
				{ReleaseDate: "2026-03-04T00:00:00.000Z", Type: 3}, // Theatrical only -> falls back to US
			},
		},
	}

	if got := ExtractDigitalReleaseDate(countries, "DE"); got != "2026-05-01" {
		t.Fatalf("preferred region DE = %q, want 2026-05-01", got)
	}
	if got := ExtractDigitalReleaseDate(countries, "FR"); got != "2026-04-21" {
		t.Fatalf("fallback from FR to US = %q, want 2026-04-21", got)
	}
	if got := ExtractDigitalReleaseDate(countries, ""); got != "2026-04-21" {
		t.Fatalf("default US = %q, want 2026-04-21", got)
	}

	// Classic film with theatrical-only release dates returns empty string (never blocks auto-hunt).
	classic := []TMDBReleaseCountry{
		{
			ISO3166_1: "US",
			ReleaseDates: []TMDBReleaseDateEntry{
				{ReleaseDate: "1985-07-03T00:00:00.000Z", Type: 3},
			},
		},
	}
	if got := ExtractDigitalReleaseDate(classic, "US"); got != "" {
		t.Fatalf("theatrical-only classic = %q, want empty", got)
	}
}

func TestCollectionCapsAt100CachesInSQLiteAndEnforces2MiBCap(t *testing.T) {
	var collectionCalls, releaseMetaCalls atomic.Int32

	// Build 125 parts out of chronological order to verify sorting + 100-part cap.
	type rawPart struct {
		ID          int64   `json:"id"`
		MediaType   string  `json:"media_type"`
		Title       string  `json:"title"`
		ReleaseDate string  `json:"release_date"`
		VoteAverage float64 `json:"vote_average"`
		Overview    string  `json:"overview"`
		PosterPath  string  `json:"poster_path"`
	}
	parts := make([]rawPart, 0, 125)
	for i := 125; i >= 1; i-- {
		year := 1950 + (i / 2)
		month := (i % 12) + 1
		parts = append(parts, rawPart{
			ID:          int64(1000 + i),
			MediaType:   "movie",
			Title:       fmt.Sprintf("Entry %03d", i),
			ReleaseDate: fmt.Sprintf("%04d-%02d-15", year, month),
			VoteAverage: 7.5,
			Overview:    "Franchise chapter",
			PosterPath:  "/poster.jpg",
		})
	}
	partsJSON, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	colBody := fmt.Sprintf(`{"id":726871,"name":"Epic Saga Collection","overview":"Full saga","poster_path":"/col.jpg","backdrop_path":"/bg.jpg","parts":%s}`, string(partsJSON))
	oversizedBody := `{"id":999999,"name":"Oversized","overview":"` + strings.Repeat("A", maxTMDBBodyBytes+1024) + `","parts":[]}`

	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "/collection/726871"):
				collectionCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(colBody)),
				}, nil
			case strings.Contains(r.URL.Path, "/collection/999999"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(oversizedBody)),
				}, nil
			case strings.Contains(r.URL.Path, "/movie/693134"):
				releaseMetaCalls.Add(1)
				if r.URL.Query().Get("append_to_response") != "release_dates" {
					t.Errorf("expected append_to_response=release_dates, got %q", r.URL.RawQuery)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{
						"id":693134,
						"belongs_to_collection":{"id":726871,"name":"Epic Saga Collection"},
						"release_dates":{"results":[
							{"iso_3166_1":"US","release_dates":[
								{"release_date":"2026-03-01T00:00:00.000Z","type":3},
								{"release_date":"2026-04-14T00:00:00.000Z","type":4}
							]}
						]}
					}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
				}, nil
			}
		}),
	}

	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	ctx := context.Background()

	db1, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open #1: %v", err)
	}
	c1 := NewClient(db1, nil)
	c1.http = mockHTTP

	col, err := c1.Collection(ctx, 726871)
	if err != nil {
		t.Fatalf("Collection: %v", err)
	}
	if col.ID != 726871 || col.Name != "Epic Saga Collection" || len(col.Parts) != MaxCollectionParts || !col.Truncated || col.TotalParts != 125 {
		t.Fatalf("unexpected collection response: id=%d name=%q len=%d total=%d truncated=%v", col.ID, col.Name, len(col.Parts), col.TotalParts, col.Truncated)
	}
	if col.Parts[0].ReleaseDate > col.Parts[1].ReleaseDate {
		t.Fatalf("parts not sorted chronologically: %q vs %q", col.Parts[0].ReleaseDate, col.Parts[1].ReleaseDate)
	}

	meta, err := c1.LookupMovieReleaseMeta(ctx, 693134)
	if err != nil {
		t.Fatalf("LookupMovieReleaseMeta: %v", err)
	}
	if meta.CollectionID != 726871 || meta.CollectionName != "Epic Saga Collection" || meta.DigitalReleaseDate != "2026-04-14" {
		t.Fatalf("unexpected release meta: %+v", meta)
	}

	// Oversized (>2 MiB) response is rejected cleanly by decodeCappedJSON.
	if _, err := c1.Collection(ctx, 999999); !errors.Is(err, ErrTMDBUnavailable) {
		t.Fatalf("expected ErrTMDBUnavailable for >2 MiB payload, got %v", err)
	}

	if err := db1.Close(); err != nil {
		t.Fatalf("db1.Close: %v", err)
	}

	// Reopen SQLite cache with a brand-new Client: 12h cache hits without upstream HTTP calls.
	db2, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open #2: %v", err)
	}
	defer db2.Close()
	c2 := NewClient(db2, nil)
	c2.http = mockHTTP

	col2, err := c2.Collection(ctx, 726871)
	if err != nil || len(col2.Parts) != MaxCollectionParts {
		t.Fatalf("cached Collection failed: %+v err=%v", col2, err)
	}
	meta2, err := c2.LookupMovieReleaseMeta(ctx, 693134)
	if err != nil || meta2.DigitalReleaseDate != "2026-04-14" {
		t.Fatalf("cached LookupMovieReleaseMeta failed: %+v err=%v", meta2, err)
	}
	if collectionCalls.Load() != 1 || releaseMetaCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call each (cached in SQLite), got col=%d meta=%d", collectionCalls.Load(), releaseMetaCalls.Load())
	}
}
