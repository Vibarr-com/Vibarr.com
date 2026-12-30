package cleanup_test

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestAuditDuplicatesHonoursEveryIgnoreRule(t *testing.T) {
	_, _, svc, mainDir, _, fixedNow := setupDuplicateTestEnv(t)
	ctx := context.Background()
	old := fixedNow.Add(-72 * time.Hour)
	writeAgedVideo(t, mainDir, "Movies/Zeta.Orphan.2019.1080p.WEB-DL.mkv", 1800, old)

	rep, err := svc.AuditDuplicates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(rep.Groups))
	}
	for i := 0; i < 520; i++ {
		if _, err := svc.AddDuplicateIgnore(ctx, fmt.Sprintf("dup_%024d", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.AddDuplicateIgnore(ctx, rep.Groups[0].PairKey, "zeta"); err != nil {
		t.Fatal(err)
	}
	rep, err = svc.AuditDuplicates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Groups) != 0 {
		t.Fatalf("an ignored group came back once more than 500 rules were saved")
	}
	if len(rep.Ignores) != 521 {
		t.Fatalf("ignores listed = %d, want 521", len(rep.Ignores))
	}
}
