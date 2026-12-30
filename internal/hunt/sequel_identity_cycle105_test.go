package hunt

import "testing"

func TestMatchIdentitySequelNumeralsAndRomanEquivalence(t *testing.T) {
	cases := []struct {
		name    string
		release string
		target  TargetIdentity
		wantOK  bool
	}{
		{
			name:    "Dune Part Two matches Part 2",
			release: "Dune.Part.2.2024.2160p.WEB-DL.DV.HEVC-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "Dune: Part Two", Year: 2024},
			wantOK:  true,
		},
		{
			name:    "Dune Part Two matches Part II",
			release: "Dune.Part.II.2024.1080p.BluRay.x264-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "Dune: Part Two", Year: 2024},
			wantOK:  true,
		},
		{
			name:    "Rocky II matches Rocky 2",
			release: "Rocky.2.1979.1080p.BluRay.x265-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "Rocky II", Year: 1979},
			wantOK:  true,
		},
		{
			name:    "John Wick Chapter Four matches Chapter 4",
			release: "John.Wick.Chapter.4.2023.2160p.Remux.HEVC-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "John Wick: Chapter Four", Year: 2023},
			wantOK:  true,
		},
		{
			name:    "Dune 2021 still rejects Dune Part 2",
			release: "Dune.Part.2.2024.1080p.WEB-DL-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "Dune", Year: 2021},
			wantOK:  false,
		},
		{
			name:    "I Robot stays intact",
			release: "I.Robot.2004.1080p.BluRay-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "I, Robot", Year: 2004},
			wantOK:  true,
		},
		{
			name:    "Malcolm X stays intact",
			release: "Malcolm.X.1992.1080p.BluRay-GRP",
			target:  TargetIdentity{Kind: TargetMovieSlot, Title: "Malcolm X", Year: 1992},
			wantOK:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := MatchIdentity(tc.release, tc.target)
			if ok != tc.wantOK {
				t.Fatalf("MatchIdentity(%q, %+v) = (%v, %q), want %v", tc.release, tc.target, ok, reason, tc.wantOK)
			}
		})
	}
}
