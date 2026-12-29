package importer

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCycle127MasqueradeELFScriptLNKAndGzipRejected(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
		wantSub string
	}{
		{"linux_elf", append([]byte{0x7F, 'E', 'L', 'F', 2, 1, 1, 0}, bytes.Repeat([]byte{0x90}, 2048)...), "ELF"},
		{"shell_script", []byte("#!/bin/sh\nrm -rf /\n" + strings.Repeat("#", 2048)), "shell script"},
		{"win_lnk", append([]byte{0x4C, 0x00, 0x00, 0x00, 0x01, 0x14, 0x02, 0x00}, bytes.Repeat([]byte{0x01}, 2048)...), ".lnk"},
		{"gzip", append([]byte{0x1F, 0x8B, 0x08, 0x00}, bytes.Repeat([]byte{0x41}, 2048)...), "gzip"},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name+".mkv")
		if err := os.WriteFile(p, tc.payload, 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		res := SniffVideoFile(f, ".mkv", int64(len(tc.payload)), 1024)
		_ = f.Close()
		if res.Status != VideoIntegrityCorrupt || !strings.Contains(res.Reason, tc.wantSub) {
			t.Errorf("%s SniffVideoFile = %+v, want corrupt containing %q", tc.name, res, tc.wantSub)
		}
		masq := sniffMasqueradeOnly(tc.payload[:64])
		if masq.Status != VideoIntegrityCorrupt || !strings.Contains(masq.Reason, tc.wantSub) {
			t.Errorf("%s sniffMasqueradeOnly = %+v, want corrupt containing %q", tc.name, masq, tc.wantSub)
		}
	}
}

type sparseReaderAt struct {
	size   int64
	chunks map[int64][]byte
}

func (s *sparseReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= s.size {
		return 0, io.EOF
	}
	n := len(p)
	if off+int64(n) > s.size {
		n = int(s.size - off)
	}
	for i := 0; i < n; i++ {
		p[i] = 0
	}
	for start, data := range s.chunks {
		end := start + int64(len(data))
		if end <= off || start >= off+int64(n) {
			continue
		}
		cs := max(start, off)
		ce := min(end, off+int64(n))
		copy(p[cs-off:ce-off], data[cs-start:ce-start])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func encodeRAR5Vint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7F)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			break
		}
	}
	return out
}

func buildRAR5Block(body []byte) []byte {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 0}) // CRC placeholder
	b.Write(encodeRAR5Vint(uint64(len(body))))
	b.Write(body)
	return b.Bytes()
}

func TestCycle127InspectRAR5DetectsEncryptionPast1MiBAndRAR464BitLargeFile(t *testing.T) {
	// 1. RAR5: Entry #1 has 2 MiB unencrypted payload; Entry #2 has file encryption extra record (0x01).
	var body1 bytes.Buffer
	body1.Write(encodeRAR5Vint(2))       // File header
	body1.Write(encodeRAR5Vint(0x02))    // has data area
	body1.Write(encodeRAR5Vint(2 << 20)) // 2 MiB payload (> old 1 MiB offset limit!)
	blk1 := buildRAR5Block(body1.Bytes())

	// Entry #2: extra record [recSize=2, recType=0x01, dummy=0x00]
	extraEnc := []byte{0x02, 0x01, 0x00}
	var body2 bytes.Buffer
	body2.Write(encodeRAR5Vint(2))                     // File header
	body2.Write(encodeRAR5Vint(0x01))                  // has extra area
	body2.Write(encodeRAR5Vint(uint64(len(extraEnc)))) // extra size
	body2.Write(extraEnc)
	blk2 := buildRAR5Block(body2.Bytes())

	blk2Off := int64(8+len(blk1)) + (2 << 20)
	rar5Sparse := &sparseReaderAt{
		size: blk2Off + int64(len(blk2)) + 64,
		chunks: map[int64][]byte{
			0:       {0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00},
			8:       blk1,
			blk2Off: blk2,
		},
	}
	got5 := inspectRAR5(rar5Sparse, rar5Sparse.size)
	if !got5.Encrypted {
		t.Fatalf("expected RAR5 encryption detected past 2 MiB entry #1, got %+v", got5)
	}

	// 2. RAR4: Entry #1 is a >4 GiB file (LHD_LARGE 0x0100, LOW_PACK=1024, HIGH_PACK=1 -> 4 GiB + 1024),
	// followed by Entry #2 with password flag 0x0004!
	mainHdr := make([]byte, 13)
	mainHdr[2] = 0x73
	binary.LittleEndian.PutUint16(mainHdr[5:7], 13)

	largeFileHdr := make([]byte, 40)
	largeFileHdr[2] = 0x74
	binary.LittleEndian.PutUint16(largeFileHdr[3:5], 0x8000|0x0100) // ADD_SIZE + LHD_LARGE
	binary.LittleEndian.PutUint16(largeFileHdr[5:7], 40)
	binary.LittleEndian.PutUint32(largeFileHdr[7:11], 1024) // LOW_PACK_SIZE
	binary.LittleEndian.PutUint32(largeFileHdr[32:36], 1)   // HIGH_PACK_SIZE = 1 (4 GiB)

	encFileHdr := make([]byte, 11)
	encFileHdr[2] = 0x74
	binary.LittleEndian.PutUint16(encFileHdr[3:5], 0x0004) // LHD_PASSWORD
	binary.LittleEndian.PutUint16(encFileHdr[5:7], 11)

	entry1Off := int64(7 + len(mainHdr))
	entry2Off := entry1Off + int64(len(largeFileHdr)) + (1 << 32) + 1024
	rar4Sparse := &sparseReaderAt{
		size: entry2Off + int64(len(encFileHdr)) + 64,
		chunks: map[int64][]byte{
			0:         {0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00},
			7:         mainHdr,
			entry1Off: largeFileHdr,
			entry2Off: encFileHdr,
		},
	}
	got4 := inspectRAR4(rar4Sparse, rar4Sparse.size)
	if !got4.Encrypted {
		t.Fatalf("expected RAR4 encryption detected past >4 GiB LHD_LARGE entry #1, got %+v", got4)
	}
}

func TestCycle127SplitZIPNotFalseCorruptAndEncryptedSplitZIPCaught(t *testing.T) {
	dir := t.TempDir()

	// 1. Clean split ZIP volume (.zip.001, no EOCD because EOCD lives in .zip.002) -> NOT corrupt!
	cleanVol := make([]byte, 64)
	copy(cleanVol[0:4], "PK\x03\x04")
	binary.LittleEndian.PutUint16(cleanVol[6:8], 0x0000) // not encrypted
	binary.LittleEndian.PutUint16(cleanVol[8:10], 8)     // deflate
	pClean := filepath.Join(dir, "Movie.2026.zip.001")
	if err := os.WriteFile(pClean, cleanVol, 0o644); err != nil {
		t.Fatal(err)
	}
	f1, _ := os.Open(pClean)
	res1 := InspectArchiveFile(f1, int64(len(cleanVol)))
	_ = f1.Close()
	if res1.Format != "zip" || res1.Corrupt || res1.Encrypted {
		t.Fatalf("expected valid split .zip.001 to be non-corrupt & non-encrypted, got %+v", res1)
	}

	// 2. Spanned encrypted split ZIP volume (PK\x07\x08 + PK\x03\x04 with WinZip AES method 99) -> Encrypted=true!
	encVol := make([]byte, 64)
	copy(encVol[0:4], "PK\x07\x08")
	copy(encVol[4:8], "PK\x03\x04")
	binary.LittleEndian.PutUint16(encVol[10:12], 0x0001) // encrypted flag
	binary.LittleEndian.PutUint16(encVol[12:14], 99)     // WinZip AES
	pEnc := filepath.Join(dir, "Secret.2026.z01")
	if err := os.WriteFile(pEnc, encVol, 0o644); err != nil {
		t.Fatal(err)
	}
	f2, _ := os.Open(pEnc)
	res2 := InspectArchiveFile(f2, int64(len(encVol)))
	_ = f2.Close()
	if res2.Format != "zip" || !res2.Encrypted {
		t.Fatalf("expected spanned encrypted .z01 detected as Encrypted=true, got %+v", res2)
	}
}
