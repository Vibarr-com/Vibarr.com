package unpack

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// splitRAR5Volume builds volume vol of an n-volume RAR5 set that stores one
// file split evenly across the volumes.
func splitRAR5Volume(name string, data []byte, vol, n int) []byte {
	out := append([]byte{}, rar5Signature...)
	main := appendVint(nil, 1)
	main = appendVint(main, 0)
	if vol > 0 {
		main = appendVint(main, 0x0003)
		main = appendVint(main, uint64(vol))
	} else {
		main = appendVint(main, 0x0001)
	}
	out = append(out, rarBlock(main)...)

	per := (len(data) + n - 1) / n
	lo, hi := vol*per, min((vol+1)*per, len(data))
	chunk := data[lo:hi]
	headerFlags := uint64(0x0002)
	if vol > 0 {
		headerFlags |= 0x0008
	}
	if vol < n-1 {
		headerFlags |= 0x0010
	}
	body := appendVint(nil, 2)
	body = appendVint(body, headerFlags)
	body = appendVint(body, uint64(len(chunk)))
	body = appendVint(body, 0x0004)
	body = appendVint(body, uint64(len(data)))
	body = appendVint(body, 0o100644)
	body = binary.LittleEndian.AppendUint32(body, crc32.ChecksumIEEE(chunk))
	body = appendVint(body, 0)
	body = appendVint(body, 1)
	body = appendVint(body, uint64(len(name)))
	body = append(body, name...)
	out = append(out, rarBlock(body)...)
	out = append(out, chunk...)
	more := byte(0)
	if vol < n-1 {
		more = 1
	}
	return append(out, rarBlock([]byte{5, 0, more})...)
}

func TestProbeReadsTheFileSplitAcrossVolumes(t *testing.T) {
	for _, set := range []string{"parts5", "parts4", "old4"} {
		volumes := make([]string, 4)
		for _, v := range VolumeFiles(filepath.Join("testdata", set, firstVolume(set))) {
			_, _, idx, _ := rarNameIndex(filepath.Base(v))
			volumes[idx] = v
		}
		var prev rarEdges
		for i, v := range volumes {
			info, _ := probeRAR(v)
			e := probeRAREdges(v, info.Version)
			if !e.ok {
				t.Fatalf("%s/%s: no file entry read", set, filepath.Base(v))
			}
			if i == 0 && e.firstCont {
				t.Fatalf("%s: the first volume cannot continue anything: %+v", set, e)
			}
			if i > 0 && (!prev.lastCont || !e.firstCont || prev.last != e.first) {
				t.Fatalf("%s: volume %d does not continue volume %d: %+v then %+v", set, i+1, i, prev, e)
			}
			if i == len(volumes)-1 && e.lastCont {
				t.Fatalf("%s: the last volume cannot run on: %+v", set, e)
			}
			prev = e
		}
	}
}

func TestTwoScrambledSetsInOneFolderStayApart(t *testing.T) {
	src := fixture(t, "parts5")
	dir := t.TempDir()
	// Set A is real; set B is a second set whose scrambled names sort first.
	var setA []string
	for _, original := range VolumeFiles(filepath.Join(src, "set.part1.rar")) {
		_, _, idx, _ := rarNameIndex(filepath.Base(original))
		copyFile(t, original, filepath.Join(dir, []string{"zz10", "zz20", "zz30", "zz40"}[idx]))
	}
	for _, n := range []string{"zz10", "zz20", "zz30", "zz40"} {
		setA = append(setA, filepath.Join(dir, n))
	}
	other := make([]byte, 5000)
	for i := range other {
		other[i] = byte(i * 7)
	}
	var setB []string
	for vol, n := range []string{"aa1", "aa2", "aa3", "aa4"} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, splitRAR5Volume("episode2.mkv", other, vol, 4), 0o644); err != nil {
			t.Fatal(err)
		}
		setB = append(setB, p)
	}

	for _, start := range []string{"zz10", "zz30"} {
		vs, err := resolveRARSet(filepath.Join(dir, start))
		if err != nil {
			t.Fatal(err)
		}
		if got := vs.present(); len(got) != 4 || got[0] != setA[0] || got[1] != setA[1] || got[2] != setA[2] || got[3] != setA[3] {
			t.Fatalf("starting from %s the set should be %v, got %v", start, setA, vs.paths)
		}
	}
	vs, err := resolveRARSet(setB[2])
	if err != nil {
		t.Fatal(err)
	}
	if got := vs.present(); len(got) != 4 || got[0] != setB[0] || got[3] != setB[3] {
		t.Fatalf("the second set should resolve to its own volumes, got %v", vs.paths)
	}

	dest := filepath.Join(t.TempDir(), "out")
	res, err := extract(t, setA[0], Options{Dest: dest})
	if err != nil {
		t.Fatalf("extract the real set: %v", err)
	}
	wantSources(t, dest, "payload.bin", "notes.txt")
	if len(res.Volumes) != 4 {
		t.Fatalf("expected 4 volumes, got %v", res.Volumes)
	}
	for _, v := range res.Volumes {
		for _, b := range setB {
			if v == b {
				t.Fatalf("a volume of the other set was taken as this set's: %v", res.Volumes)
			}
		}
	}
}

func TestScrambledSetMissingAVolumeIsNotFilledFromAnotherSet(t *testing.T) {
	src := fixture(t, "parts5")
	dir := t.TempDir()
	copyFile(t, filepath.Join(src, "set.part1.rar"), filepath.Join(dir, "zz10"))
	copyFile(t, filepath.Join(src, "set.part3.rar"), filepath.Join(dir, "zz30"))
	copyFile(t, filepath.Join(src, "set.part4.rar"), filepath.Join(dir, "zz40"))
	other := make([]byte, 4000)
	for vol, n := range []string{"aa1", "aa2", "aa3", "aa4"} {
		if err := os.WriteFile(filepath.Join(dir, n), splitRAR5Volume("episode2.mkv", other, vol, 4), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := extract(t, filepath.Join(dir, "zz10"), Options{})
	ue := wantKind(t, err, KindMissingVolume)
	if ue.Volume != "number 2 of the set" {
		t.Fatalf("expected the second volume to be reported missing, got %q", ue.Volume)
	}
}
