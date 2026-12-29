package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRARSingleVolumeFormats(t *testing.T) {
	for _, name := range []string{"stored5.rar", "packed5.rar", "stored4.rar", "packed4.rar", "packed7.rar"} {
		t.Run(name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			res, err := extract(t, filepath.Join("testdata", "single", name), Options{Dest: dest})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if res.Format != "rar" || len(res.Files) != 2 || len(res.Volumes) != 1 {
				t.Fatalf("unexpected result: %+v", res)
			}
			wantSources(t, dest, "payload.bin", "notes.txt")
		})
	}
}

func TestRARSolidArchiveWithManySmallFiles(t *testing.T) {
	for _, name := range []string{"many5.rar", "many4.rar"} {
		t.Run(name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			res, err := extract(t, filepath.Join("testdata", "solid", name), Options{Dest: dest})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if len(res.Files) != 150 {
				t.Fatalf("expected 150 files, got %d", len(res.Files))
			}
			got, err := os.ReadFile(filepath.Join(dest, "many", "f149.txt"))
			if err != nil || string(got) != "file 149\n" {
				t.Fatalf("last file of the solid stream is wrong: %q, %v", got, err)
			}
		})
	}
}

func TestRARMultiVolumeFromAnyMember(t *testing.T) {
	sets := map[string][]string{
		"parts5": {"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"},
		"parts4": {"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"},
		"old4":   {"set.rar", "set.r00", "set.r01", "set.r02"},
	}
	for set, members := range sets {
		for _, member := range members {
			t.Run(set+"/"+member, func(t *testing.T) {
				dir := fixture(t, set)
				dest := filepath.Join(t.TempDir(), "out")
				res, err := extract(t, filepath.Join(dir, member), Options{Dest: dest})
				if err != nil {
					t.Fatalf("extract: %v", err)
				}
				if len(res.Volumes) != 4 {
					t.Fatalf("expected all 4 volumes to be reported, got %v", res.Volumes)
				}
				wantSources(t, dest, "payload.bin", "notes.txt")
			})
		}
	}
}

func TestRARMissingVolumeIsNamed(t *testing.T) {
	cases := []struct {
		set, remove, from string
	}{
		{"parts5", "set.part2.rar", "set.part1.rar"},
		{"parts5", "set.part4.rar", "set.part1.rar"},
		{"parts5", "set.part1.rar", "set.part3.rar"},
		{"parts4", "set.part3.rar", "set.part1.rar"},
		{"parts4", "set.part4.rar", "set.part1.rar"},
		{"old4", "set.r00", "set.rar"},
		{"old4", "set.r02", "set.rar"},
		{"old4", "set.rar", "set.r01"},
	}
	for _, tc := range cases {
		t.Run(tc.set+"/"+tc.remove, func(t *testing.T) {
			dir := fixture(t, tc.set)
			if err := os.Remove(filepath.Join(dir, tc.remove)); err != nil {
				t.Fatal(err)
			}
			before := tree(t, dir)
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, filepath.Join(dir, tc.from), Options{Dest: dest})
			ue := wantKind(t, err, KindMissingVolume)
			if ue.Volume != tc.remove {
				t.Fatalf("expected the missing volume to be named %q, got %q (%v)", tc.remove, ue.Volume, err)
			}
			wantUntouched(t, dest)
			if after := tree(t, dir); len(after) != len(before) {
				t.Fatalf("volumes must be kept after a failure: before %v, after %v", before, after)
			}
		})
	}
}

func TestRARTruncatedLastVolume(t *testing.T) {
	for _, set := range []string{"parts5", "parts4"} {
		t.Run(set, func(t *testing.T) {
			dir := fixture(t, set)
			if err := os.Truncate(filepath.Join(dir, "set.part4.rar"), 600); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, filepath.Join(dir, "set.part1.rar"), Options{Dest: dest})
			wantKind(t, err, KindCorrupt)
			wantUntouched(t, dest)
		})
	}
}

func TestRARDamagedVolumeFailsChecksum(t *testing.T) {
	for _, set := range []string{"parts5", "parts4", "old4"} {
		t.Run(set, func(t *testing.T) {
			dir := fixture(t, set)
			second := "set.part2.rar"
			if set == "old4" {
				second = "set.r00"
			}
			flipBytes(t, filepath.Join(dir, second), 1000, 16)
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, filepath.Join(dir, firstVolume(set)), Options{Dest: dest})
			ue := wantKind(t, err, KindCorrupt)
			if ue.Entry != "payload.bin" {
				t.Fatalf("expected the damaged entry to be named, got %q (%v)", ue.Entry, err)
			}
			wantUntouched(t, dest)
		})
	}
}

func TestRARDamagedSingleVolumeNamesTheVolume(t *testing.T) {
	dir := fixture(t, "single")
	flipBytes(t, filepath.Join(dir, "stored5.rar"), 3000, 8)
	_, err := extract(t, filepath.Join(dir, "stored5.rar"), Options{})
	ue := wantKind(t, err, KindCorrupt)
	if ue.Volume != "stored5.rar" {
		t.Fatalf("expected volume stored5.rar, got %q", ue.Volume)
	}
}

func TestRARVolumesWithScrambledNames(t *testing.T) {
	for _, set := range []string{"parts5", "parts4", "old4"} {
		t.Run(set, func(t *testing.T) {
			src := fixture(t, set)
			dir := t.TempDir()
			// Names that sort in the opposite order to the volumes.
			scrambled := []string{"zz91c0", "mm47ab", "kk03fe", "aa58d2"}
			for _, original := range VolumeFiles(filepath.Join(src, firstVolume(set))) {
				_, _, idx, _ := rarNameIndex(filepath.Base(original))
				copyFile(t, original, filepath.Join(dir, scrambled[idx]))
			}
			for _, start := range scrambled {
				dest := filepath.Join(t.TempDir(), "out")
				res, err := extract(t, filepath.Join(dir, start), Options{Dest: dest})
				if err != nil {
					t.Fatalf("extract starting from %s: %v", start, err)
				}
				if len(res.Volumes) != 4 {
					t.Fatalf("expected 4 volumes, got %v", res.Volumes)
				}
				wantSources(t, dest, "payload.bin", "notes.txt")
			}
		})
	}
}

func firstVolume(set string) string {
	if set == "old4" {
		return "set.rar"
	}
	return "set.part1.rar"
}

func TestRARScrambledSetWithMissingVolume(t *testing.T) {
	src := fixture(t, "parts5")
	dir := t.TempDir()
	copyFile(t, filepath.Join(src, "set.part1.rar"), filepath.Join(dir, "q1"))
	copyFile(t, filepath.Join(src, "set.part2.rar"), filepath.Join(dir, "q2"))
	copyFile(t, filepath.Join(src, "set.part4.rar"), filepath.Join(dir, "q4"))
	_, err := extract(t, filepath.Join(dir, "q4"), Options{})
	ue := wantKind(t, err, KindMissingVolume)
	if ue.Volume != "number 3 of the set" {
		t.Fatalf("expected the third volume to be reported, got %q", ue.Volume)
	}
}

func TestRARIgnoresStrayCopiesOfVolumes(t *testing.T) {
	dir := fixture(t, "parts5")
	copyFile(t, filepath.Join(dir, "set.part2.rar"), filepath.Join(dir, "set.part2.rar.1"))
	copyFile(t, filepath.Join(dir, "set.part2.rar"), filepath.Join(dir, "Copy of set.part2.rar"))
	if err := os.WriteFile(filepath.Join(dir, "set.sample.part1.rar"), []byte("not part of the set"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "out")
	res, err := extract(t, filepath.Join(dir, "set.part1.rar"), Options{Dest: dest})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(res.Volumes) != 4 {
		t.Fatalf("stray copies must not join the set: %v", res.Volumes)
	}
	wantSources(t, dest, "payload.bin", "notes.txt")
}

func TestPreferVolumeKeepsExactNameThenLargerFile(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "SET.part2.rar")
	large := filepath.Join(dir, "other")
	exact := filepath.Join(dir, "sub")
	if err := os.Mkdir(exact, 0o755); err != nil {
		t.Fatal(err)
	}
	exact = filepath.Join(exact, "set.part2.rar")
	for path, size := range map[string]int{small: 10, large: 500, exact: 100} {
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := preferVolume(small, exact, "set"); got != exact {
		t.Fatalf("exact-case name should win, got %s", got)
	}
	if got := preferVolume(small, large, "x"); got != large {
		t.Fatalf("larger file should win when neither name is exact, got %s", got)
	}
}

func TestVolumeFilesMatchesTheSetExactly(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"show.rar", "show.r00", "show.r01", "show.cd2.rar", "show.sample.mkv", "showcase.rar", "show.nfo"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := VolumeFiles(filepath.Join(dir, "show.rar"))
	if len(got) != 3 {
		t.Fatalf("expected exactly show.rar, show.r00, show.r01; got %v", got)
	}
}

func TestOrphanedSetReportsAbsentFirstVolume(t *testing.T) {
	dir := fixture(t, "old4")
	if err := OrphanedSet(dir); err != nil {
		t.Fatalf("complete set reported as orphaned: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "set.rar")); err != nil {
		t.Fatal(err)
	}
	ue := wantKind(t, OrphanedSet(dir), KindMissingVolume)
	if ue.Volume != "set.rar" {
		t.Fatalf("expected set.rar, got %q", ue.Volume)
	}

	parts := fixture(t, "parts5")
	if err := os.Remove(filepath.Join(parts, "set.part1.rar")); err != nil {
		t.Fatal(err)
	}
	ue = wantKind(t, OrphanedSet(parts), KindMissingVolume)
	if ue.Volume != "set.part1.rar" {
		t.Fatalf("expected set.part1.rar, got %q", ue.Volume)
	}

	other := t.TempDir()
	for _, name := range []string{"clip.s01", "tool.x64", "data.002"} {
		if err := os.WriteFile(filepath.Join(other, name), []byte("unrelated content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := OrphanedSet(other); err != nil {
		t.Fatalf("unrelated files reported as an orphaned set: %v", err)
	}
}

func TestProbeReadsWhetherMoreVolumesFollow(t *testing.T) {
	sets := map[string][]string{
		"parts5": {"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"},
		"parts4": {"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"},
		"old4":   {"set.rar", "set.r00", "set.r01", "set.r02"},
	}
	for set, volumes := range sets {
		for i, volume := range volumes {
			info, ok := probeRAR(filepath.Join("testdata", set, volume))
			if !ok || !info.MultiVolume || !info.EndKnown {
				t.Fatalf("%s/%s: volume not recognised: %+v", set, volume, info)
			}
			if last := i == len(volumes)-1; info.MoreVolumes == last {
				t.Errorf("%s/%s: more volumes follow = %v, want %v", set, volume, info.MoreVolumes, !last)
			}
		}
	}
	info, ok := probeRAR(filepath.Join("testdata", "locked", "headers5.rar"))
	if !ok || !info.HeaderEncrypted || info.EndKnown {
		t.Fatalf("encrypted headers not recognised: %+v", info)
	}
}
