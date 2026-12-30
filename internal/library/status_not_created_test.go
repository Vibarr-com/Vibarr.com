package library

import (
	"context"
	"os"
	"testing"
)

func TestStatusesMissingEmptyMainFolderIsNotCreatedYet(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := os.RemoveAll(f.main); err != nil {
		t.Fatal(err)
	}
	main, _ := f.svc.MainRoot(ctx)

	st := statusOf(t, f, main.ID)
	if !st.NotCreated || st.Online {
		t.Fatalf("missing main folder with nothing in it must read as not created yet: %+v", st)
	}
	if st.Problem == "" || st.Problem == "the folder cannot be reached (is the drive or share mounted?)" {
		t.Fatalf("problem text must say the folder is not created yet: %q", st.Problem)
	}

	f.slot(f.title("movie", "A"), "HD", "Movies/A/a.mkv", nil)
	if st := statusOf(t, f, main.ID); st.NotCreated {
		t.Fatalf("a main folder that holds titles and is gone is offline, not new: %+v", st)
	}
}

func TestStatusesMissingExtraFolderStaysOffline(t *testing.T) {
	f := newFixture(t)
	nas := f.addRoot("nas", KindAny)
	if err := os.RemoveAll(nas.Path); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, f, nas.ID); st.NotCreated || st.Online {
		t.Fatalf("an added folder that disappears is offline: %+v", st)
	}
}

func statusOf(t *testing.T, f *fixture, id RootID) RootStatus {
	t.Helper()
	sts, err := f.svc.Statuses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sts {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("folder %s not listed", id)
	return RootStatus{}
}
