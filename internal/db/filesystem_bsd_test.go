//go:build darwin || freebsd

package db

import "testing"

func TestKernelFilesystemNameStopsAtTheTerminator(t *testing.T) {
	cases := []struct {
		field []int8
		want  string
	}{
		{[]int8{'n', 'f', 's', 0, 'x', 'x'}, "nfs"},
		{[]int8{'f', 'u', 's', 'e', 'f', 's', 0, 0}, "fusefs"},
		{[]int8{'a', 'p', 'f', 's'}, "apfs"},
		{[]int8{0, 'z'}, ""},
		{nil, ""},
	}
	for _, tc := range cases {
		if got := cString(tc.field); got != tc.want {
			t.Errorf("cString(%v) = %q, want %q", tc.field, got, tc.want)
		}
	}
}

func TestTempFolderReportsAFilesystemName(t *testing.T) {
	if name := filesystemTypeName(t.TempDir()); name == "" {
		t.Fatal("the filesystem of an existing folder must have a name on this system")
	}
}
