package unpack

import (
	"encoding/binary"
	"fmt"
	"testing"
)

func mainPacket(ids ...par2ID) []byte {
	body := binary.LittleEndian.AppendUint64(nil, 4096)
	body = binary.LittleEndian.AppendUint32(body, uint32(len(ids)))
	for _, id := range ids {
		body = append(body, id[:]...)
	}
	return body
}

func descPacket(id par2ID, name string) []byte {
	body := append([]byte{}, id[:]...)
	body = append(body, make([]byte, 32)...)
	body = binary.LittleEndian.AppendUint64(body, 1024)
	return append(body, name...)
}

// Every listing of a protected file is hashed in full, so a set that lists one file many times
// would keep the check busy for days.
func TestPar2SetListingAFileTwiceIsUnusable(t *testing.T) {
	build := func(names []string, ids ...par2ID) *par2Set {
		s := &par2Set{files: map[par2ID]*par2File{}}
		s.addPacket(par2TypeMain, mainPacket(ids...))
		for i, name := range names {
			s.addPacket(par2TypeFileDesc, descPacket(ids[i], name))
		}
		return s
	}
	a, b := par2ID{1}, par2ID{2}
	if !build([]string{"a.mkv", "b.mkv"}, a, b).usable() {
		t.Fatal("a set with two different files must be usable")
	}
	twice := build([]string{"a.mkv"}, a, a)
	if twice.usable() {
		t.Fatal("a set that lists one file ID twice was accepted")
	}
	if !twice.namesUnclear {
		t.Fatal("such a set must not be handed to the par2 program either")
	}
	for _, other := range []string{"a.mkv", "./a.mkv", ".\\a.mkv"} {
		t.Run(fmt.Sprintf("%q", other), func(t *testing.T) {
			if build([]string{"a.mkv", other}, a, b).usable() {
				t.Fatal("a set with two entries for one file was accepted")
			}
		})
	}
}
