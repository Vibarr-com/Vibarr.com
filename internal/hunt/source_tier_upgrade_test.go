package hunt

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
)

func TestUpgradeAllowsPreferredSourceTierStepWithoutFullScoreDelta(t *testing.T) {
	cases := []struct {
		name           string
		profileID      string
		curMQ          string
		curTitle       string
		curSizeGB      float64
		higherTitle    string
		higherSizeGB   float64
		sameTierTitle  string
		sameTierSizeGB float64
		downgradeRes   string
	}{
		{
			name:           "4k_bluray_to_remux",
			profileID:      "2160p-dv-remux",
			curMQ:          `{"resolution":"2160p","source":"bluray","codec":"hevc"}`,
			curTitle:       "Dune.2021.2160p.BluRay.HEVC-GRP",
			curSizeGB:      25.0,
			higherTitle:    "Dune.2021.2160p.REMUX.HEVC-GRP",
			higherSizeGB:   55.0,
			sameTierTitle:  "Dune.2021.2160p.BluRay.HEVC-OTHER",
			sameTierSizeGB: 26.0,
			downgradeRes:   "Dune.2021.1080p.REMUX.HEVC-GRP",
		},
		{
			name:           "1080p_bluray_to_webdl",
			profileID:      "1080p-direct",
			curMQ:          `{"resolution":"1080p","source":"bluray","codec":"hevc"}`,
			curTitle:       "Arrival.2016.1080p.BluRay.HEVC-GRP",
			curSizeGB:      6.0,
			higherTitle:    "Arrival.2016.1080p.WEB-DL.HEVC-GRP",
			higherSizeGB:   5.0,
			sameTierTitle:  "Arrival.2016.1080p.BluRay.HEVC-OTHER",
			sameTierSizeGB: 6.5,
			downgradeRes:   "Arrival.2016.720p.WEB-DL.HEVC-GRP",
		},
	}

	s := &Service{}
	allowed := map[string]bool{"usenet": true}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prof, ok := decision.FindProfile(tc.profileID)
			if !ok {
				t.Fatalf("profile %s not found", tc.profileID)
			}
			needsUp, minScore, curRes := evaluateSlotUpgrade(tc.curMQ, "", tc.curTitle, int64(tc.curSizeGB*(1<<30)), prof)
			if !needsUp {
				t.Fatalf("expected current slot to need upgrade")
			}

			curScore := minScore - minUpgradeScoreDelta
			higherEval := decision.Evaluate(decision.Parse(tc.higherTitle, tc.higherSizeGB), prof)
			if !higherEval.Accepted {
				t.Fatalf("expected higher-tier candidate to be accepted, reasons=%+v", higherEval.Reasons)
			}
			// Confirm the single source-tier jump is smaller than minUpgradeScoreDelta.
			if higherEval.Score <= curScore || higherEval.Score >= minScore {
				t.Fatalf("unexpected score delta: cur=%d higher=%d min=%d", curScore, higherEval.Score, minScore)
			}

			tgt := autoTarget{
				isUpgrade:        true,
				minUpgradeScore:  minScore,
				currentScore:     curScore,
				currentResRank:   curRes,
				currentRelease:   tc.curTitle,
				currentSource:    resolveSlotSource(tc.curMQ, "", tc.curTitle, int64(tc.curSizeGB*(1<<30))),
				preferredSources: prof.PreferredSources,
			}

			picked, _, _ := s.pickAutoCandidateForTarget([]Candidate{
				{ID: "up", ReleaseTitle: tc.higherTitle, Protocol: "usenet", Score: higherEval.Score, Accepted: true, SizeGB: tc.higherSizeGB},
			}, allowed, true, tgt)
			if picked == nil || picked.ID != "up" {
				t.Fatalf("expected higher preferred-source tier candidate to be picked, got %+v", picked)
			}

			// Same source tier with a small score bump must still require the full +15 delta.
			samePicked, _, _ := s.pickAutoCandidateForTarget([]Candidate{
				{ID: "same", ReleaseTitle: tc.sameTierTitle, Protocol: "usenet", Score: curScore + 8, Accepted: true, SizeGB: tc.sameTierSizeGB},
			}, allowed, true, tgt)
			if samePicked != nil {
				t.Fatalf("same-tier sidegrade below +15 delta must not be picked, got %+v", samePicked)
			}

			// Lower score despite higher source tier (e.g. losing Atmos/DV) must never be picked.
			lossPicked, _, _ := s.pickAutoCandidateForTarget([]Candidate{
				{ID: "loss", ReleaseTitle: tc.higherTitle, Protocol: "usenet", Score: curScore - 5, Accepted: true, SizeGB: tc.higherSizeGB},
			}, allowed, true, tgt)
			if lossPicked != nil {
				t.Fatalf("lower-scoring candidate must not be picked, got %+v", lossPicked)
			}

			// Lower resolution despite higher source tier must never be picked.
			downResPicked, _, _ := s.pickAutoCandidateForTarget([]Candidate{
				{ID: "downres", ReleaseTitle: tc.downgradeRes, Protocol: "usenet", Score: higherEval.Score, Accepted: true, SizeGB: tc.higherSizeGB},
			}, allowed, true, tgt)
			if downResPicked != nil {
				t.Fatalf("resolution downgrade must not be picked, got %+v", downResPicked)
			}
		})
	}
}

func TestPickUpgradeTargetsPopulatesSourceTierMetadata(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			 VALUES ('movie', 438631, 'Dune', 2021, 1, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		tid, _ := res.LastInsertId()
		_, err = tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, measured_quality, created_at, updated_at)
			 VALUES (?, '4K', '2160p-dv-remux', 'available', 'movies/Dune.2021.2160p.BluRay.HEVC.mkv', ?, '{"resolution":"2160p","source":"bluray","codec":"hevc"}', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`,
			tid, int64(25*(1<<30)))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := &Service{db: dbm}
	targets, _, err := svc.pickUpgradeTargets(ctx, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 {
		t.Fatalf("expected 1 upgrade target, got %d", len(targets))
	}
	if targets[0].currentSource != "bluray" {
		t.Fatalf("currentSource = %q, want bluray", targets[0].currentSource)
	}
	if len(targets[0].preferredSources) == 0 || targets[0].preferredSources[0] != "remux" {
		t.Fatalf("preferredSources = %v, want remux first", targets[0].preferredSources)
	}
}
