package db_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCheckIntegrityPassesOnHealthyDatabases(t *testing.T) {
	mainPath, actPath, _, _ := seedRecoveryFixture(t)
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	if rep := dbm.CheckIntegrity(context.Background()); !rep.OK() {
		t.Fatalf("healthy databases reported as damaged: %+v", rep)
	}
}

// Pages damaged on disk while the server is running are found by the check even though the server's own
// connection has not touched them yet.
func TestCheckIntegrityFindsDamageThatAppearsWhileRunning(t *testing.T) {
	mainPath, actPath, _, _ := seedRecoveryFixture(t)
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	fi, err := os.Stat(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(mainPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 64*1024)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := f.WriteAt(junk, fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	rep := dbm.CheckIntegrity(context.Background())
	if rep.MainProblem == "" {
		t.Fatal("overwritten pages in the main database were not detected")
	}
	if rep.ActivityProblem != "" {
		t.Errorf("activity database is intact but was reported: %s", rep.ActivityProblem)
	}
}

func damageMiddleOfFile(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 64*1024)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := f.WriteAt(junk, fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A start-up check that passed is reused inside the window (the files are not read again), a request
// with no tolerance for age reads them, and a failed result is never handed out again as a pass.
func TestIntegrityWithinReusesOnlyRecentPasses(t *testing.T) {
	mainPath, actPath, backupsDir, _ := seedRecoveryFixture(t)
	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	started := time.Now()
	rep, checkedAt := dbm.IntegrityWithin(ctx, time.Hour)
	if !rep.OK() || checkedAt.After(started) {
		t.Fatalf("start-up check not reused: ok=%v checkedAt=%v, opened before %v", rep.OK(), checkedAt, started)
	}

	damageMiddleOfFile(t, mainPath)
	if rep, at := dbm.IntegrityWithin(ctx, time.Hour); !rep.OK() || !at.Equal(checkedAt) {
		t.Fatalf("a pass inside the window must be returned without reading the files again: %+v at %v", rep, at)
	}
	if rep, _ := dbm.IntegrityWithin(ctx, 0); rep.MainProblem == "" {
		t.Fatal("a check with no age tolerance did not read the damaged file")
	}
	if rep, _ := dbm.IntegrityWithin(ctx, time.Hour); rep.MainProblem == "" {
		t.Fatal("a failed check was followed by a reused pass")
	}
}

// A check interrupted by its context found nothing only because it did not finish; it must not count.
func TestInterruptedIntegrityCheckIsNotRememberedAsAPass(t *testing.T) {
	mainPath, actPath, _, _ := seedRecoveryFixture(t)
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	dbm.CheckIntegrity(cancelled)
	damageMiddleOfFile(t, mainPath)
	if rep, _ := dbm.IntegrityWithin(context.Background(), time.Hour); rep.MainProblem == "" {
		t.Fatal("an interrupted check was reused as a pass")
	}
}
