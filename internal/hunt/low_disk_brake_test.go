package hunt

import (
	"context"
	"testing"
)

func TestHuntTitleSkipsWhenLowDiskBrakeActive(t *testing.T) {
	svc := NewService(nil, nil, nil, nil, nil, nil)
	svc.SetLowDiskCheck(func() bool { return true })

	rep, err := svc.HuntTitle(context.Background(), "movie", 42, AutoHuntOptions{})
	if err != nil {
		t.Fatalf("HuntTitle: %v", err)
	}
	if !rep.Skipped || rep.SkipReason != "low disk safety brake is active" {
		t.Fatalf("expected HuntTitle to skip on low disk brake, got skipped=%v reason=%q", rep.Skipped, rep.SkipReason)
	}
}
