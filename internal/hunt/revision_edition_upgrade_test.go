package hunt

import (
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

// A third repack from the same group replaces the second one in place, and never the other way round.
func TestLaterRepackReplacesEarlierRepack(t *testing.T) {
	prof, ok := decision.FindProfile("1080p-direct")
	if !ok {
		t.Fatal("1080p-direct profile not found")
	}
	repack2 := "Show.Name.S01E05.REPACK2.1080p.WEB.h264-GRP"
	repack3 := "Show.Name.S01E05.REPACK3.1080p.WEB.h264-GRP"
	score := func(title string) int { return decision.Evaluate(decision.Parse(title, 2), prof).Score }
	if !isProperRepackUpgrade(repack2, repack3, score(repack2), score(repack3)) {
		t.Errorf("REPACK3 (score %d) does not replace REPACK2 (score %d)", score(repack3), score(repack2))
	}
	if isProperRepackUpgrade(repack3, repack2, score(repack3), score(repack2)) {
		t.Error("REPACK2 replaces REPACK3")
	}
	s := &Service{}
	tgt := autoTarget{isUpgrade: true, minUpgradeScore: score(repack2) + minUpgradeScoreDelta, currentScore: score(repack2),
		currentResRank: resRank("1080p"), currentRelease: "show.name.s01e05.repack2.1080p.web.h264-grp"}
	picked, _, _ := s.pickAutoCandidateForTarget([]Candidate{
		{ID: "same", ReleaseTitle: repack2, Protocol: "usenet", Score: score(repack2), Accepted: true, SizeGB: 2},
		{ID: "newer", ReleaseTitle: repack3, Protocol: "usenet", Score: score(repack3), Accepted: true, SizeGB: 2},
	}, map[string]bool{"usenet": true}, true, tgt)
	if picked == nil || picked.ID != "newer" {
		t.Errorf("picked %+v, want the REPACK3", picked)
	}
}

// A slot that asks for the extended version takes a release that carries the tag before the year.
func TestEditionSlotMatchesTagBeforeYear(t *testing.T) {
	tgt := TargetIdentity{Kind: TargetMovieSlot, Title: "The Long Journey", Year: 2001, Edition: "Extended"}
	for title, want := range map[string]bool{
		"The.Long.Journey.EXTENDED.2001.1080p.BluRay.x264-GRP": true,
		"The.Long.Journey.2001.EXTENDED.1080p.BluRay.x264-GRP": true,
		"The.Long.Journey.2001.1080p.BluRay.x264-GRP":          false,
	} {
		if ok, why := MatchIdentity(title, tgt); !ok {
			t.Errorf("%q: not recognised as the movie (%s)", title, why)
		}
		if got := editionMatches(tgt.Edition, decision.Parse(title, 0).Edition, title); got != want {
			t.Errorf("%q: edition match %v, want %v", title, got, want)
		}
	}
}
