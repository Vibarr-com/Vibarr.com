package media

import (
	"bytes"
	"strings"
	"testing"
)

func TestCycle150ProbeStderrTailBufCapsMemory(t *testing.T) {
	tb := &tailBuf{max: 8192}
	chunk := bytes.Repeat([]byte("A"), 4096)
	for i := 0; i < 16; i++ {
		if _, err := tb.Write(chunk); err != nil {
			t.Fatalf("Write %d: %v", i, err)
		}
	}
	_, _ = tb.Write([]byte("FINAL_PROBE_ERROR"))
	out := tb.String()
	if len(out) > 8192 {
		t.Fatalf("expected tailBuf <= 8192 bytes, got %d", len(out))
	}
	if !strings.HasSuffix(out, "FINAL_PROBE_ERROR") {
		t.Fatalf("expected tailBuf to retain newest stderr suffix, got tail=%q", out[max(0, len(out)-40):])
	}
}
