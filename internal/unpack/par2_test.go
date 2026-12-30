package unpack

import (
	"context"
	"crypto/md5"
	"encoding/binary"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkPar2(t *testing.T, dir string, opts Par2Options) (*Par2Report, error) {
	t.Helper()
	return CheckPar2(context.Background(), dir, opts)
}

// originals returns the checksums of the intact fixture volumes.
func originals(t *testing.T) map[string]string {
	t.Helper()
	sums := map[string]string{}
	for _, name := range []string{"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"} {
		sums[name] = fileSum(t, filepath.Join("testdata", "par2", name))
	}
	return sums
}

func wantRestored(t *testing.T, dir string) {
	t.Helper()
	for name, sum := range originals(t) {
		if got := fileSum(t, filepath.Join(dir, name)); got != sum {
			t.Errorf("%s differs from the original after repair", name)
		}
	}
	dest := filepath.Join(t.TempDir(), "out")
	if _, err := extract(t, filepath.Join(dir, "set.part1.rar"), Options{Dest: dest}); err != nil {
		t.Fatalf("repaired set does not unpack: %v", err)
	}
	wantSources(t, dest, "payload.bin", "notes.txt")
}

func TestPar2VerifyIntactSet(t *testing.T) {
	dir := fixture(t, "par2")
	for _, opts := range []Par2Options{{}, {Quick: true}, {Repair: true}} {
		report, err := checkPar2(t, dir, opts)
		if err != nil {
			t.Fatalf("verify with %+v: %v", opts, err)
		}
		if report.Sets != 1 || len(report.Files) != 4 || report.BlocksNeeded != 0 || report.BlocksAvailable != 6 || report.Repaired {
			t.Fatalf("unexpected report: %+v", report)
		}
	}
}

func TestPar2ReportsDamageWithoutRepairing(t *testing.T) {
	dir := fixture(t, "par2")
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 1000, 16)
	damagedSum := fileSum(t, filepath.Join(dir, "set.part2.rar"))
	report, err := checkPar2(t, dir, Par2Options{})
	ue := wantKind(t, err, KindCorrupt)
	if report.BlocksNeeded != 1 || len(report.Damaged()) != 1 || report.Damaged()[0] != "set.part2.rar" {
		t.Fatalf("unexpected report: %+v", report)
	}
	for _, want := range []string{"set.part2.rar", "needs 1 recovery block", "6 are available", "can be repaired"} {
		if !strings.Contains(ue.Error(), want) {
			t.Errorf("message %q should mention %q", ue.Error(), want)
		}
	}
	if fileSum(t, filepath.Join(dir, "set.part2.rar")) != damagedSum {
		t.Fatalf("verification must not modify files")
	}
}

func TestPar2QuickCheckFallsBackToFullCheck(t *testing.T) {
	dir := fixture(t, "par2")
	if err := os.Truncate(filepath.Join(dir, "set.part3.rar"), 1500); err != nil {
		t.Fatal(err)
	}
	report, err := checkPar2(t, dir, Par2Options{Quick: true, Repair: true})
	if err != nil || !report.Repaired {
		t.Fatalf("size mismatch should trigger a full check and repair: %+v, %v", report, err)
	}
	wantRestored(t, dir)
}

func TestPar2Repair(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"flipped bytes": func(t *testing.T, dir string) {
			flipBytes(t, filepath.Join(dir, "set.part2.rar"), 1000, 16)
		},
		"damage in two volumes": func(t *testing.T, dir string) {
			flipBytes(t, filepath.Join(dir, "set.part1.rar"), 100, 4)
			flipBytes(t, filepath.Join(dir, "set.part3.rar"), 2000, 4)
		},
		"missing volume": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "set.part3.rar")); err != nil {
				t.Fatal(err)
			}
		},
		"truncated volume": func(t *testing.T, dir string) {
			if err := os.Truncate(filepath.Join(dir, "set.part4.rar"), 300); err != nil {
				t.Fatal(err)
			}
		},
		"zero-filled hole": func(t *testing.T, dir string) {
			f, err := os.OpenFile(filepath.Join(dir, "set.part2.rar"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteAt(make([]byte, 700), 600); err != nil {
				t.Fatal(err)
			}
		},
		"trailing junk": func(t *testing.T, dir string) {
			f, err := os.OpenFile(filepath.Join(dir, "set.part4.rar"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			f.WriteString("junk appended after the end")
		},
	}
	for label, damage := range cases {
		t.Run(label, func(t *testing.T) {
			dir := fixture(t, "par2")
			damage(t, dir)
			report, err := checkPar2(t, dir, Par2Options{Repair: true})
			if err != nil {
				t.Fatalf("repair: %v", err)
			}
			if !report.Repaired {
				t.Fatalf("expected a repair, got %+v", report)
			}
			wantRestored(t, dir)
			again, err := checkPar2(t, dir, Par2Options{})
			if err != nil || again.BlocksNeeded != 0 {
				t.Fatalf("set should verify clean after repair: %+v, %v", again, err)
			}
		})
	}
}

func TestPar2TooMuchDamageSaysHowManyBlocksAreShort(t *testing.T) {
	dir := fixture(t, "par2")
	for _, name := range []string{"set.part2.rar", "set.part3.rar"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	ue := wantKind(t, err, KindCorrupt)
	if report.BlocksNeeded != 8 || report.BlocksAvailable != 6 || report.Repaired {
		t.Fatalf("unexpected report: %+v", report)
	}
	for _, want := range []string{"2 damaged or missing file(s)", "needs 8 recovery block(s)", "6 are available"} {
		if !strings.Contains(ue.Error(), want) {
			t.Errorf("message %q should mention %q", ue.Error(), want)
		}
	}
	if strings.Contains(ue.Error(), "can be repaired") {
		t.Errorf("message must not promise a repair: %s", ue.Error())
	}
	for _, name := range []string{"set.part2.rar", "set.part3.rar"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s must not be created when repair is impossible", name)
		}
	}
}

func TestPar2SurvivesDamagedRecoveryFile(t *testing.T) {
	dir := fixture(t, "par2")
	// Spoil one recovery block; five intact ones remain for a four-block loss.
	flipBytes(t, filepath.Join(dir, "set.vol0+2.par2"), 900, 8)
	if err := os.Remove(filepath.Join(dir, "set.part2.rar")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkPar2(t, dir, Par2Options{Repair: true}); err != nil {
		t.Fatalf("repair should use the intact recovery blocks: %v", err)
	}
	wantRestored(t, dir)
}

func TestPar2WorksFromRecoveryVolumesAlone(t *testing.T) {
	dir := fixture(t, "par2")
	if err := os.Remove(filepath.Join(dir, "set.par2")); err != nil {
		t.Fatal(err)
	}
	flipBytes(t, filepath.Join(dir, "set.part1.rar"), 50, 4)
	if _, err := checkPar2(t, dir, Par2Options{Repair: true}); err != nil {
		t.Fatalf("repair without the index file: %v", err)
	}
	wantRestored(t, dir)
}

func TestPar2RestoresScrambledNames(t *testing.T) {
	for _, opts := range []Par2Options{{RenameOnly: true}, {Repair: true}} {
		dir := fixture(t, "par2")
		scrambled := map[string]string{
			"set.part1.rar": "9f3a01", "set.part2.rar": "c77e.bin", "set.part3.rar": "0b12", "set.part4.rar": "e4d9.dat",
		}
		for original, name := range scrambled {
			if err := os.Rename(filepath.Join(dir, original), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		report, err := checkPar2(t, dir, opts)
		if err != nil {
			t.Fatalf("check with %+v: %v", opts, err)
		}
		if len(report.Renamed) != 4 || report.Renamed["9f3a01"] != "set.part1.rar" {
			t.Fatalf("expected four files to be renamed back, got %v", report.Renamed)
		}
		wantRestored(t, dir)
	}
}

func TestPar2IgnoresUnreadableRecoveryFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "junk.par2"), []byte("PAR2"), 0o644); err != nil {
		t.Fatal(err)
	}
	noise := make([]byte, 5000)
	rand.New(rand.NewSource(1)).Read(noise)
	if err := os.WriteFile(filepath.Join(dir, "noise.par2"), noise, 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	if err != nil || report.Sets != 0 || len(report.Par2Files) != 2 {
		t.Fatalf("unreadable recovery files should yield no sets and no error: %+v, %v", report, err)
	}
}

// par2Packet frames a packet body the way the format requires.
func par2Packet(setID par2ID, kind string, body []byte) []byte {
	tail := append(append(append([]byte{}, setID[:]...), kind...), body...)
	sum := md5.Sum(tail)
	out := append([]byte(par2Magic), binary.LittleEndian.AppendUint64(nil, uint64(par2HeaderSize+len(body)))...)
	out = append(out, sum[:]...)
	return append(out, tail...)
}

// writePar2Set protects the named files in dir with count recovery blocks,
// computing them with the package's own field arithmetic. It lets tests pick
// slice sizes and file names that the fixture set does not cover.
func writePar2Set(t *testing.T, dir string, sliceSize int64, count int, names ...string) {
	t.Helper()
	writeNamedPar2Set(t, dir, "synthetic.par2", "synthetic-set-id", sliceSize, count, names...)
}

// writeNamedPar2Set is writePar2Set with its own recovery file name and set ID, so several
// sets can share a folder.
func writeNamedPar2Set(t *testing.T, dir, index, id string, sliceSize int64, count int, names ...string) {
	t.Helper()
	gfInit()
	var setID par2ID
	copy(setID[:], id)
	type protected struct {
		id   par2ID
		data []byte
	}
	var files []protected
	var out, slices []byte
	main := binary.LittleEndian.AppendUint64(nil, uint64(sliceSize))
	main = binary.LittleEndian.AppendUint32(main, uint32(len(names)))
	for i, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var id par2ID
		id[0] = byte(i + 1)
		files = append(files, protected{id: id, data: data})
		main = append(main, id[:]...)

		whole := md5.Sum(data)
		head := data
		if len(head) > 16<<10 {
			head = head[:16<<10]
		}
		first := md5.Sum(head)
		desc := append(append(append([]byte{}, id[:]...), whole[:]...), first[:]...)
		desc = binary.LittleEndian.AppendUint64(desc, uint64(len(data)))
		desc = append(desc, name...)
		for len(desc)%4 != 0 {
			desc = append(desc, 0)
		}
		out = append(out, par2Packet(setID, par2TypeFileDesc, desc)...)

		sums := append([]byte{}, id[:]...)
		for off := int64(0); off < int64(len(data)); off += sliceSize {
			slice := make([]byte, sliceSize)
			copy(slice, data[off:])
			sum := md5.Sum(slice)
			sums = append(sums, sum[:]...)
			sums = append(sums, 0, 0, 0, 0)
			slices = append(slices, slice...)
		}
		out = append(out, par2Packet(setID, par2TypeChecksum, sums)...)
	}
	out = append(out, par2Packet(setID, par2TypeMain, main)...)

	total := len(slices) / int(sliceSize)
	logs := gfSliceLogs(total)
	var table gfTable
	for exponent := 0; exponent < count; exponent++ {
		block := make([]byte, sliceSize)
		for i := 0; i < total; i++ {
			table.set(gfPowLog(logs[i], uint32(exponent)))
			table.mulAdd(block, slices[int64(i)*sliceSize:int64(i+1)*sliceSize])
		}
		body := binary.LittleEndian.AppendUint32(nil, uint32(exponent))
		out = append(out, par2Packet(setID, par2TypeRecovery, append(body, block...))...)
	}
	if err := os.WriteFile(filepath.Join(dir, index), out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeRandomFile(t *testing.T, path string, size int, seed int64) {
	t.Helper()
	data := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(data)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPar2RepairInChunksWithLittleMemory(t *testing.T) {
	dir := t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "a.bin"), 300_000, 1)
	writeRandomFile(t, filepath.Join(dir, "b.bin"), 123_457, 2)
	writeRandomFile(t, filepath.Join(dir, "c.bin"), 65_536, 3)
	writePar2Set(t, dir, 65_536, 5, "a.bin", "b.bin", "c.bin")
	want := map[string]string{}
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		want[name] = fileSum(t, filepath.Join(dir, name))
	}

	flipBytes(t, filepath.Join(dir, "a.bin"), 70_000, 100)
	flipBytes(t, filepath.Join(dir, "a.bin"), 299_000, 10)
	if err := os.Remove(filepath.Join(dir, "b.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "c.bin"), 10); err != nil {
		t.Fatal(err)
	}
	phases := map[string]bool{}
	report, err := checkPar2(t, dir, Par2Options{Repair: true, MemoryBytes: 1, Progress: func(phase string, f float64) {
		if f < 0 || f > 1.0001 {
			t.Errorf("progress out of range: %s %f", phase, f)
		}
		phases[phase] = true
	}})
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if report.BlocksNeeded != 5 || !report.Repaired || !phases["verify"] || !phases["repair"] {
		t.Fatalf("unexpected report %+v, phases %v", report, phases)
	}
	for name, sum := range want {
		if fileSum(t, filepath.Join(dir, name)) != sum {
			t.Errorf("%s not restored", name)
		}
	}
}

func TestPar2RefusesNamesOutsideTheFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "job")
	writeRandomFile(t, filepath.Join(dir, "a.bin"), 4096, 1)
	writePar2Set(t, dir, 1024, 2, "a.bin")
	raw, err := os.ReadFile(filepath.Join(dir, "synthetic.par2"))
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild the set so its one file claims a name above the job folder.
	var setID par2ID
	copy(setID[:], "synthetic-set-id")
	var id par2ID
	id[0] = 1
	desc := append(append([]byte{}, id[:]...), make([]byte, 32)...)
	desc = binary.LittleEndian.AppendUint64(desc, 4096)
	desc = append(desc, "../outside.bin\x00\x00"...)
	hostile := par2Packet(setID, par2TypeFileDesc, desc)
	if err := os.WriteFile(filepath.Join(dir, "synthetic.par2"), append(hostile, raw...), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = checkPar2(t, dir, Par2Options{Repair: true})
	wantKind(t, err, KindUnsafe)
	if _, statErr := os.Stat(filepath.Join(root, "outside.bin")); !os.IsNotExist(statErr) {
		t.Fatalf("a file was created outside the job folder")
	}
}

func TestFieldArithmetic(t *testing.T) {
	gfInit()
	if gfMul(2, 0x8000) != 0x100B {
		t.Fatalf("reduction does not use the PAR2 polynomial")
	}
	for _, a := range []uint16{1, 2, 3, 0x1234, 0xffff} {
		if gfMul(a, gfInv(a)) != 1 {
			t.Fatalf("inverse of %#x is wrong", a)
		}
	}
	if logs := gfSliceLogs(8); logs[0] != 1 || logs[1] != 2 || logs[2] != 4 || logs[3] != 7 || logs[4] != 8 {
		t.Fatalf("slice constants do not skip multiples of 3, 5, 17 and 257: %v", logs)
	}
	var table gfTable
	table.set(0x1234)
	in := []byte{0x01, 0x00, 0xcd, 0xab, 0xff, 0xff, 0x00, 0x80, 0x11, 0x22}
	out := make([]byte, len(in))
	table.mulAdd(out, in)
	for i := 0; i < len(in); i += 2 {
		want := gfMul(0x1234, binary.LittleEndian.Uint16(in[i:]))
		if got := binary.LittleEndian.Uint16(out[i:]); got != want {
			t.Fatalf("word %d: got %#x, want %#x", i/2, got, want)
		}
	}
	m := [][]uint16{{1, 2, 3}, {4, 5, 6}, {7, 8, 10}}
	orig := [][]uint16{{1, 2, 3}, {4, 5, 6}, {7, 8, 10}}
	if !gfInvertMatrix(m) {
		t.Fatal("matrix should be invertible")
	}
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			var sum uint16
			for k := 0; k < 3; k++ {
				sum ^= gfMul(orig[i][k], m[k][j])
			}
			if (i == j) != (sum == 1) || (i != j && sum != 0) {
				t.Fatalf("product is not the identity at %d,%d: %#x", i, j, sum)
			}
		}
	}
	if gfInvertMatrix([][]uint16{{1, 2}, {1, 2}}) {
		t.Fatal("singular matrix reported as invertible")
	}
}

func TestPar2PutsShiftedNamesBackAndRebuildsTheMissingFile(t *testing.T) {
	dir := t.TempDir()
	names := []string{"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"}
	want := map[string]string{}
	for i, name := range names {
		writeRandomFile(t, filepath.Join(dir, name), 200_000, int64(i+1))
		want[name] = fileSum(t, filepath.Join(dir, name))
	}
	writePar2Set(t, dir, 20_000, 12, names...)

	// part2 is gone, and every later file carries the name of the one before it.
	for _, step := range [][2]string{{"set.part3.rar", "set.part2.rar"}, {"set.part4.rar", "set.part3.rar"}} {
		if err := os.Rename(filepath.Join(dir, step[0]), filepath.Join(dir, step[1])); err != nil {
			t.Fatal(err)
		}
	}

	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	if err != nil {
		t.Fatalf("a set with shifted names and one missing file must be repairable: %v", err)
	}
	if report.Renamed["set.part2.rar"] != "set.part3.rar" || report.Renamed["set.part3.rar"] != "set.part4.rar" {
		t.Fatalf("want part2->part3 and part3->part4 put back, got %v", report.Renamed)
	}
	for name, sum := range want {
		if got := fileSum(t, filepath.Join(dir, name)); got != sum {
			t.Errorf("%s is not the original after the check", name)
		}
	}
	left, _ := os.ReadDir(dir)
	for _, ent := range left {
		if strings.Contains(ent.Name(), ".renaming-") || strings.HasSuffix(ent.Name(), ".misnamed") {
			t.Errorf("leftover file %s", ent.Name())
		}
	}
}

func TestPar2SwappedNamesArePutBack(t *testing.T) {
	dir := t.TempDir()
	names := []string{"a.bin", "b.bin", "c.bin"}
	want := map[string]string{}
	for i, name := range names {
		writeRandomFile(t, filepath.Join(dir, name), 90_000, int64(i+10))
		want[name] = fileSum(t, filepath.Join(dir, name))
	}
	writePar2Set(t, dir, 30_000, 2, names...)
	for _, step := range [][2]string{{"a.bin", "x"}, {"b.bin", "a.bin"}, {"x", "b.bin"}} {
		if err := os.Rename(filepath.Join(dir, step[0]), filepath.Join(dir, step[1])); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := checkPar2(t, dir, Par2Options{}); err != nil {
		t.Fatalf("swapped names must verify once put back: %v", err)
	}
	for name, sum := range want {
		if got := fileSum(t, filepath.Join(dir, name)); got != sum {
			t.Errorf("%s is not the original after the check", name)
		}
	}
}
