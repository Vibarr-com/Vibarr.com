package main

import (
	"strings"
	"testing"
)

func TestWordsThatAreNotOptionsStopTheStart(t *testing.T) {
	if err := extraArgsError(nil); err != nil {
		t.Fatalf("no extra words: %v", err)
	}
	err := extraArgsError([]string{"serve", "--config-dir", "/srv/vibarr"})
	if err == nil {
		t.Fatal("options written after an unknown word would be dropped without a message")
	}
	for _, want := range []string{`"serve"`, "--help"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message %q does not mention %s", err, want)
		}
	}
}
