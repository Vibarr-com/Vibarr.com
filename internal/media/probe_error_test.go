package media

import (
	"strings"
	"testing"
)

func TestUnreadableFileErrorIsPlainAndHidesHostPaths(t *testing.T) {
	abs := "/srv/library/Movies/Not A Video (2020).mkv"
	stderr := "[matroska,webm @ 0x13f107f60] EBML header parsing failed\nfile:" + abs + ": Invalid data found when processing input\n"
	msg := unreadableFileError(abs, stderr).Error()
	if !strings.HasPrefix(msg, "this file could not be read as a video") {
		t.Fatalf("message should start in plain words, got %q", msg)
	}
	for _, leak := range []string{"/srv/library", "0x13f107f60", "file:"} {
		if strings.Contains(msg, leak) {
			t.Errorf("message leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "EBML header parsing failed") || !strings.Contains(msg, "Invalid data found") {
		t.Errorf("the tool's own reason should be kept as detail: %s", msg)
	}
	if got := unreadableFileError(abs, "").Error(); strings.Contains(got, "(") {
		t.Errorf("no empty detail expected: %q", got)
	}
}
