package library

import (
	"context"
	"os"
	"testing"
)

func TestMainFolderNotCreatedYetIsNotReportedAsUnmounted(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := os.Remove(f.main); err != nil {
		t.Fatal(err)
	}
	main := func() RootStatus {
		sts, err := f.svc.Statuses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sts {
			if s.IsMain {
				return s
			}
		}
		t.Fatal("no main folder")
		return RootStatus{}
	}
	if s := main(); s.Online || !s.NotCreated {
		t.Fatalf("empty library, folder never created: %+v", s)
	}

	f.title("movie", "A")
	if s := main(); s.Online || s.NotCreated {
		t.Fatalf("a folder that holds titles and is missing must stay offline: %+v", s)
	}
}

func TestMainFolderWhoseParentIsAlsoMissingIsNotCreatedYet(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := os.RemoveAll(f.base); err != nil {
		t.Fatal(err)
	}
	sts, err := f.svc.Statuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sts {
		if s.IsMain && (s.Online || !s.NotCreated) {
			t.Fatalf("default folder under a folder that does not exist yet either: %+v", s)
		}
	}
}
