package cleanup_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestAuditDuplicatesSaysWhenAFolderIsTooLargeToScanFully(t *testing.T) {
	_, _, svc, mainDir, _, fixedNow := setupDuplicateTestEnv(t)
	old := fixedNow.Add(-72 * time.Hour)
	for i := 0; i < 6; i++ {
		writeAgedVideo(t, mainDir, fmt.Sprintf("Movies/Stray.Film.%d.1080p.WEB-DL.mkv", 1990+i), 500+i, old)
	}

	rep, err := svc.AuditDuplicates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Truncated {
		t.Fatal("a small library was reported as only partly scanned")
	}

	defer cleanup.SetDuplicateWalkMaxFiles(3)()
	rep, err = svc.AuditDuplicates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.OrphanCount >= 6 {
		t.Fatalf("orphans = %d, the cap did not apply", rep.OrphanCount)
	}
	if !rep.Truncated {
		t.Fatal("the report hides that the scan stopped before reading every file")
	}
}
