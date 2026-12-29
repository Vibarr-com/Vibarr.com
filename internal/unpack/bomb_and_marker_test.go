package unpack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

type unknownSizeStream struct {
	sent bool
	r    io.Reader
}

func (s *unknownSizeStream) next() (*entry, error) {
	if s.sent {
		return nil, io.EOF
	}
	s.sent = true
	return &entry{name: "payload.bin", size: -1}, nil
}

func (s *unknownSizeStream) Read(p []byte) (int, error) { return s.r.Read(p) }
func (s *unknownSizeStream) Close() error               { return nil }

func TestWriteStageEnforcesRatioForUnknownSizeEntry(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 128*1024)
	a := &archive{
		name:   "tiny.rar",
		packed: 100,
		open: func(string) (source, error) {
			return &unknownSizeStream{r: bytes.NewReader(payload)}, nil
		},
	}
	plan := []planned{{entry: entry{name: "payload.bin", size: -1}, rel: "payload.bin"}}
	stage := t.TempDir()

	_, err := a.writeStage(context.Background(), Options{
		MaxRatio:   10,
		RatioFloor: 4096,
	}, "", plan, stage, 0, 0)
	if err == nil {
		t.Fatal("expected archive-bomb ratio error for unknown-size entry")
	}
	var uerr *Error
	if !errors.As(err, &uerr) || uerr.Kind != KindTooLarge {
		t.Fatalf("expected KindTooLarge error, got %v", err)
	}
}

func TestPar2PathRejectsUnpackedMarkerName(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{
		".vibarr-unpacked.json",
		"sub/.vibarr-unpacked.json",
		"../outside.mkv",
	} {
		if _, ok := par2Path(dir, bad); ok {
			t.Fatalf("expected par2Path to reject %q", bad)
		}
	}
	if _, ok := par2Path(dir, "Movie.2026.mkv"); !ok {
		t.Fatal("expected par2Path to allow normal media filename")
	}
}
