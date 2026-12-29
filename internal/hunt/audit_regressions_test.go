package hunt

import (
	"testing"
	"time"
)

func TestIdentityRejectsEmptyParsedSeriesOrMovieTitle(t *testing.T) {
	epTarget := TargetIdentity{
		Kind:    TargetEpisode,
		Title:   "Breaking Bad",
		Year:    2008,
		Season:  1,
		Episode: 5,
	}
	for _, rel := range []string{
		"S01E05.1080p.WEB-DL.x264-GRP",
		"[GRP] S01E05 1080p",
	} {
		ok, reason := MatchIdentity(rel, epTarget)
		if ok {
			t.Fatalf("release %q with no series title must not match %q (reason=%q)", rel, epTarget.Title, reason)
		}
	}

	movTarget := TargetIdentity{
		Kind:  TargetMovieSlot,
		Title: "Dune",
		Year:  2021,
	}
	if ok, _ := MatchIdentity("1080p.WEB-DL.x264-GRP", movTarget); ok {
		t.Fatal("movie release with no parsed title must not match Dune")
	}
}

func TestCandidateStoreKeepsTopRankedCandidateFreshest(t *testing.T) {
	st := NewStore(10*time.Minute, 3)
	in := []Candidate{
		{ReleaseTitle: "Best.Release.2160p-GRP"},
		{ReleaseTitle: "Second.Release.1080p-GRP"},
		{ReleaseTitle: "Third.Release.720p-GRP"},
		{ReleaseTitle: "Fourth.Release.480p-GRP"},
	}
	stored, _ := st.PutSet(TargetMovieSlot, 1, in)
	if len(stored) != 4 {
		t.Fatalf("stored len = %d, want 4", len(stored))
	}
	// Capacity is 3: the #1 best candidate (stored[0]) must survive eviction while the worst (stored[3]) is evicted.
	if _, ok := st.Get(stored[0].ID); !ok {
		t.Fatal("top-ranked candidate was evicted instead of staying freshest")
	}
	if _, ok := st.Get(stored[3].ID); ok {
		t.Fatal("lowest-ranked candidate should have been evicted first when over cap")
	}
}
