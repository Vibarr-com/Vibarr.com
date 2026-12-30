package hunt

import (
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

func TestUpgradeAllowsSameGroupProperOrRepackWithoutFullScoreDelta(t *testing.T) {
	prof, ok := decision.FindProfile("1080p-direct")
	if !ok {
		t.Fatal("1080p-direct profile not found")
	}
	curTitle := "Dune.2021.1080p.WEB-DL.H265-GRP"
	repackSameGroup := "Dune.2021.1080p.WEB-DL.H265.REPACK-GRP"
	repackOtherGroup := "Dune.2021.1080p.WEB-DL.H265.REPACK-OTHER"

	curEval := decision.Evaluate(decision.Parse(curTitle, 5.0), prof)
	repackSameEval := decision.Evaluate(decision.Parse(repackSameGroup, 5.0), prof)
	repackOtherEval := decision.Evaluate(decision.Parse(repackOtherGroup, 5.0), prof)

	// Sanity check: PROPER/REPACK bonus is smaller than minUpgradeScoreDelta (15).
	if repackSameEval.Score-curEval.Score >= minUpgradeScoreDelta || repackSameEval.Score <= curEval.Score {
		t.Fatalf("unexpected score delta: cur=%d repack=%d delta=%d", curEval.Score, repackSameEval.Score, minUpgradeScoreDelta)
	}

	s := &Service{}
	allowed := map[string]bool{"usenet": true}
	tgt := autoTarget{
		isUpgrade:       true,
		minUpgradeScore: curEval.Score + minUpgradeScoreDelta,
		currentResRank:  resRank("1080p"),
		currentRelease:  curTitle,
	}

	// Same group REPACK should be selected as an upgrade.
	picked, _, _ := s.pickAutoCandidateForTarget([]Candidate{
		{ID: "c1", ReleaseTitle: repackSameGroup, Protocol: "usenet", Score: repackSameEval.Score, Accepted: true, SizeGB: 5.0},
	}, allowed, true, tgt)
	if picked == nil || picked.ID != "c1" {
		t.Fatalf("expected same-group REPACK to be picked as upgrade, got %+v", picked)
	}

	// Different group REPACK below +15 margin must NOT trigger an upgrade.
	pickedOther, _, _ := s.pickAutoCandidateForTarget([]Candidate{
		{ID: "c2", ReleaseTitle: repackOtherGroup, Protocol: "usenet", Score: repackOtherEval.Score, Accepted: true, SizeGB: 5.0},
	}, allowed, true, tgt)
	if pickedOther != nil {
		t.Fatalf("different-group REPACK below score delta must not be picked, got %+v", pickedOther)
	}

	// Once REPACK is installed, another REPACK (same rank) must NOT re-upgrade (no loop).
	tgtAfter := autoTarget{
		isUpgrade:       true,
		minUpgradeScore: repackSameEval.Score + minUpgradeScoreDelta,
		currentResRank:  resRank("1080p"),
		currentRelease:  repackSameGroup,
	}
	pickedLoop, _, _ := s.pickAutoCandidateForTarget([]Candidate{
		{ID: "c3", ReleaseTitle: "Dune.2021.1080p.WEB-DL.H265.PROPER-GRP", Protocol: "usenet", Score: repackSameEval.Score, Accepted: true, SizeGB: 5.0},
	}, allowed, true, tgtAfter)
	if pickedLoop != nil {
		t.Fatalf("same-rank PROPER/REPACK must not trigger an upgrade loop, got %+v", pickedLoop)
	}
}
