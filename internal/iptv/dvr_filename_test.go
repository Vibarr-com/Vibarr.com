package iptv

import (
	"strings"
	"testing"
)

func TestDVRLongNonLatinNamesStillMakeAFile(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }

	channel := strings.Repeat("频道", 60)
	program := strings.Repeat("Чемпионат мира ", 20)
	f, filename, _, _, err := mgr.prepareRecordingFile(t.TempDir(), channel, program, testNow)
	if err != nil {
		t.Fatalf("prepareRecordingFile: %v", err)
	}
	_ = f.Close()
	if len(filename) > 240 {
		t.Fatalf("file name is %d bytes, too long for common filesystems", len(filename))
	}
	if !strings.HasPrefix(filename, "频道") || !strings.Contains(filename, "Чемпионат") {
		t.Fatalf("file name lost the channel or program: %q", filename)
	}
	for _, seg := range []string{channel, program} {
		got := SanitizeDVRComponent(seg, "x")
		if strings.ContainsRune(got, '\uFFFD') {
			t.Fatalf("name was cut in the middle of a character: %q", got)
		}
	}
}
