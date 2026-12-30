package unpack

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPar2AllowUnpostedAcceptsOnlyAbsentNonVolumeFiles(t *testing.T) {
	dir := fixture(t, "par2extra")
	if _, err := checkPar2(t, dir, Par2Options{Repair: true}); !IsKind(err, KindCorrupt) {
		t.Fatalf("without the option the absent file is damage, got %v", err)
	}
	report, err := checkPar2(t, dir, Par2Options{Repair: true, AllowUnposted: true})
	if err != nil {
		t.Fatalf("intact volumes with an unposted file: %v", err)
	}
	if len(report.Unposted) != 1 || report.Unposted[0] != "payload.bin" || report.Repaired {
		t.Fatalf("unexpected report: %+v", report)
	}
	if _, err := os.Lstat(filepath.Join(dir, "payload.bin")); err == nil {
		t.Fatal("the unposted file must not be rebuilt")
	}

	dir = fixture(t, "par2extra")
	if err := os.Remove(filepath.Join(dir, "set.part3.rar")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkPar2(t, dir, Par2Options{Repair: true, AllowUnposted: true}); !IsKind(err, KindCorrupt) {
		t.Fatalf("an absent volume is never accepted, got %v", err)
	}
}

func TestSalvageUnpostedTakesTheProtectedFileOutOfADamagedArchive(t *testing.T) {
	dir := fixture(t, "par2extra")
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 1000, 16)
	if err := os.WriteFile(filepath.Join(dir, salvagePrefix+"1"), []byte("left by a crash"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	if !IsKind(err, KindCorrupt) {
		t.Fatalf("expected the repair to be impossible first, got %v", err)
	}
	got := SalvageUnposted(context.Background(), dir, report)
	if len(got) != 1 || filepath.Base(got[0]) != "payload.bin" {
		t.Fatalf("salvaged %v, want payload.bin", got)
	}
	if st, err := os.Stat(got[0]); err != nil || st.Size() != 6000 {
		t.Fatalf("salvaged file: %v, %v", st, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, salvagePrefix+"1")); err == nil {
		t.Fatal("a stale temporary file was left")
	}
	if _, err := checkPar2(t, dir, Par2Options{Repair: true}); err != nil {
		t.Fatalf("repair with the salvaged file: %v", err)
	}
	wantRestored(t, dir)
	if again := SalvageUnposted(context.Background(), dir, report); len(again) != 0 {
		t.Fatalf("an existing file was salvaged over: %v", again)
	}
}

// A crafted post can name a huge protected file and store a few bytes of it in an archive whose
// header claims the same size. Padding those bytes out to the claimed size would leave a file of
// terabytes for the next check to read; only a gap the recovery blocks could fill is padded.
func TestSalvageUnpostedDoesNotPadBeyondWhatRecoveryCanRebuild(t *testing.T) {
	dir := t.TempDir()
	const claimed = int64(1) << 40
	data := make([]byte, 4096)
	archive := append([]byte{}, rar5Signature...)
	archive = append(archive, rar5MainHeader...)
	archive = append(archive, rarFileHeader(rarEntry{name: "huge.bin"}, uint64(claimed), 0)...)
	archive = append(archive, data...)
	if err := os.WriteFile(filepath.Join(dir, "release.rar"), archive, 0o644); err != nil {
		t.Fatal(err)
	}
	report := &Par2Report{
		Files:           []Par2File{{Name: "huge.bin", Size: claimed, Missing: true, BadBlocks: 8192, Blocks: 8192}},
		BlocksNeeded:    8192,
		BlocksAvailable: 4,
	}
	got := SalvageUnposted(context.Background(), dir, report)
	if len(got) != 0 {
		st, _ := os.Stat(got[0])
		t.Fatalf("salvaged %v (size %d) from %d real bytes", got, st.Size(), len(data))
	}
	if _, err := os.Lstat(filepath.Join(dir, "huge.bin")); err == nil {
		t.Fatal("a padded file was left in the folder")
	}
}

func buildPar2Packet(setID par2ID, kind string, body []byte) []byte {
	pad := (4 - len(body)%4) % 4
	padded := make([]byte, len(body)+pad)
	copy(padded, body)
	length := uint64(par2HeaderSize + len(padded))
	hdr := make([]byte, par2HeaderSize)
	copy(hdr[0:8], par2Magic)
	binary.LittleEndian.PutUint64(hdr[8:16], length)
	copy(hdr[32:48], setID[:])
	copy(hdr[48:64], kind)
	sum := md5.New()
	sum.Write(hdr[32:])
	sum.Write(padded)
	copy(hdr[16:32], sum.Sum(nil))
	return append(hdr, padded...)
}

func buildPar2MainAndDesc(setID par2ID, sliceSize uint64, fileName string, fileSize uint64, fileData []byte) []byte {
	fileHash := md5.Sum(fileData)
	head := fileData
	if len(head) > 16384 {
		head = head[:16384]
	}
	headHash := md5.Sum(head)
	idHash := md5.New()
	idHash.Write(headHash[:])
	var sz [8]byte
	binary.LittleEndian.PutUint64(sz[:], fileSize)
	idHash.Write(sz[:])
	idHash.Write([]byte(fileName))
	var fileID par2ID
	copy(fileID[:], idHash.Sum(nil))

	var mainBody bytes.Buffer
	_ = binary.Write(&mainBody, binary.LittleEndian, sliceSize)
	_ = binary.Write(&mainBody, binary.LittleEndian, uint32(1))
	mainBody.Write(fileID[:])

	var descBody bytes.Buffer
	descBody.Write(fileID[:])
	descBody.Write(fileHash[:])
	descBody.Write(headHash[:])
	descBody.Write(sz[:])
	descBody.WriteString(fileName)

	var out bytes.Buffer
	out.Write(buildPar2Packet(setID, par2TypeMain, mainBody.Bytes()))
	out.Write(buildPar2Packet(setID, par2TypeFileDesc, descBody.Bytes()))
	return out.Bytes()
}

func TestSalvageUnpostedIgnoresFakeRecoveryBlocksAndOtherSets(t *testing.T) {
	dir := t.TempDir()
	// Decoy intact set (sorts first by setID): 64-byte slices, intact decoy.dat,
	// plus 500 fake 72-byte recovery packets (wrong length) AND 4 real 64-byte recovery packets.
	decoyData := bytes.Repeat([]byte("D"), 64)
	if err := os.WriteFile(filepath.Join(dir, "decoy.dat"), decoyData, 0o644); err != nil {
		t.Fatal(err)
	}
	decoyID := par2ID{0x01}
	var decoyPar bytes.Buffer
	decoyPar.Write(buildPar2MainAndDesc(decoyID, 64, "decoy.dat", uint64(len(decoyData)), decoyData))
	for i := uint32(0); i < 500; i++ {
		var fakeBody [8]byte // 4-byte exponent + 4 bytes != 64-byte sliceSize
		binary.LittleEndian.PutUint32(fakeBody[0:4], 100+i)
		decoyPar.Write(buildPar2Packet(decoyID, par2TypeRecovery, fakeBody[:]))
	}
	for i := uint32(0); i < 4; i++ {
		realBody := make([]byte, 4+64)
		binary.LittleEndian.PutUint32(realBody[0:4], i)
		decoyPar.Write(buildPar2Packet(decoyID, par2TypeRecovery, realBody))
	}
	if err := os.WriteFile(filepath.Join(dir, "decoy.par2"), decoyPar.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Damaged set (sorts second): protects huge.bin (16 MiB) with 1 MiB slices and ZERO valid
	// recovery blocks (only fake 72-byte recovery packets).
	const claimed = int64(16 << 20)
	targetID := par2ID{0x02}
	var targetPar bytes.Buffer
	targetPar.Write(buildPar2MainAndDesc(targetID, 1<<20, "huge.bin", uint64(claimed), []byte("stub")))
	for i := uint32(0); i < 50; i++ {
		var fakeBody [8]byte
		binary.LittleEndian.PutUint32(fakeBody[0:4], i)
		targetPar.Write(buildPar2Packet(targetID, par2TypeRecovery, fakeBody[:]))
	}
	if err := os.WriteFile(filepath.Join(dir, "target.par2"), targetPar.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// RAR containing only 4 KiB of huge.bin while declaring 16 MiB.
	archive := append([]byte{}, rar5Signature...)
	archive = append(archive, rar5MainHeader...)
	archive = append(archive, rarFileHeader(rarEntry{name: "huge.bin"}, uint64(claimed), 0)...)
	archive = append(archive, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(dir, "release.rar"), archive, 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	if !IsKind(err, KindCorrupt) {
		t.Fatalf("expected KindCorrupt from damaged target set, got %v", err)
	}
	// Only the 4 real recovery blocks on decoy.par2 may be counted; all 550 fake blocks are dropped.
	if report.BlocksAvailable != 4 {
		t.Fatalf("BlocksAvailable = %d, want 4 (fake blocks must be ignored)", report.BlocksAvailable)
	}
	var targetFile *Par2File
	for i := range report.Files {
		if report.Files[i].Name == "huge.bin" {
			targetFile = &report.Files[i]
		}
	}
	if targetFile == nil || targetFile.SetRecoveryBlocks != 0 {
		t.Fatalf("huge.bin SetRecoveryBlocks = %+v, want 0", targetFile)
	}
	// Even though decoy.par2 had 4 real blocks, target.par2 has 0, so salvage must NOT pad huge.bin.
	if got := SalvageUnposted(context.Background(), dir, report); len(got) != 0 {
		t.Fatalf("salvaged %v despite 0 valid recovery blocks in target set", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "huge.bin")); err == nil {
		t.Fatal("huge.bin must not be created")
	}
}

func TestSalvageUnpostedCleansSubfolderStaleFilesAndFailedDirs(t *testing.T) {
	dir := t.TempDir()
	staleDir := filepath.Join(dir, "sub", "nested")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(staleDir, salvagePrefix+"99999")
	if err := os.WriteFile(staleFile, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	keepDir := filepath.Join(dir, "keep")
	if err := os.MkdirAll(keepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(keepDir, "note.txt")
	if err := os.WriteFile(keepFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also include a RAR entry in a new subfolder whose gap exceeds maxGap so salvage fails.
	const claimed = int64(1) << 30
	archive := append([]byte{}, rar5Signature...)
	archive = append(archive, rar5MainHeader...)
	archive = append(archive, rarFileHeader(rarEntry{name: "fresh/deep/huge.bin"}, uint64(claimed), 0)...)
	archive = append(archive, make([]byte, 1024)...)
	if err := os.WriteFile(filepath.Join(dir, "release.rar"), archive, 0o644); err != nil {
		t.Fatal(err)
	}
	report := &Par2Report{
		Files: []Par2File{{
			Name:              "fresh/deep/huge.bin",
			Size:              claimed,
			Missing:           true,
			BadBlocks:         1024,
			Blocks:            1024,
			SliceSize:         1 << 20,
			SetRecoveryBlocks: 0,
		}},
	}
	if got := SalvageUnposted(context.Background(), dir, report); len(got) != 0 {
		t.Fatalf("expected failed salvage, got %v", got)
	}
	if _, err := os.Lstat(staleFile); err == nil {
		t.Fatal("stale temp file in subfolder was not removed")
	}
	if _, err := os.Lstat(filepath.Join(dir, "sub")); err == nil {
		t.Fatal("empty subfolder left behind after removing stale temp file")
	}
	if _, err := os.Lstat(filepath.Join(dir, "fresh")); err == nil {
		t.Fatal("empty subfolder created by failed salvage was not cleaned up")
	}
	if _, err := os.Lstat(keepFile); err != nil {
		t.Fatalf("unrelated file was disturbed: %v", err)
	}
}

func TestPar2RejectsOutOfRangeExponentsAndInternalMarkers(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("A"), 64)
	if err := os.WriteFile(filepath.Join(dir, "sample.bin"), bytes.Repeat([]byte("B"), 64), 0o644); err != nil {
		t.Fatal(err)
	}
	setID := par2ID{0x09}
	var par bytes.Buffer
	par.Write(buildPar2MainAndDesc(setID, 64, "sample.bin", uint64(len(data)), data))
	// Recovery packets with exponent >= 65535 alias modulo 65535 in GF(2^16) and must be ignored.
	for i := uint32(0); i < 16; i++ {
		recBody := make([]byte, 4+64)
		binary.LittleEndian.PutUint32(recBody[0:4], 65535+i)
		par.Write(buildPar2Packet(setID, par2TypeRecovery, recBody))
	}
	if err := os.WriteFile(filepath.Join(dir, "set.par2"), par.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	if !IsKind(err, KindCorrupt) {
		t.Fatalf("expected KindCorrupt, got %v", err)
	}
	if report.BlocksAvailable != 0 {
		t.Fatalf("BlocksAvailable = %d, want 0 for exponents >= 65535", report.BlocksAvailable)
	}
	if _, ok := par2Path(dir, ".vibarr-usenet-job"); ok {
		t.Fatal("par2Path must refuse internal .vibarr- marker files")
	}
}

// A salvaged file is imported like any extracted one, so it must be as readable as they are.
func TestSalvageUnpostedGivesTheFileTheSameModeAsExtractedFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not kept on Windows")
	}
	dir := fixture(t, "par2extra")
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 1000, 16)
	report, err := checkPar2(t, dir, Par2Options{Repair: true})
	if !IsKind(err, KindCorrupt) {
		t.Fatalf("expected the repair to be impossible first, got %v", err)
	}
	got := SalvageUnposted(context.Background(), dir, report)
	if len(got) != 1 {
		t.Fatalf("salvaged %v, want one file", got)
	}
	refPath := filepath.Join(t.TempDir(), "extracted.bin")
	ref, err := os.OpenFile(refPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_ = ref.Close()
	want, err := os.Stat(refPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(got[0])
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != want.Mode().Perm() {
		t.Fatalf("salvaged file mode = %v, extracted files get %v", st.Mode().Perm(), want.Mode().Perm())
	}
}

// The unpacker refuses an archive that claims to grow a thousandfold; taking one file out of it
// for a repair follows the same rule, however many recovery blocks the set claims.
func TestSalvageUnpostedRefusesAnEntryFarLargerThanItsArchive(t *testing.T) {
	dir := t.TempDir()
	const claimed = int64(1) << 40
	archive := append([]byte{}, rar5Signature...)
	archive = append(archive, rar5MainHeader...)
	archive = append(archive, rarFileHeader(rarEntry{name: "huge.bin"}, uint64(claimed), 0)...)
	archive = append(archive, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(dir, "release.rar"), archive, 0o644); err != nil {
		t.Fatal(err)
	}
	report := &Par2Report{
		Files: []Par2File{{Name: "huge.bin", Size: claimed, Missing: true, BadBlocks: 8192, Blocks: 8192,
			SliceSize: 128 << 20, SetRecoveryBlocks: 32768}},
	}
	got := SalvageUnposted(context.Background(), dir, report)
	for _, p := range got {
		_ = os.Remove(p)
	}
	if len(got) != 0 {
		t.Fatalf("salvaged %v from a %d-byte archive", got, len(archive))
	}
	if left := tree(t, dir); len(left) != 1 {
		t.Fatalf("files left in the folder: %v", left)
	}
}

// The caller removes every returned path in order once the repair is done; folders made for a
// salvaged file are part of that list, so nothing of the salvage stays in the download.
func TestSalvageUnpostedReturnsTheFoldersItMadeForRemoval(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("salvage me "), 300)
	archive := buildRAR5(
		rarEntry{name: "fresh/deep/one.bin", data: data},
		rarEntry{name: "fresh/other/two.bin", data: data},
	)
	if err := os.WriteFile(filepath.Join(dir, "release.rar"), archive, 0o644); err != nil {
		t.Fatal(err)
	}
	want := func(name string) Par2File {
		return Par2File{Name: name, Size: int64(len(data)), Missing: true, BadBlocks: 1, Blocks: 1, SliceSize: 4096, SetRecoveryBlocks: 1}
	}
	report := &Par2Report{Files: []Par2File{want("fresh/deep/one.bin"), want("fresh/other/two.bin")}}
	got := SalvageUnposted(context.Background(), dir, report)
	if len(got) < 2 || filepath.Base(got[0]) != "one.bin" || filepath.Base(got[1]) != "two.bin" {
		t.Fatalf("salvaged %v, want the two files first", got)
	}
	for _, p := range got {
		_ = os.Remove(p)
	}
	if _, err := os.Lstat(filepath.Join(dir, "fresh")); err == nil {
		t.Fatalf("folders made for the salvage were left behind: %v", tree(t, dir))
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Fatalf("left in the folder: %v", left)
	}
}
