package library

import (
	"context"
	"testing"
)

func TestDefaultRootRoutingAndFallback(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	mainRoot, err := f.svc.MainRoot(ctx)
	if err != nil {
		t.Fatalf("MainRoot: %v", err)
	}

	// Initially both movie and tv defaults point to mainRoot.
	for _, kind := range []string{"movie", "movies", "tv", "shows", "series", "any", "unknown"} {
		r, err := f.svc.DefaultRoot(ctx, kind)
		if err != nil {
			t.Fatalf("DefaultRoot(%q): %v", kind, err)
		}
		if r.ID != mainRoot.ID {
			t.Fatalf("DefaultRoot(%q) = %s, want main %s", kind, r.ID, mainRoot.ID)
		}
	}

	movieRoot := f.addRoot("movies-disk", KindMovie)
	tvRoot := f.addRoot("tv-disk", KindTV)

	if err := f.svc.SetDefault(ctx, KindMovie, movieRoot.ID); err != nil {
		t.Fatalf("SetDefault(movie): %v", err)
	}
	if err := f.svc.SetDefault(ctx, KindTV, tvRoot.ID); err != nil {
		t.Fatalf("SetDefault(tv): %v", err)
	}

	for _, kind := range []string{"movie", "MOVIE", "movies"} {
		r, err := f.svc.DefaultRoot(ctx, kind)
		if err != nil {
			t.Fatalf("DefaultRoot(%q): %v", kind, err)
		}
		if r.ID != movieRoot.ID {
			t.Fatalf("DefaultRoot(%q) = %s, want movieRoot %s", kind, r.ID, movieRoot.ID)
		}
	}
	for _, kind := range []string{"tv", "TV", "shows", "series"} {
		r, err := f.svc.DefaultRoot(ctx, kind)
		if err != nil {
			t.Fatalf("DefaultRoot(%q): %v", kind, err)
		}
		if r.ID != tvRoot.ID {
			t.Fatalf("DefaultRoot(%q) = %s, want tvRoot %s", kind, r.ID, tvRoot.ID)
		}
	}
	// Non-movie/tv kind falls back to MainRoot.
	if r, err := f.svc.DefaultRoot(ctx, "any"); err != nil || r.ID != mainRoot.ID {
		t.Fatalf("DefaultRoot(any) = (%s, %v), want main %s", r.ID, err, mainRoot.ID)
	}

	// Incompatible default (tv-only root assigned as movie default) falls back to MainRoot.
	f.exec("UPDATE library_root_config SET default_movie_root_id = ? WHERE singleton = 1", string(tvRoot.ID))
	if r, err := f.svc.DefaultRoot(ctx, "movie"); err != nil || r.ID != mainRoot.ID {
		t.Fatalf("DefaultRoot(movie) with tv-only root = (%s, %v), want main %s", r.ID, err, mainRoot.ID)
	}

	// Missing config row re-seeds and falls back to MainRoot.
	f.exec("DELETE FROM library_root_config")
	if r, err := f.svc.DefaultRoot(ctx, "movie"); err != nil || r.ID != mainRoot.ID {
		t.Fatalf("DefaultRoot(movie) with cleared config = (%s, %v), want main %s", r.ID, err, mainRoot.ID)
	}
}
