package decision

import (
	"math/rand"
	"testing"
)

// Whatever shape a title claims and whatever episode count the caller passes, an accepted release
// stays within the per-item size limit times a bounded number of episodes, and a single episode or
// movie is always held to the plain limit.
func TestAcceptedSizeStaysWithinPackLimit(t *testing.T) {
	shapes := []struct {
		token  string
		single bool
	}{
		{"2021", true}, {"S01E01", true}, {"S01E01.Episode.Title", true}, {"2024.03.01", true},
		{"S01E01E02", false}, {"S01E01-E10", false}, {"S01E01-E999", true}, {"S01E05-E02", true},
		{"S01", false}, {"S01-S05", false}, {"S01-S99", false}, {"Season.1-3", false},
		{"Complete.Series", false}, {"S01.COMPLETE", false},
	}
	counts := []int{0, 1, 2, 24, 500, 1 << 30, -5}
	rng := rand.New(rand.NewSource(99))
	for _, prof := range allTestProfiles() {
		if prof.MaxSizeGB <= 0 {
			continue
		}
		res := prof.PreferredRes
		if res == "" {
			res = "1080p"
		}
		for i := 0; i < propertyRounds(3000); i++ {
			shape := shapes[rng.Intn(len(shapes))]
			size := []float64{0.2, 1, prof.MaxSizeGB, prof.MaxSizeGB + 0.01, prof.MaxSizeGB * 7.9, prof.MaxSizeGB * 8.1,
				prof.MaxSizeGB * 199, prof.MaxSizeGB * 201, prof.MaxSizeGB * 5000}[rng.Intn(9)]
			in := CandidateInput{
				Title:        "Show.Name." + shape.token + "." + res + ".WEB-DL.DDP5.1.H.264-GRP",
				SizeGB:       size,
				EpisodeCount: counts[rng.Intn(len(counts))],
			}
			v := Rank([]CandidateInput{in}, prof)[0]
			if !v.Accepted {
				continue
			}
			if size > prof.MaxSizeGB*maxPackEpisodes {
				t.Fatalf("%s accepted %q at %.1f GB, over %d times the %.1f GB limit", prof.ID, in.Title, size, maxPackEpisodes, prof.MaxSizeGB)
			}
			if shape.single && size > prof.MaxSizeGB {
				t.Fatalf("%s accepted single item %q (episode count %d) at %.2f GB over the %.1f GB limit",
					prof.ID, in.Title, in.EpisodeCount, size, prof.MaxSizeGB)
			}
			if eps, _ := packEpisodes(v.Release); size > prof.MaxSizeGB*float64(eps) {
				t.Fatalf("%s accepted %q at %.1f GB over %d x %.1f GB", prof.ID, in.Title, size, eps, prof.MaxSizeGB)
			}
		}
	}
}
