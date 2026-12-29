package hunt

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// starterTemplates mirrors the starter templates offered by the profile editor.
func starterTemplates() []decision.IntentProfile {
	flags := []string{"cam", "ts", "screener", "br_disk", "3d", "hardcoded_subs", "ai_upscale", "sample"}
	return []decision.IntentProfile{
		{ID: "tpl-1080p-quality", Name: "Template 1080p Quality", PreferredRes: "1080p", AllowedRes: []string{"1080p"},
			PreferredSources: []string{"bluray", "web-dl"}, PreferAtmos: true, AvoidHDX265: true, MaxSizeGB: 18, HardRejectFlags: flags},
		{ID: "tpl-4k-hdr-safe", Name: "Template 4K HDR Safe", PreferredRes: "2160p", AllowedRes: []string{"2160p"},
			PreferredSources: []string{"remux", "bluray", "web-dl"}, PreferHDR: true, PreferAtmos: true, MaxSizeGB: 65,
			HardRejectFlags: append(append([]string{}, flags...), "dv_no_fallback")},
		{ID: "tpl-space-saver", Name: "Template Space-Saver", PreferredRes: "1080p", AllowedRes: []string{"1080p", "720p"},
			PreferredSources: []string{"web-dl", "bluray", "webrip"}, PreferCompactCodec: true, MaxSizeGB: 6, HardRejectFlags: flags},
	}
}

// simUniverse builds every release that can ever show up for one movie.
func simUniverse(movie string) []indexers.SearchResult {
	dotted := strings.ReplaceAll(movie, " ", ".")
	type src struct {
		token string
		gb    map[string]float64
	}
	sources := []src{
		{"HDTV", map[string]float64{"720p": 1.2, "1080p": 2.5}},
		{"WEBRip", map[string]float64{"720p": 1.4, "1080p": 3, "2160p": 9}},
		{"WEB-DL", map[string]float64{"720p": 2, "1080p": 5, "2160p": 16}},
		{"BluRay", map[string]float64{"720p": 4, "1080p": 9, "2160p": 22}},
		{"BluRay.REMUX", map[string]float64{"1080p": 17, "2160p": 55}},
	}
	var out []indexers.SearchResult
	id := int64(0)
	for _, s := range sources {
		for _, res := range []string{"720p", "1080p", "2160p"} {
			gb, ok := s.gb[res]
			if !ok {
				continue
			}
			hdrs := []string{""}
			if res == "2160p" {
				hdrs = []string{"", "HDR", "DV.HDR"}
			}
			for _, hdr := range hdrs {
				for _, audio := range []string{"", "DDP5.1.Atmos", "TrueHD.7.1.Atmos"} {
					if audio == "DDP5.1.Atmos" && !strings.HasPrefix(s.token, "WEB") {
						continue
					}
					for _, codec := range []string{"x264", "x265"} {
						for _, fix := range []string{"", "PROPER", "REPACK"} {
							if (fix == "REPACK" && codec == "x264") || (fix == "PROPER" && codec == "x265") {
								continue
							}
							toks := []string{dotted, "2020"}
							for _, tok := range []string{fix, res, s.token, hdr, audio, codec} {
								if tok != "" {
									toks = append(toks, tok)
								}
							}
							id++
							proto := "newznab"
							if id%4 == 0 {
								proto = "torznab"
							}
							out = append(out, indexers.SearchResult{
								IndexerID: 1 + id%2, IndexerName: fmt.Sprintf("Idx%d", 1+id%2), Protocol: proto,
								Title: strings.Join(toks, ".") + "-GRP", SizeGB: gb, Seeders: 20, SeedersKnown: proto == "torznab",
								Link: fmt.Sprintf("http://idx.invalid/%d", id),
							})
						}
					}
				}
			}
		}
	}
	return out
}

// releaseTrait gives each release a fixed hidden property, the way real releases are consistently
// broken or mislabelled: 0 fine, 1 lower resolution than its name claims, 2 always fails and is
// blocklisted, 3 always fails without being blocklisted (held for review, import error).
func releaseTrait(title string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(title)))
	switch h.Sum32() % 10 {
	case 0:
		return 1
	case 1:
		return 2
	case 2:
		return 3
	}
	return 0
}

func measuredQuality(title string, liar bool) string {
	p := decision.Parse(title, 0)
	if liar {
		lower := map[string]string{"2160p": "1080p", "1080p": "720p", "720p": "480p"}
		if l, ok := lower[p.Resolution]; ok {
			p.Resolution = l
		}
	}
	b, _ := json.Marshal(struct {
		Resolution string   `json:"resolution"`
		Source     string   `json:"source"`
		Codec      string   `json:"codec"`
		HDR        []string `json:"hdr,omitempty"`
		Audio      []string `json:"audio,omitempty"`
	}{p.Resolution, p.Source, p.Codec, p.HDR, p.Audio})
	return string(b)
}

type simGrab struct {
	round   int
	release string
	score   int
	upgrade bool
	result  string
}

type simSlot struct {
	movie    string
	slotID   int64
	titleID  int64
	grabs    []simGrab
	imported []string
	measured string
}

func (s *simSlot) sequence() string {
	var b strings.Builder
	for _, g := range s.grabs {
		fmt.Fprintf(&b, "\n    round %d: %s (score %d, upgrade=%v) -> %s", g.round, g.release, g.score, g.upgrade, g.result)
	}
	return b.String()
}

type simResult struct {
	maxGrabs, maxImports, totalGrabs int
	maxSameReleaseGrabs              int
	violations                       []string
}

// runUpgradeSimulation drives the real auto-hunt against a randomly changing pool, importing or
// failing each grabbed release and feeding the measured quality back into the slot.
func runUpgradeSimulation(t *testing.T, prof decision.IntentProfile, seed int64, rounds int) simResult {
	t.Helper()
	fs := &fakeSearcher{}
	dbm, movSvc, _, dlSvc, h := newTestEnv(t, fs)
	ctx := context.Background()
	rng := rand.New(rand.NewSource(seed))

	addHeldProvider(t, dlSvc, "Sim")
	if _, exists := decision.Resolve(ctx, dbm, prof.ID); !exists {
		created, err := decision.NewStore(dbm).Create(ctx, prof)
		if err != nil {
			t.Fatalf("create profile %q: %v", prof.Name, err)
		}
		prof = created
	}

	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	h.SetClock(func() time.Time { return now })

	slots := map[int64]*simSlot{}
	var universe []indexers.SearchResult
	for _, name := range []string{"Convergence Alpha", "Convergence Bravo"} {
		m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: name, Year: 2020, Slots: []movies.SlotInput{{Label: "main", Profile: prof.ID}}})
		if err != nil {
			t.Fatalf("AddMovie: %v", err)
		}
		slots[m.Slots[0].ID] = &simSlot{movie: name, slotID: m.Slots[0].ID, titleID: m.ID}
		universe = append(universe, simUniverse(name)...)
	}

	var res simResult
	violate := func(s *simSlot, format string, args ...any) {
		res.violations = append(res.violations, fmt.Sprintf("%s [%s, seed %d]: %s%s", prof.Name, s.movie, seed, fmt.Sprintf(format, args...), s.sequence()))
	}
	score := func(title string) int { return decision.Evaluate(decision.Parse(title, 0), prof).Score }
	cutoffMet := func(measured string) bool {
		var mq struct{ Resolution, Source string }
		_ = json.Unmarshal([]byte(measured), &mq)
		return mq.Resolution == prof.PreferredRes && len(prof.PreferredSources) > 0 && mq.Source == prof.PreferredSources[0]
	}

	meetsCutoff := make([]bool, len(universe))
	for i, r := range universe {
		meetsCutoff[i] = cutoffMet(measuredQuality(r.Title, false))
	}

	for round := 1; round <= rounds; round++ {
		now = now.Add(7 * time.Hour)
		// First half: a thin random pool without any cutoff-meeting release, which forces step-by-step
		// upgrades. Then a thin pool of everything. The last eighth offers every release at once, so
		// anything still worth grabbing is visible.
		pool := universe
		if round <= rounds-rounds/8 {
			pool = nil
			for i, r := range universe {
				if rng.Intn(100) >= 8 || (round <= rounds/2 && meetsCutoff[i]) {
					continue
				}
				pool = append(pool, r)
			}
		}
		fs.results = pool
		rep, err := h.AutoHunt(ctx, AutoHuntOptions{MaxItems: 10, MinRetryHours: 6, IncludeUpgrades: true})
		if err != nil {
			t.Fatalf("AutoHunt round %d: %v", round, err)
		}
		for _, item := range rep.Items {
			if item.Outcome != "grabbed" {
				continue
			}
			s := slots[item.TargetID]
			upgrade := len(s.imported) > 0
			g := simGrab{round: round, release: item.Release, score: score(item.Release), upgrade: upgrade}

			if upgrade {
				current := s.imported[len(s.imported)-1]
				if cutoffMet(s.measured) {
					violate(s, "grabbed %q although the cutoff was already met by %s", item.Release, s.measured)
				}
				if g.score <= score(current) {
					violate(s, "grabbed %q (score %d) which is not better than current %q (score %d)", item.Release, g.score, current, score(current))
				}
			}
			for _, prev := range s.imported {
				if strings.EqualFold(prev, item.Release) {
					violate(s, "grabbed %q again after it was already imported", item.Release)
				}
			}
			same := 1
			for _, prev := range s.grabs {
				if strings.EqualFold(prev.release, item.Release) {
					same++
					if prev.result == "failed+blocklisted" {
						violate(s, "grabbed blocklisted release %q again", item.Release)
					}
				}
			}
			res.maxSameReleaseGrabs = max(res.maxSameReleaseGrabs, same)

			var dlID int64
			if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM downloads WHERE slot_id = ? AND state = 'grabbed' ORDER BY id DESC LIMIT 1", s.slotID).Scan(&dlID); err != nil {
				t.Fatalf("round %d: no grabbed download for slot %d: %v", round, s.slotID, err)
			}
			trait := releaseTrait(item.Release)
			stamp := now.Format(time.RFC3339Nano)
			err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				if trait >= 2 {
					g.result = "failed"
					if _, err := tx.ExecContext(ctx, "UPDATE downloads SET state = 'failed', last_error = 'simulated failure', updated_at = ? WHERE id = ?", stamp, dlID); err != nil {
						return err
					}
					downloads.ReleaseGrabbedTargetsTx(ctx, tx, dlID, &s.titleID, s.slotID, 0, stamp)
					if trait == 2 {
						g.result = "failed+blocklisted"
						_, err := tx.ExecContext(ctx, "INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, '', 'movie', 'simulated', ?)", item.Release, stamp)
						return err
					}
					return nil
				}
				g.result = "imported"
				s.measured = measuredQuality(item.Release, trait == 1)
				if trait == 1 {
					g.result = "imported, measured lower: " + s.measured
				}
				s.imported = append(s.imported, item.Release)
				if _, err := tx.ExecContext(ctx, "UPDATE downloads SET state = 'imported', updated_at = ? WHERE id = ?", stamp, dlID); err != nil {
					return err
				}
				path := fmt.Sprintf("Movies/%s (2020)/%s (2020).mkv", s.movie, s.movie)
				_, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, updated_at = ? WHERE id = ?",
					path, int64(4)<<30, s.measured, stamp, s.slotID)
				return err
			})
			if err != nil {
				t.Fatalf("round %d: settle download: %v", round, err)
			}
			s.grabs = append(s.grabs, g)
			if round > rounds-rounds/16 {
				violate(s, "still grabbing in round %d of %d with every release on offer", round, rounds)
			}
		}
	}
	for _, s := range slots {
		res.maxGrabs = max(res.maxGrabs, len(s.grabs))
		res.maxImports = max(res.maxImports, len(s.imported))
		res.totalGrabs += len(s.grabs)
	}
	return res
}

func simulationProfiles() []decision.IntentProfile {
	return append(append([]decision.IntentProfile{}, decision.BuiltinProfiles()...), starterTemplates()...)
}

// Every built-in profile and starter template must settle: no grab once the cutoff is met, never an
// equal or worse release, never the same release twice after import, never a blocklisted release.
func TestUpgradeHuntConverges(t *testing.T) {
	seeds, rounds := []int64{1}, 48
	if raceEnabled {
		rounds = 24
	}
	if os.Getenv("VIBARR_LONG_TESTS") == "1" {
		seeds, rounds = []int64{1, 2, 3, 4, 5, 6, 7, 8}, 320
	}
	for _, prof := range simulationProfiles() {
		worst := simResult{}
		for _, seed := range seeds {
			r := runUpgradeSimulation(t, prof, seed, rounds)
			worst.maxGrabs = max(worst.maxGrabs, r.maxGrabs)
			worst.maxImports = max(worst.maxImports, r.maxImports)
			worst.maxSameReleaseGrabs = max(worst.maxSameReleaseGrabs, r.maxSameReleaseGrabs)
			worst.totalGrabs += r.totalGrabs
			worst.violations = append(worst.violations, r.violations...)
		}
		t.Logf("%-28s max grabs per movie %d, max imports per movie %d, most grabs of one release %d, total grabs %d, violations %d",
			prof.Name, worst.maxGrabs, worst.maxImports, worst.maxSameReleaseGrabs, worst.totalGrabs, len(worst.violations))
		for i, v := range worst.violations {
			if i == 3 {
				t.Errorf("%s: %d more violations not shown", prof.Name, len(worst.violations)-3)
				break
			}
			t.Errorf("%s", v)
		}
		if worst.maxSameReleaseGrabs > 2 {
			t.Errorf("%s: one release was grabbed %d times for the same movie", prof.Name, worst.maxSameReleaseGrabs)
		}
	}
}
