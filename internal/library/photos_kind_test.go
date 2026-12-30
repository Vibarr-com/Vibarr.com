package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKindPhotosSupport(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	for _, alias := range []string{"photos", "photo", "pictures", "images", "gifs", "  PHOTOS  "} {
		got, err := normalizeKind(alias)
		if err != nil || got != KindPhotos {
			t.Fatalf("normalizeKind(%q) = (%q, %v), want (%q, nil)", alias, got, err, KindPhotos)
		}
	}

	if _, err := normalizeKind("music"); !errors.Is(err, ErrRootInvalid) || !strings.Contains(err.Error(), "photos") {
		t.Fatalf("normalizeKind(music) = %v, want ErrRootInvalid mentioning photos", err)
	}

	photosRoot := f.addRoot("photos-disk", KindPhotos)
	if photosRoot.MediaKind != KindPhotos {
		t.Fatalf("MediaKind = %q, want %q", photosRoot.MediaKind, KindPhotos)
	}
	if photosRoot.Accepts("movie") {
		t.Fatal("photos root must not accept movie")
	}
	if photosRoot.Accepts("tv") {
		t.Fatal("photos root must not accept tv")
	}
	if photosRoot.Accepts("other") {
		t.Fatal("non-main photos root must not accept other")
	}

	// Adding a photos root must not create Movies or TV folders inside it.
	for _, sub := range []string{"Movies", "TV"} {
		if _, err := os.Stat(filepath.Join(photosRoot.Path, sub)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected %s directory created in photos root", sub)
		}
	}

	if err := f.svc.SetDefault(ctx, KindMovie, photosRoot.ID); !errors.Is(err, ErrKindMismatch) {
		t.Fatalf("SetDefault(movie, photosRoot) = %v, want ErrKindMismatch", err)
	}
	if err := f.svc.SetDefault(ctx, KindTV, photosRoot.ID); !errors.Is(err, ErrKindMismatch) {
		t.Fatalf("SetDefault(tv, photosRoot) = %v, want ErrKindMismatch", err)
	}
	if err := f.svc.SetDefault(ctx, KindPhotos, photosRoot.ID); !errors.Is(err, ErrRootInvalid) {
		t.Fatalf("SetDefault(photos, photosRoot) = %v, want ErrRootInvalid", err)
	}
}
