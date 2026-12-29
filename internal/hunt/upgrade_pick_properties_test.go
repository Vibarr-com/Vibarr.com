package hunt

import (
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

var (
	propRes     = []string{"480p", "720p", "1080p", "2160p"}
	propSources = []string{"HDTV", "WEBRip", "WEB-DL", "BluRay", "BluRay.REMUX"}
	propFixes   = []string{"", "", "PROPER", "REPACK", "REPACK2", "REPACK3", "REAL.PROPER"}
	propExtras  = []string{"", "", "", "HDCAM", "DDP5.1.Atmos", "HDR", "DV.HDR"}
	propGroups  = []string{"GRP", "OTHER", "THIRD"}
)

func propTitle(rng *rand.Rand) string {
	pick := func(xs []string) string { return xs[rng.Intn(len(xs))] }
	toks := []string{"Generated", "Title", "2021"}
	for _, tok := range []string{pick(propFixes), pick(propRes), pick(propSources), pick(propExtras), "x264"} {
		if tok != "" {
			toks = append(toks, tok)
		}
	}
	return strings.Join(toks, ".") + "-" + pick(propGroups)
}

func propPool(rng *rand.Rand, prof decision.IntentProfile, sizeGB float64) []Candidate {
	var out []Candidate
	seen := map[string]bool{}
	for len(out) < 14 {
		title := propTitle(rng)
		if seen[title] {
			continue
		}
		seen[title] = true
		v := decision.Evaluate(decision.Parse(title, sizeGB), prof)
		out = append(out, Candidate{
			ID: title, ReleaseTitle: title, Protocol: "usenet", SizeGB: sizeGB,
			Score: v.Score, Accepted: v.Accepted, Blocklisted: rng.Intn(9) == 0, Verdict: v,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return candidateBefore(out[i], out[j]) })
	return out
}

func propUpgradeTarget(current string, sizeBytes int64, prof decision.IntentProfile) (autoTarget, bool) {
	needs, minScore, curRes := evaluateSlotUpgrade("", current, current, sizeBytes, prof)
	if !needs {
		return autoTarget{}, false
	}
	tgt := autoTarget{isUpgrade: true, minUpgradeScore: minScore, currentResRank: curRes,
		currentRelease:   strings.ToLower(current),
		currentSource:    resolveSlotSource("", current, current, sizeBytes),
		preferredSources: prof.PreferredSources}
	if minScore > minUpgradeScoreDelta {
		tgt.currentScore = minScore - minUpgradeScoreDelta
	}
	return tgt, true
}

// An automatic upgrade only ever takes a release the profile accepts, never a blocklisted one, never a
// lower resolution or a lower score than the file in place, the choice does not depend on the order
// the indexers answered in, and repeated upgrades stop.
func TestAutomaticUpgradePickNeverDowngrades(t *testing.T) {
	const sizeGB = 4.0
	sizeBytes := int64(sizeGB * (1 << 30))
	s := &Service{}
	allowed := map[string]bool{"usenet": true}
	rounds := 400
	if testing.Short() || raceEnabled {
		rounds = 60
	}
	picks := 0
	for _, prof := range decision.BuiltinProfiles() {
		rng := rand.New(rand.NewSource(31))
		for round := 0; round < rounds; round++ {
			current := propTitle(rng)
			pool := propPool(rng, prof, sizeGB)
			seen := map[string]bool{strings.ToLower(current): true}
			for step := 0; ; step++ {
				if step > len(pool) {
					t.Fatalf("%s: upgrades from %q never settle", prof.ID, current)
				}
				tgt, needs := propUpgradeTarget(current, sizeBytes, prof)
				if !needs {
					break
				}
				picked, _, _ := s.pickAutoCandidateForTarget(pool, allowed, true, tgt)
				if picked == nil {
					break
				}
				cur := decision.Parse(current, sizeGB)
				curScore := decision.Evaluate(cur, prof).Score
				got := decision.Parse(picked.ReleaseTitle, sizeGB)
				switch {
				case !picked.Accepted || !decision.Evaluate(got, prof).Accepted:
					t.Fatalf("%s: picked %q, which the profile rejects", prof.ID, picked.ReleaseTitle)
				case picked.Blocklisted:
					t.Fatalf("%s: picked blocklisted %q", prof.ID, picked.ReleaseTitle)
				case resRank(got.Resolution) < resRank(cur.Resolution):
					t.Fatalf("%s: %q replaced by lower resolution %q", prof.ID, current, picked.ReleaseTitle)
				case picked.Score <= curScore:
					t.Fatalf("%s: %q (score %d) replaced by %q (score %d)", prof.ID, current, curScore, picked.ReleaseTitle, picked.Score)
				case seen[strings.ToLower(picked.ReleaseTitle)]:
					t.Fatalf("%s: %q grabbed twice", prof.ID, picked.ReleaseTitle)
				}
				shuffled := append([]Candidate{}, pool...)
				rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
				sort.SliceStable(shuffled, func(i, j int) bool { return candidateBefore(shuffled[i], shuffled[j]) })
				if again, _, _ := s.pickAutoCandidateForTarget(shuffled, allowed, true, tgt); again == nil || again.ReleaseTitle != picked.ReleaseTitle {
					t.Fatalf("%s: pick for %q depends on candidate order", prof.ID, current)
				}
				seen[strings.ToLower(picked.ReleaseTitle)] = true
				current = picked.ReleaseTitle
				picks++
			}
		}
	}
	if picks < rounds/4 {
		t.Fatalf("only %d upgrades were picked; the generated pools no longer exercise the picker", picks)
	}
}

// A file already at the profile's preferred resolution from its top source, or at a higher resolution,
// is never searched for an upgrade.
func TestCutoffStopsUpgrades(t *testing.T) {
	sourceToken := map[string]string{"remux": "BluRay.REMUX", "bluray": "BluRay", "web-dl": "WEB-DL", "webrip": "WEBRip", "hdtv": "HDTV"}
	for _, prof := range decision.BuiltinProfiles() {
		want := resRank(prof.PreferredRes)
		if want == 0 || len(prof.PreferredSources) == 0 {
			continue
		}
		top, ok := sourceToken[strings.ToLower(prof.PreferredSources[0])]
		if !ok {
			continue
		}
		for _, fix := range propFixes {
			for _, res := range propRes {
				if resRank(res) < want {
					continue
				}
				name := strings.ReplaceAll("Generated.Title.2021."+fix+"."+res+"."+top+".x264-GRP", "..", ".")
				if needs, _, _ := evaluateSlotUpgrade("", name, name, 4<<30, prof); needs && resRank(res) == want {
					t.Errorf("%s: %q is at the cutoff but still asks for an upgrade", prof.ID, name)
				} else if needs {
					t.Errorf("%s: %q is above the preferred resolution but still asks for an upgrade", prof.ID, name)
				}
			}
		}
	}
}
