package decision

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// starterTemplateProfiles mirrors the starter templates the profile editor offers, so the
// properties below hold for them as well as for the built-in profiles.
func starterTemplateProfiles() []IntentProfile {
	flags := []string{"cam", "ts", "screener", "br_disk", "3d", "hardcoded_subs", "ai_upscale", "sample"}
	return []IntentProfile{
		{ID: "tpl-1080p-quality", Name: "1080p Quality", PreferredRes: "1080p", AllowedRes: []string{"1080p"},
			PreferredSources: []string{"bluray", "web-dl"}, PreferAtmos: true, AvoidHDX265: true, MaxSizeGB: 18, HardRejectFlags: flags},
		{ID: "tpl-4k-hdr-safe", Name: "4K HDR Safe", PreferredRes: "2160p", AllowedRes: []string{"2160p"},
			PreferredSources: []string{"remux", "bluray", "web-dl"}, PreferHDR: true, PreferAtmos: true, MaxSizeGB: 65,
			HardRejectFlags: append(append([]string{}, flags...), "dv_no_fallback")},
		{ID: "tpl-space-saver", Name: "Space-Saver 1080p HEVC", PreferredRes: "1080p", AllowedRes: []string{"1080p", "720p"},
			PreferredSources: []string{"web-dl", "bluray", "webrip"}, PreferCompactCodec: true, MaxSizeGB: 6, HardRejectFlags: flags},
	}
}

// propertyRounds scales the generated-input tests: a fast fixed-seed subset by default (smaller
// still under the race detector) and a ten times longer run when VIBARR_LONG_TESTS=1.
func propertyRounds(n int) int {
	if os.Getenv("VIBARR_LONG_TESTS") == "1" {
		return n * 10
	}
	if raceEnabled {
		return max(1, n/5)
	}
	return n
}

func allTestProfiles() []IntentProfile {
	profs := append([]IntentProfile{}, BuiltinProfiles()...)
	for _, p := range starterTemplateProfiles() {
		p.PreferredProtocol = "usenet"
		profs = append(profs, p)
	}
	return profs
}

// releaseParts is one generated release, kept as separate axes so a single axis can be improved.
type releaseParts struct {
	res, source, hdr, audio, codec, fix, protocol string
	junk                                          string
	sizeGB                                        float64
}

func (p releaseParts) title() string {
	toks := []string{"Generated", "Title", "2021"}
	for _, t := range []string{p.junk, p.fix, p.res, p.source, p.hdr, p.audio, p.codec} {
		if t != "" {
			toks = append(toks, t)
		}
	}
	return strings.Join(toks, ".") + "-GRP"
}

func (p releaseParts) candidate() CandidateInput {
	return CandidateInput{Title: p.title(), SizeGB: p.sizeGB, Protocol: p.protocol}
}

var (
	genRes      = []string{"", "480p", "720p", "1080p", "2160p"}
	genSources  = []string{"", "HDTV", "WEBRip", "WEB-DL", "BluRay", "BluRay.REMUX"}
	genHDR      = []string{"", "HDR", "HDR10Plus", "DV.HDR", "DV.HDR10Plus"}
	genAudio    = []string{"", "AAC2.0", "DDP5.1", "DDP5.1.Atmos", "DTS-HD.MA.5.1", "TrueHD.7.1.Atmos"}
	genCodecs   = []string{"", "x264", "x265", "AV1"}
	genFix      = []string{"", "PROPER", "REPACK2", "REAL.PROPER"}
	genJunk     = []string{"", "", "", "", "HDCAM", "TS", "DVDSCR", "3D", "HC", "COMPLETE.BLURAY", "Sample", "AI.Upscale"}
	genProtocol = []string{"", "usenet", "torrent"}
)

func randomParts(rng *rand.Rand) releaseParts {
	pick := func(xs []string) string { return xs[rng.Intn(len(xs))] }
	return releaseParts{
		res: pick(genRes), source: pick(genSources), hdr: pick(genHDR), audio: pick(genAudio), codec: pick(genCodecs),
		fix: pick(genFix), junk: pick(genJunk), protocol: pick(genProtocol),
		sizeGB: []float64{0, 0.05, 1.5, 4, 9, 20, 45, 80, 120}[rng.Intn(9)],
	}
}

func verdictKey(v DecisionVerdict) string {
	return fmt.Sprintf("%v|%d|%s|%.3f|%s", v.Accepted, v.Score, v.Release.Raw, v.Release.SizeGB, v.Release.Protocol)
}

func TestRankIsDeterministicAndOrderIndependent(t *testing.T) {
	rng := rand.New(rand.NewSource(20240611))
	for _, prof := range allTestProfiles() {
		for round := 0; round < propertyRounds(10); round++ {
			pool := make([]CandidateInput, 0, 24)
			for i := 0; i < 12; i++ {
				p := randomParts(rng)
				pool = append(pool, p.candidate())
				// Same quality under another name forces equal scores, the case where input order could leak.
				twin := p.candidate()
				twin.Title = strings.Replace(twin.Title, "Generated.Title", "Generated.Title.The", 1)
				pool = append(pool, twin)
			}
			want := Rank(pool, prof)
			for i := 1; i < len(want); i++ {
				a, b := want[i-1], want[i]
				if !a.Accepted && b.Accepted {
					t.Fatalf("%s: rejected release ranked above an accepted one", prof.ID)
				}
				if a.Accepted == b.Accepted && a.Score < b.Score {
					t.Fatalf("%s: score %d ranked above %d", prof.ID, a.Score, b.Score)
				}
			}
			for shuffle := 0; shuffle < 3; shuffle++ {
				perm := append([]CandidateInput{}, pool...)
				rng.Shuffle(len(perm), func(i, j int) { perm[i], perm[j] = perm[j], perm[i] })
				got := Rank(perm, prof)
				for i := range want {
					if verdictKey(got[i]) != verdictKey(want[i]) {
						t.Fatalf("%s round %d: rank %d depends on input order: %q vs %q", prof.ID, round, i, verdictKey(got[i]), verdictKey(want[i]))
					}
				}
			}
		}
	}
}

func TestEvaluateNeverAcceptsHardRejects(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, prof := range allTestProfiles() {
		for i := 0; i < propertyRounds(800); i++ {
			p := randomParts(rng)
			rel := Parse(p.title(), p.sizeGB)
			rel.Protocol = p.protocol
			v := Evaluate(rel, prof)
			if !v.Accepted {
				continue
			}
			for _, f := range rel.Flags {
				if containsSlice(prof.HardRejectFlags, f) {
					t.Fatalf("%s accepted %q carrying hard-reject flag %q", prof.ID, p.title(), f)
				}
			}
			if len(prof.AllowedRes) > 0 && !containsSlice(prof.AllowedRes, rel.Resolution) {
				t.Fatalf("%s accepted %q at disallowed resolution %q", prof.ID, p.title(), rel.Resolution)
			}
			if prof.MaxSizeGB > 0 && rel.SizeGB > prof.MaxSizeGB {
				t.Fatalf("%s accepted %q at %.1f GB over the %.1f GB limit", prof.ID, p.title(), rel.SizeGB, prof.MaxSizeGB)
			}
		}
	}
}

// A release that is identical except for being better on one axis must never score lower.
func TestBetterOnOneAxisNeverScoresLower(t *testing.T) {
	sourceToken := map[string]string{"remux": "BluRay.REMUX", "bluray": "BluRay", "web-dl": "WEB-DL", "webrip": "WEBRip", "hdtv": "HDTV"}
	rng := rand.New(rand.NewSource(99))
	for _, prof := range allTestProfiles() {
		for i := 0; i < propertyRounds(300); i++ {
			base := randomParts(rng)
			base.junk = ""
			type variant struct {
				axis   string
				better releaseParts
			}
			var variants []variant
			add := func(axis string, mutate func(p *releaseParts)) {
				b := base
				mutate(&b)
				if b != base {
					variants = append(variants, variant{axis, b})
				}
			}
			if containsSlice(prof.AllowedRes, base.res) {
				add("resolution", func(p *releaseParts) { p.res = prof.PreferredRes })
			}
			for rank, src := range prof.PreferredSources {
				if sourceToken[src] == base.source {
					for _, higher := range prof.PreferredSources[:rank] {
						// A 4K remux under 3 GB is penalised as implausible, so it is not "the same but better".
						if higher == "remux" && base.sizeGB > 0 && base.sizeGB < 3 {
							continue
						}
						add("source", func(p *releaseParts) { p.source = sourceToken[higher] })
					}
				}
			}
			for from, to := range map[string]string{"": "HDR", "HDR": "HDR10Plus", "HDR10Plus": "DV.HDR10Plus", "DV.HDR": "DV.HDR10Plus"} {
				if base.hdr == from {
					add("hdr", func(p *releaseParts) { p.hdr = to })
				}
			}
			for from, to := range map[string]string{"": "DDP5.1", "AAC2.0": "DDP5.1", "DDP5.1": "DDP5.1.Atmos", "DDP5.1.Atmos": "DTS-HD.MA.5.1", "DTS-HD.MA.5.1": "TrueHD.7.1.Atmos"} {
				if base.audio == from {
					add("audio", func(p *releaseParts) { p.audio = to })
				}
			}
			for from, to := range map[string]string{"": "PROPER", "PROPER": "REPACK2", "REPACK2": "REAL.PROPER"} {
				if base.fix == from {
					add("fix release", func(p *releaseParts) { p.fix = to })
				}
			}
			if prof.PreferredProtocol != "" {
				add("protocol", func(p *releaseParts) { p.protocol = prof.PreferredProtocol })
			}
			eval := func(p releaseParts) DecisionVerdict {
				rel := Parse(p.title(), p.sizeGB)
				rel.Protocol = p.protocol
				return Evaluate(rel, prof)
			}
			bv := eval(base)
			for _, v := range variants {
				got := eval(v.better)
				if bv.Accepted && !got.Accepted {
					t.Fatalf("%s: improving %s turned accepted %q into rejected %q", prof.ID, v.axis, base.title(), v.better.title())
				}
				if got.Accepted == bv.Accepted && got.Score < bv.Score {
					t.Fatalf("%s: improving %s lowered the score: %q=%d, %q=%d", prof.ID, v.axis, base.title(), bv.Score, v.better.title(), got.Score)
				}
				ranked := Rank([]CandidateInput{base.candidate(), v.better.candidate()}, prof)
				if got.Score > bv.Score && got.Accepted && ranked[0].Release.Raw != v.better.title() {
					t.Fatalf("%s: %q ranked above the better %q", prof.ID, base.title(), v.better.title())
				}
			}
		}
	}
}

// scoreFingerprint hashes every verdict for a fixed set of releases and profiles.
func scoreFingerprint() string {
	rng := rand.New(rand.NewSource(424242))
	h := sha256.New()
	for _, prof := range allTestProfiles() {
		for i := 0; i < 150; i++ {
			p := randomParts(rng)
			rel := Parse(p.title(), p.sizeGB)
			rel.Protocol = p.protocol
			v := Evaluate(rel, prof)
			fmt.Fprintf(h, "%s|%s|%v|%d|%s|%v\n", prof.ID, p.title(), v.Accepted, v.Score, v.Summary, v.Reasons)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Scores must not depend on per-process state such as map iteration order or hash seeds.
func TestScoresAreStableAcrossProcesses(t *testing.T) {
	if os.Getenv("VIBARR_SCORE_FINGERPRINT_CHILD") == "1" {
		fmt.Printf("fingerprint=%s\n", scoreFingerprint())
		return
	}
	want := scoreFingerprint()
	for i := 0; i < 3; i++ {
		if got := scoreFingerprint(); got != want {
			t.Fatalf("scores changed between runs in one process: %s vs %s", got, want)
		}
	}
	for i := 0; i < 2; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestScoresAreStableAcrossProcesses$", "-test.count=1")
		cmd.Env = append(os.Environ(), "VIBARR_SCORE_FINGERPRINT_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child process: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "fingerprint="+want) {
			t.Fatalf("scores differ in a fresh process: want %s, child printed %s", want, out)
		}
	}
}

func TestParseIsDeterministic(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < propertyRounds(500); i++ {
		p := randomParts(rng)
		a, b := Parse(p.title(), p.sizeGB), Parse(p.title(), p.sizeGB)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("Parse(%q) is not deterministic: %+v vs %+v", p.title(), a, b)
		}
	}
}
