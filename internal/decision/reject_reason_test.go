package decision

import (
	"regexp"
	"strings"
	"testing"
)

var reInternalIdentifier = regexp.MustCompile(`[a-z0-9]+_[a-z0-9_]+|'[a-z0-9]{1,3}'`)

// Reasons are shown to the user as written, so they must read as plain English: no internal flag
// names such as br_disk or 'ts', and a reject must say what was wrong with the release.
func TestRejectReasonsArePlainEnglish(t *testing.T) {
	prof, _ := FindProfile("2160p-dv-remux")
	prof.HardRejectFlags = append(append([]string{}, prof.HardRejectFlags...), "dv_no_fallback")
	cases := map[string]string{
		"Movie.Title.2021.HDCAM.x264-GRP":                         "camera",
		"Movie.Title.2021.TS.x264-GRP":                            "telesync",
		"Movie.Title.2021.2160p.DVDSCR.x264-GRP":                  "screener",
		"Movie.Title.2021.COMPLETE.UHD.BLURAY-GRP":                "disc",
		"Movie.Title.2021.3D.2160p.BluRay.x265-GRP":               "3D",
		"Movie.Title.2021.2160p.HC.WEBRip.x265-GRP":               "subtitles",
		"Movie.Title.2021.2160p.AI.Upscale.BluRay.x265-GRP":       "upscale",
		"Movie.Title.2021.2160p.WEB-DL.x265-GRP-sample":           "sample",
		"Movie.Title.2021.2160p.WEB-DL.DV.x265-GRP":               "Dolby Vision",
		"Movie.Title.2021.1080p.BluRay.x264-GRP":                  "1080p",
		"Movie.Title.2021.BluRay.x264-GRP":                        "resolution",
		"Movie.Title.2021.2160p.BluRay.REMUX.HEVC.TrueHD.7.1-GRP": "GB",
	}
	for title, want := range cases {
		v := Evaluate(Parse(title, 95), prof)
		if v.Accepted {
			t.Errorf("%q should be rejected", title)
			continue
		}
		found := false
		for _, r := range v.Reasons {
			if r.Impact > -100 {
				continue
			}
			if reInternalIdentifier.MatchString(r.Detail) {
				t.Errorf("%q: reason exposes an internal identifier: %q", title, r.Detail)
			}
			if !strings.HasPrefix(r.Detail, "Rejected: ") {
				t.Errorf("%q: reject reason should start with \"Rejected: \": %q", title, r.Detail)
			}
			if strings.Contains(strings.ToLower(r.Detail), strings.ToLower(want)) {
				found = true
			}
		}
		if !found {
			t.Errorf("%q: no reject reason mentions %q: %+v", title, want, v.Reasons)
		}
	}
}

// Every scored reason carries the points it added or removed and the reasons add up to the score.
func TestReasonsAddUpToTheScore(t *testing.T) {
	for _, prof := range allTestProfiles() {
		for _, e := range loadCorpus(t, "testdata/corpus") {
			rel := Parse(e.Name, 8)
			rel.Protocol = "usenet"
			v := Evaluate(rel, prof)
			sum := 0
			for _, r := range v.Reasons {
				if strings.TrimSpace(r.Detail) == "" || strings.TrimSpace(r.Rule) == "" {
					t.Fatalf("%s / %q: empty reason %+v", prof.ID, e.Name, r)
				}
				if r.Impact > -100 {
					sum += r.Impact
				}
			}
			if sum != v.Score {
				t.Fatalf("%s / %q: reasons add up to %d but the score is %d: %+v", prof.ID, e.Name, sum, v.Score, v.Reasons)
			}
			if !v.Accepted && !strings.HasPrefix(v.Summary, "Rejected") || v.Accepted && !strings.HasPrefix(v.Summary, "Accepted") {
				t.Fatalf("%s / %q: summary %q contradicts accepted=%v", prof.ID, e.Name, v.Summary, v.Accepted)
			}
		}
	}
}

func TestEveryRejectFlagHasAPlainLabel(t *testing.T) {
	for flag := range validRejectFlags {
		if _, ok := hardRejectLabels[flag]; !ok {
			t.Errorf("hard-reject flag %q has no plain-English label", flag)
		}
	}
}
