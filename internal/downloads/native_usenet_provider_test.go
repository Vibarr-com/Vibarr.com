package downloads

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func fastRetries(tn *nativeTuning) {
	tn.retryBackoff = 5 * time.Millisecond
	tn.checkpointEvery = 20 * time.Millisecond
	tn.autoResume = []time.Duration{40 * time.Millisecond, 80 * time.Millisecond}
	tn.propagationRetry = 40 * time.Millisecond
}

func plainSet(n int, segs int) []nntptest.File {
	const segSize = 4096
	files := make([]nntptest.File, n)
	for i := range files {
		files[i] = nntptest.File{Name: fmt.Sprintf("data.part%02d.bin", i+1), Size: int64(segs*segSize) - 9, SegSize: segSize, Seed: uint64(i + 1)}
	}
	return files
}

func newProviderHarness(t *testing.T, srv *nntptest.Server, conns int) *nativeHarness {
	t.Helper()
	h := newNativeHarness(t, srv, conns)
	h.tune = fastRetries
	h.reboot()
	return h
}

// A transfer that breaks once is asked for again and never counted as a missing article.
func TestNativeUsenetRetriesBrokenTransfers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault nntptest.Fault
	}{
		{"connection reset mid-article", nntptest.FaultReset},
		{"503 reply", nntptest.FaultServerErr},
		{"400 idle timeout reply", nntptest.FaultIdle},
		{"480 sign-in lost", nntptest.FaultAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := plainSet(3, 12)
			srv := nntptest.New()
			srv.AddSet("rel", files)
			srv.Fault = func(_ string, _, part, attempt int) nntptest.Fault {
				if attempt == 1 && part%3 == 0 {
					return tc.fault
				}
				return nntptest.FaultNone
			}
			h := newProviderHarness(t, srv, 4)
			id := h.submit("rel", "Flaky.Provider", "")
			done := h.waitCompleted(id, 30*time.Second)
			if done.Failed {
				t.Fatalf("job failed: %s", done.FailReason)
			}
			assertFilesIdentical(t, h.outputDir(id), files)
		})
	}
}

// Damaged or unrelated articles are fetched from the backup provider.
func TestNativeUsenetBackupProviderFillsInBadArticles(t *testing.T) {
	for _, fault := range []nntptest.Fault{nntptest.FaultMissing, nntptest.FaultCRC, nntptest.FaultWrongSize, nntptest.FaultForeign, nntptest.FaultFarOffset} {
		t.Run(fmt.Sprintf("fault %d", fault), func(t *testing.T) {
			files := plainSet(3, 12)
			primary := nntptest.New()
			primary.AddSet("rel", files)
			primary.Fault = func(_ string, _, part, _ int) nntptest.Fault {
				if part%4 == 0 {
					return fault
				}
				return nntptest.FaultNone
			}
			backup := nntptest.New()
			backup.User, backup.Pass = "user", "pass"
			backup.AddSet("rel", files)
			backupAddr, err := backup.Start("127.0.0.1:0", nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(backup.Close)

			h := newProviderHarness(t, primary, 4)
			if _, err := h.svc.AddClient(context.Background(), AddClientInput{
				Name: "Backup", Kind: ClientKindVibarrUsenet,
				BaseURL: fmt.Sprintf("nntp://%s?conns=2", backupAddr), Username: "user", Secret: "pass",
			}); err != nil {
				t.Fatal(err)
			}
			id := h.submit("rel", "Needs.Backup", "")
			done := h.waitCompleted(id, 30*time.Second)
			if done.Failed {
				t.Fatalf("job failed: %s", done.FailReason)
			}
			assertFilesIdentical(t, h.outputDir(id), files)
			if got := backup.Stats().Bodies; got != 9 {
				t.Fatalf("backup provider should serve exactly the 9 bad articles, served %d", got)
			}
			if peak := backup.Stats().PeakConns; peak > 2 {
				t.Fatalf("backup provider allows 2 connections, saw %d", peak)
			}
		})
	}
}

// An article that claims a position far beyond the file must not create a huge sparse file.
func TestNativeUsenetIgnoresArticlesWithImpossibleOffsets(t *testing.T) {
	files := plainSet(1, 10)
	files = append(files, nntptest.File{Name: "data.vol00+10.par2", Size: 8 * 4096, SegSize: 4096, Seed: 77})
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, part, _ int) nntptest.Fault {
		if file == 0 && part == 5 {
			return nntptest.FaultFarOffset
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 4)
	id := h.submit("rel", "Far.Offset", "")
	h.waitCompleted(id, 30*time.Second)
	st, err := os.Stat(h.outputDir(id) + "/" + files[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > files[0].Size {
		t.Fatalf("file grew to %d bytes, posted size is %d", st.Size(), files[0].Size)
	}
}

// When the provider allows fewer connections than configured, the download settles at the number
// that works, says so, and finishes.
func TestNativeUsenetSettlesAtProviderConnectionLimit(t *testing.T) {
	for _, afterAuth := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused after sign-in %v", afterAuth), func(t *testing.T) {
			files := plainSet(4, 40)
			srv := nntptest.New()
			srv.AddSet("rel", files)
			srv.MaxConns = 3
			srv.LimitAfterAuth = afterAuth
			srv.BodyDelay = 4 * time.Millisecond
			h := newProviderHarness(t, srv, 10)
			id := h.submit("rel", "Limited.Account", "")
			notice := ""
			deadline := time.Now().Add(30 * time.Second)
			for h.completed(id) == nil {
				if time.Now().After(deadline) {
					t.Fatalf("never finished: %+v", h.queueItem(id))
				}
				if it := h.queueItem(id); it != nil && strings.Contains(it.Status, "only allows") {
					notice = it.Status
				}
				time.Sleep(2 * time.Millisecond)
			}
			if done := h.completed(id); done.Failed {
				t.Fatalf("job failed: %s", done.FailReason)
			}
			assertFilesIdentical(t, h.outputDir(id), files)
			if peak := srv.Stats().PeakTransfers; peak != 3 {
				t.Fatalf("server allows 3 connections, saw %d transfers at once", peak)
			}
			if !strings.Contains(notice, "only allows 3 of the 10 connections") {
				t.Fatalf("Activity should say the download settled at 3 connections, last notice %q", notice)
			}
		})
	}
}

// The configured connection count is a hard ceiling on sockets.
func TestNativeUsenetNeverOpensMoreSocketsThanConfigured(t *testing.T) {
	files := plainSet(6, 60)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.BodyDelay = time.Millisecond
	h := newProviderHarness(t, srv, 7)
	id := h.submit("rel", "Socket.Count", "")
	if done := h.waitCompleted(id, 30*time.Second); done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	st := srv.Stats()
	if st.PeakConns != 7 {
		t.Fatalf("want exactly 7 sockets at peak, saw %d", st.PeakConns)
	}
	if st.TotalConns != 7 {
		t.Fatalf("a healthy 6-file download should reuse its 7 sockets, opened %d", st.TotalConns)
	}
	h.waitIdle()
}

// A provider outage pauses the job with its progress, and the job carries on by itself once the
// provider is back. The release is never reported as failed.
func TestNativeUsenetWaitsOutProviderOutage(t *testing.T) {
	files := plainSet(3, 20)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	var down atomic.Bool
	var served atomic.Int64
	srv.Fault = func(string, int, int, int) nntptest.Fault {
		if down.Load() {
			return nntptest.FaultReset
		}
		if served.Add(1) == 25 {
			down.Store(true)
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 2)
	id := h.submit("rel", "Outage", "")
	it := h.waitQueue(id, 20*time.Second, "provider pause", func(it *LiveQueueItem) bool {
		return it != nil && it.State == "paused"
	})
	if !strings.Contains(it.Status, "try again automatically") || strings.Contains(it.Status, "read tcp") {
		t.Fatalf("pause reason should be plain English, got %q", it.Status)
	}
	if h.completed(id) != nil {
		t.Fatal("an outage must not fail the release")
	}
	if it.ProgressPct < 20 {
		t.Fatalf("progress before the outage should be kept, got %.1f%%", it.ProgressPct)
	}
	down.Store(false)
	done := h.waitCompleted(id, 30*time.Second)
	if done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
}

// A release that is mostly gone is given up quickly, with a reason a person can read, and leaves
// nothing in Staging.
func TestNativeUsenetGivesUpEarlyOnDeadRelease(t *testing.T) {
	files := plainSet(10, 50)
	files = append(files, nntptest.File{Name: "data.vol000+02.par2", Size: 2 * 4096, SegSize: 4096, Seed: 99})
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, _, _ int) nntptest.Fault {
		if file < 10 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 4)
	id := h.submit("rel", "Taken.Down", "")
	dir := h.outputDir(id)
	done := h.waitCompleted(id, 20*time.Second)
	if !done.Failed {
		t.Fatal("a dead release must fail")
	}
	if !strings.Contains(done.FailReason, "missing on your Usenet provider") {
		t.Fatalf("unclear reason: %q", done.FailReason)
	}
	if asked := srv.Stats().TotalConns; asked > 4 {
		t.Fatalf("opened %d sockets for a dead release", asked)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("partial files of a dead release should be removed, stat: %v", err)
	}
}

// A few missing articles that the repair files can cover do not stop the download early.
func TestNativeUsenetKeepsGoingWhenRepairFilesCanCoverTheGaps(t *testing.T) {
	files := plainSet(4, 30)
	files = append(files, nntptest.File{Name: "data.vol000+20.par2", Size: 20 * 4096, SegSize: 4096, Seed: 99})
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, part, _ int) nntptest.Fault {
		if file < 4 && part == 7 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 4)
	id := h.submit("rel", "Repairable", "")
	done := h.waitCompleted(id, 20*time.Second)
	if strings.Contains(done.FailReason, "stopped early") {
		t.Fatalf("stopped early although repair data covers the gaps: %q", done.FailReason)
	}
	if got, want := srv.Stats().Bodies, int64(4*29+20); got != want {
		t.Fatalf("every available article should be fetched: got %d, want %d", got, want)
	}
}

// The speed limit and the reason a job is paused survive a restart.
func TestNativeUsenetSpeedLimitAndPauseReasonSurviveRestart(t *testing.T) {
	files := plainSet(2, 10)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.User, srv.Pass = "user", "the-real-password"
	h := newProviderHarness(t, srv, 2)
	h.svc.native.SetSpeedLimitBps(3 << 20)
	id := h.submit("rel", "Wrong.Password", "")
	h.waitQueue(id, 10*time.Second, "sign-in pause", func(it *LiveQueueItem) bool { return it != nil && it.State == "paused" })
	h.reboot()
	h.svc.native.Restore(context.Background())
	if got := h.svc.native.SpeedLimitBps(); got != 3<<20 {
		t.Fatalf("speed limit after restart = %d, want %d", got, 3<<20)
	}
	it := h.queueItem(id)
	if it == nil || it.State != "paused" || !strings.Contains(it.Status, "username or password") {
		t.Fatalf("job should still be paused with its reason after a restart: %+v", it)
	}
}
