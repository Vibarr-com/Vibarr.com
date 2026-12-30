package backup

import "testing"

func TestSplitManagedPathRejectsWindowsReservedNamesAndTrailingDots(t *testing.T) {
	for _, bad := range []string{
		"iptv/CON",
		"iptv/con.m3u",
		"iptv/NUL.xml",
		"iptv/COM1.txt",
		"iptv/lpt9",
		"iptv/playlist.",
	} {
		if _, _, ok := splitManagedPath(bad); ok {
			t.Errorf("splitManagedPath(%q) = ok, want rejected", bad)
		}
	}
	if root, name, ok := splitManagedPath("iptv/playlist-3.m3u"); !ok || root != "iptv" || name != "playlist-3.m3u" {
		t.Fatalf("splitManagedPath(valid) = (%q, %q, %v), want (iptv, playlist-3.m3u, true)", root, name, ok)
	}
}
