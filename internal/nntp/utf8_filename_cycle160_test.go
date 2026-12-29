package nntp

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCycle160SanitizeArticleFilenameUTF8ByteCapAndSecurity(t *testing.T) {
	// 120 Japanese characters = 360 UTF-8 bytes (> 255-byte NAME_MAX on ext4/APFS).
	longJP := strings.Repeat("進撃の巨人", 28) + ".2160p.mkv"
	got := sanitizeArticleFilename(longJP)
	if !utf8.ValidString(got) {
		t.Fatalf("sanitized filename is invalid UTF-8: %q", got)
	}
	if len(got) > maxArticleFilenameBytes {
		t.Fatalf("byte length = %d, want <= %d (got %q)", len(got), maxArticleFilenameBytes, got)
	}
	if !strings.HasSuffix(got, ".mkv") {
		t.Fatalf("extension .mkv was not preserved: %q", got)
	}

	// BiDi RLO spoofing (U+202E) must be stripped.
	spoof := "movie_\u202evkm.exe"
	gotSpoof := sanitizeArticleFilename(spoof)
	if strings.ContainsRune(gotSpoof, '\u202e') {
		t.Fatalf("BiDi override rune survived sanitization: %q", gotSpoof)
	}

	// Windows reserved device names must be prefixed safely.
	gotNul := sanitizeArticleFilename("NUL.mkv")
	if strings.EqualFold(gotNul, "NUL.mkv") || !strings.HasPrefix(gotNul, "_") {
		t.Fatalf("Windows reserved name NUL.mkv not guarded: %q", gotNul)
	}
}
