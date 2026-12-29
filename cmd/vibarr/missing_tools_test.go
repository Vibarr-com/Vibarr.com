package main

import (
	"errors"
	"strings"
	"testing"
)

func TestMissingVideoToolsAreNamedAtStart(t *testing.T) {
	have := func(names ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			for _, n := range names {
				if n == name {
					return "/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		}
	}
	if msg := missingToolsNotice(have("ffmpeg", "ffprobe")); msg != "" {
		t.Fatalf("both tools present: %q", msg)
	}
	msg := missingToolsNotice(have())
	for _, want := range []string{"ffmpeg", "ffprobe", "install", "restart"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not mention %q", msg, want)
		}
	}
	msg = missingToolsNotice(have("ffmpeg"))
	if !strings.Contains(msg, "ffprobe") || strings.Contains(msg, "ffmpeg and") {
		t.Fatalf("only ffprobe is missing: %q", msg)
	}
}
