//go:build !windows

package diagnostics

import (
	"math"
	"testing"
)

func TestVolumeWithOnlyReservedBlocksLeftHasNoFreeSpace(t *testing.T) {
	cases := []struct {
		name              string
		blocks, blockSize int64
		want              uint64
	}{
		{"ordinary volume", 1000, 4096, 4096000},
		{"empty volume", 0, 4096, 0},
		{"into the administrator's reserve", -2500, 4096, 0},
		{"lowest possible count", math.MinInt64, 4096, 0},
		{"invalid block size", 1000, 0, 0},
		{"negative block size", 1000, -512, 0},
		{"too large to count", math.MaxInt64, 1 << 20, math.MaxUint64},
	}
	for _, tc := range cases {
		if got := blocksToBytes(tc.blocks, tc.blockSize); got != tc.want {
			t.Errorf("%s: blocksToBytes(%d, %d) = %d, want %d", tc.name, tc.blocks, tc.blockSize, got, tc.want)
		}
	}
}

func TestFreeSpaceOfATempFolderIsWithinItsVolume(t *testing.T) {
	dir := t.TempDir()
	free, err := freeBytes(dir)
	if err != nil {
		t.Fatal(err)
	}
	totalGB, err := totalSpaceGB(dir)
	if err != nil {
		t.Fatal(err)
	}
	freeGB, err := freeSpaceGB(dir)
	if err != nil {
		t.Fatal(err)
	}
	if totalGB <= 0 || freeGB < 0 || freeGB > totalGB {
		t.Fatalf("free %.2f GiB of %.2f GiB is not a plausible volume", freeGB, totalGB)
	}
	if got := float64(free) / bytesPerGiB; math.Abs(got-freeGB) > 1 {
		t.Fatalf("freeBytes (%.2f GiB) and freeSpaceGB (%.2f GiB) disagree", got, freeGB)
	}
}
