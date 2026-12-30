package unpack

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// writeOversizedSliceSet writes a recovery set the built-in checker cannot read (its slice
// size is above the limit) protecting one file with the given name.
func writeOversizedSliceSet(t *testing.T, dir, name string) string {
	t.Helper()
	var setID, id par2ID
	copy(setID[:], "oversized-set-id")
	id[0] = 1
	desc := append(append([]byte{}, id[:]...), make([]byte, 32)...)
	desc = binary.LittleEndian.AppendUint64(desc, 4096)
	desc = append(desc, name...)
	for len(desc)%4 != 0 {
		desc = append(desc, 0)
	}
	main := binary.LittleEndian.AppendUint64(nil, 256<<20)
	main = binary.LittleEndian.AppendUint32(main, 1)
	main = append(main, id[:]...)
	out := append(par2Packet(setID, par2TypeFileDesc, desc), par2Packet(setID, par2TypeMain, main)...)
	index := filepath.Join(dir, "set.par2")
	if err := os.WriteFile(index, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return index
}

func TestRepairUnreadableWithPar2ToolRefusesUnsafeNames(t *testing.T) {
	_, config, _ := isolateTools(t)
	witness := filepath.Join(t.TempDir(), "ran")
	stubTool(t, config, "par2", `: > "`+witness+`"; exit 0`)

	link := func(t *testing.T, dir string) {
		if err := os.Symlink(t.TempDir(), filepath.Join(dir, "sub")); err != nil {
			t.Skip(err)
		}
	}
	cases := []struct {
		label, name string
		prepare     func(*testing.T, string)
	}{
		{"parent folder", "../x", nil},
		{"absolute", "/tmp/x", nil},
		{"reserved name", ".vibarr-unpacked", nil},
		{"through a link", "sub/x", link},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			dir := t.TempDir()
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			writeOversizedSliceSet(t, dir, tc.name)
			report, _ := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
			if len(report.UnreadableSets) != 1 {
				t.Fatalf("unreadable sets = %v, want the one set", report.UnreadableSets)
			}
			if RepairUnreadableWithPar2Tool(context.Background(), report) {
				t.Fatal("a set naming an unsafe file was accepted")
			}
			if _, err := os.Stat(witness); err == nil {
				t.Fatal("the par2 tool was run on a set naming an unsafe file")
			}
		})
	}

	t.Run("safe name still runs", func(t *testing.T) {
		dir := t.TempDir()
		writeOversizedSliceSet(t, dir, "clip.bin")
		report, _ := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
		if !RepairUnreadableWithPar2Tool(context.Background(), report) {
			t.Fatal("a set with a safe name was refused")
		}
		if _, err := os.Stat(witness); err != nil {
			t.Fatal("the par2 tool was not run on a safe set")
		}
	})
}

func TestRepairUnreadableWithPar2ToolRefusesTwoNamesForOneFile(t *testing.T) {
	_, config, _ := isolateTools(t)
	witness := filepath.Join(t.TempDir(), "ran")
	stubTool(t, config, "par2", `: > "`+witness+`"; exit 0`)
	dir := t.TempDir()
	// The scanner reads the volume first; the par2 tool starts with the index file.
	index := writeOversizedSliceSet(t, dir, "clip.bin")
	if err := os.Rename(index, filepath.Join(dir, "a.vol0+1.par2")); err != nil {
		t.Fatal(err)
	}
	writeOversizedSliceSet(t, dir, "../x")
	report, _ := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	if len(report.UnreadableSets) != 1 {
		t.Fatalf("unreadable sets = %v, want the one set", report.UnreadableSets)
	}
	if RepairUnreadableWithPar2Tool(context.Background(), report) {
		t.Fatal("a set giving one file two names was accepted")
	}
	if _, err := os.Stat(witness); err == nil {
		t.Fatal("the par2 tool was run on a set giving one file two names")
	}
}
