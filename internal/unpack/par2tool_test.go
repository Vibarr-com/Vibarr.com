package unpack

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// twoSetRelease builds a folder with two recovery sets: alpha (intact) and beta, whose file is
// damaged beyond its own recovery blocks. It returns the folder and a pristine copy of beta's file.
func twoSetRelease(t *testing.T) (dir, pristine string) {
	t.Helper()
	dir = t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "alpha.bin"), 40_000, 11)
	writeRandomFile(t, filepath.Join(dir, "beta.bin"), 40_000, 12)
	writeNamedPar2Set(t, dir, "alpha.par2", "alpha-set-id-000", 4096, 2, "alpha.bin")
	writeNamedPar2Set(t, dir, "beta.par2", "beta-set-id-0000", 4096, 1, "beta.bin")
	pristine = filepath.Join(t.TempDir(), "beta.bin")
	copyFile(t, filepath.Join(dir, "beta.bin"), pristine)
	flipBytes(t, filepath.Join(dir, "beta.bin"), 100, 16)
	flipBytes(t, filepath.Join(dir, "beta.bin"), 20_000, 16)
	return dir, pristine
}

func TestPar2ReportNamesTheDamagedSet(t *testing.T) {
	dir, _ := twoSetRelease(t)
	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	wantKind(t, err, KindCorrupt)
	if filepath.Base(report.DamagedSet) != "beta.par2" {
		t.Fatalf("damaged set = %q, want beta.par2 (files read: %v)", report.DamagedSet, report.Par2Files)
	}
}

func TestRepairWithPar2ToolRepairsOnlyTheDamagedSet(t *testing.T) {
	_, config, _ := isolateTools(t)
	dir, pristine := twoSetRelease(t)
	log := filepath.Join(t.TempDir(), "calls.log")
	stubTool(t, config, "par2", `for last; do :; done
echo "$1 $last" >> "`+log+`"
[ "$last" = beta.par2 ] && cp "`+pristine+`" beta.bin
exit 0`)

	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	report, err = RepairWithPar2Tool(context.Background(), dir, report, err)
	if err != nil {
		t.Fatalf("repair through the damaged set's own file failed: %v", err)
	}
	if len(report.Damaged()) != 0 {
		t.Fatalf("damage left after repair: %+v", report)
	}
	calls, _ := os.ReadFile(log)
	if strings.TrimSpace(string(calls)) != "repair beta.par2" {
		t.Fatalf("par2 tool calls = %q, want one repair of beta.par2", calls)
	}
}

func TestRepairWithPar2ToolRechecksBeforeAccepting(t *testing.T) {
	_, config, _ := isolateTools(t)
	dir, _ := twoSetRelease(t)
	// The tool claims success without fixing anything.
	stubTool(t, config, "par2", `exit 0`)
	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	_, err = RepairWithPar2Tool(context.Background(), dir, report, err)
	wantKind(t, err, KindCorrupt)
}

func TestRepairWithPar2ToolKeepsTheDamageErrorWithoutATool(t *testing.T) {
	isolateTools(t)
	dir, _ := twoSetRelease(t)
	report, damage := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	_, err := RepairWithPar2Tool(context.Background(), dir, report, damage)
	if err != damage {
		t.Fatalf("expected the original damage error, got %v", err)
	}
}

func TestRepairUnreadableWithPar2ToolVerifiesAfterRepair(t *testing.T) {
	_, config, _ := isolateTools(t)
	index := filepath.Join(t.TempDir(), "set.par2")
	log := filepath.Join(t.TempDir(), "calls.log")
	stubTool(t, config, "par2", `echo "$1" >> "`+log+`"; exit 0`)
	report := &Par2Report{UnreadableSets: []string{index}}
	if !RepairUnreadableWithPar2Tool(context.Background(), report) {
		t.Fatal("repair and verify both passed")
	}
	if calls, _ := os.ReadFile(log); strings.Join(strings.Fields(string(calls)), " ") != "repair verify" {
		t.Fatalf("par2 tool calls = %q, want repair then verify", calls)
	}

	stubTool(t, config, "par2", `[ "$1" = verify ] && exit 1; exit 0`)
	if RepairUnreadableWithPar2Tool(context.Background(), report) {
		t.Fatal("a set that fails verification after repair must not be accepted")
	}
	if RepairUnreadableWithPar2Tool(context.Background(), &Par2Report{}) {
		t.Fatal("nothing to repair is not a repair")
	}
}

// The tool deletes a set's recovery files once it has repaired and verified it, so the recheck
// no longer sees that set. The report must still say a recovery set was there and was used.
func TestRepairWithPar2ToolCountsTheSetTheToolPurged(t *testing.T) {
	_, config, _ := isolateTools(t)
	dir, pristine := twoSetRelease(t)
	if err := os.Remove(filepath.Join(dir, "alpha.par2")); err != nil {
		t.Fatal(err)
	}
	stubTool(t, config, "par2", `cp "`+pristine+`" beta.bin && rm -f beta.par2
exit 0`)

	report, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	wantKind(t, err, KindCorrupt)
	report, err = RepairWithPar2Tool(context.Background(), dir, report, err)
	if err != nil {
		t.Fatalf("repair through the tool failed: %v", err)
	}
	if report.Sets != 1 || !report.Repaired {
		t.Fatalf("sets=%d repaired=%v, want the purged set counted as repaired", report.Sets, report.Repaired)
	}
	if fileSum(t, filepath.Join(dir, "beta.bin")) != fileSum(t, pristine) {
		t.Fatal("beta.bin was not repaired")
	}
}

// Stopping the app while the tool runs is not a verdict on the release.
func TestRepairWithPar2ToolReportsCancellationNotDamage(t *testing.T) {
	_, config, _ := isolateTools(t)
	dir, _ := twoSetRelease(t)
	stubTool(t, config, "par2", `sleep 10`)
	report, damage := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	wantKind(t, damage, KindCorrupt)
	ctx, cancel := context.WithCancel(context.Background())
	stop := time.AfterFunc(200*time.Millisecond, cancel)
	defer stop.Stop()
	defer cancel()
	_, err := RepairWithPar2Tool(ctx, dir, report, damage)
	wantKind(t, err, KindCancelled)
}

// Recovery blocks of one set cannot repair another, so the message counts the damaged set's own.
func TestPar2DamageMessageCountsOnlyTheDamagedSetsOwnBlocks(t *testing.T) {
	dir, _ := twoSetRelease(t)
	_, err := CheckPar2(context.Background(), dir, Par2Options{Repair: true})
	if e := wantKind(t, err, KindCorrupt); !strings.Contains(e.Error(), "needs 2 recovery block(s) and 1 are available") {
		t.Fatalf("message = %q", e.Error())
	}
	_, err = CheckPar2(context.Background(), dir, Par2Options{})
	if e := wantKind(t, err, KindCorrupt); strings.Contains(e.Error(), "so it can be repaired") {
		t.Fatalf("a set short of its own blocks was called repairable: %q", e.Error())
	}
}

// The tool creates the file it rebuilds at its full size first. When it is stopped there, the
// next quick check must not take the right name and size as proof.
func TestToolRepairStoppedPartWayIsNotTrustedByTheQuickCheck(t *testing.T) {
	_, config, _ := isolateTools(t)
	dir, _ := twoSetRelease(t)
	target := filepath.Join(dir, "beta.bin")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	stubTool(t, config, "par2", `head -c 40000 /dev/zero > beta.bin
sleep 10`)
	report, damage := CheckPar2(context.Background(), dir, Par2Options{Repair: true, Quick: true})
	wantKind(t, damage, KindCorrupt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for i := 0; i < 160; i++ {
			if st, err := os.Stat(target); err == nil && st.Size() == 40000 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	_, err := RepairWithPar2Tool(ctx, dir, report, damage)
	wantKind(t, err, KindCancelled)
	if st, err := os.Stat(target); err != nil || st.Size() != 40000 {
		t.Fatalf("the test needs the half-written file in place: %v, %v", st, err)
	}

	isolateTools(t)
	_, err = CheckPar2(context.Background(), dir, Par2Options{Repair: true, Quick: true})
	wantKind(t, err, KindCorrupt)
}
