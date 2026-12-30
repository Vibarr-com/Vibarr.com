package unpack

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func TestScanPar2FileIgnoresUnverifiedSetIDsAndHonorsCancel(t *testing.T) {
	dir := t.TempDir()
	// 1. 500 64-byte packets with distinct Set IDs and invalid MD5s must create ZERO sets.
	var buf bytes.Buffer
	for i := 0; i < 500; i++ {
		var pkt [par2HeaderSize]byte
		copy(pkt[0:8], par2Magic)
		binary.LittleEndian.PutUint64(pkt[8:16], par2HeaderSize)
		binary.LittleEndian.PutUint32(pkt[32:36], uint32(i+1))
		copy(pkt[48:64], par2TypeMain)
		buf.Write(pkt[:])
	}
	bogusPath := filepath.Join(dir, "bogus.par2")
	if err := os.WriteFile(bogusPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sets := map[par2ID]*par2Set{}
	var budget int64
	scanPar2File(context.Background(), bogusPath, sets, &budget)
	if len(sets) != 0 {
		t.Fatalf("expected 0 sets from unverified packets, got %d", len(sets))
	}

	// 2. Repeated invalid-length PAR2 magic with a canceled context returns immediately.
	var badMagic bytes.Buffer
	for i := 0; i < 2000; i++ {
		badMagic.WriteString(par2Magic)
	}
	badPath := filepath.Join(dir, "badmagic.par2")
	if err := os.WriteFile(badPath, badMagic.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scanPar2File(ctx, badPath, sets, &budget)
	if len(sets) != 0 {
		t.Fatalf("expected 0 sets on canceled scan, got %d", len(sets))
	}
}

func TestSevenZipRejectsCraftedHugeFileCountHeader(t *testing.T) {
	// Construct a tiny (~44-byte) 7z archive with valid start header CRCs whose raw kHeader
	// declares 0xFFFFFFFF (4.29 billion) files inside kFilesInfo. Without our pre-check,
	// bodgit/sevenzip would try to allocate ~500 GB and crash the Go runtime.
	// Raw NextHeader: kHeader (0x01), kFilesInfo (0x05), 7z uint64 0xFFFFFFFF (0xF0, 0xFF, 0xFF, 0xFF, 0xFF), kEnd (0x00).
	nextHeader := []byte{0x01, 0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00}
	nextCRC := crc32.ChecksumIEEE(nextHeader)

	var start [32]byte
	copy(start[0:6], []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C})
	start[6] = 0x00
	start[7] = 0x04
	binary.LittleEndian.PutUint64(start[12:20], 0)                       // NextHeaderOffset = 0
	binary.LittleEndian.PutUint64(start[20:28], uint64(len(nextHeader))) // NextHeaderSize
	binary.LittleEndian.PutUint32(start[28:32], nextCRC)                 // NextHeaderCRC
	startCRC := crc32.ChecksumIEEE(start[12:32])
	binary.LittleEndian.PutUint32(start[8:12], startCRC)

	dir := t.TempDir()
	path := filepath.Join(dir, "bomb.7z")
	raw := append(start[:], nextHeader...)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	arch, err := locateSevenZip(path)
	if err != nil {
		t.Fatalf("locateSevenZip: %v", err)
	}
	src, err := arch.open("")
	if err == nil {
		_ = src.Close()
		t.Fatal("expected crafted 7z declaring 4.29 billion files to be rejected")
	}
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt {
		t.Fatalf("expected KindCorrupt unpack.Error, got %T %v", err, err)
	}
}
