package downloads

import (
	"context"
	"fmt"
	"github.com/vibarr/vibarr/internal/unpack"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func finishTestJob(e *nativeUsenetEngine, extID, outDir string, failed bool, reason string) {
	job := &nativeUsenetJob{
		ExternalID:      extID,
		ClientID:        7,
		ClientName:      "Built-In",
		Title:           "Example.Release.1080p",
		Category:        "movies",
		OutputDir:       outDir,
		DownloadedBytes: 1234,
		State:           nativeStateDownloading,
	}
	e.mu.Lock()
	e.queue = append(e.queue, job)
	e.mu.Unlock()
	e.persistJob(context.Background(), job, []byte("<nzb/>"))
	e.finishJob(job, failed, reason)
}

func TestNativeFinishedOutcomeSurvivesRestart(t *testing.T) {
	staging := t.TempDir()
	first := NewService(nil)
	first.SetNativeStagingDir(staging)
	finishTestJob(first.native, "vibarr_nzb_aaaaaaaaaaaa", filepath.Join(staging, "ok"), false, "")
	finishTestJob(first.native, "vibarr_nzb_bbbbbbbbbbbb", filepath.Join(staging, "bad"), true, "repair needed")
	first.Close()

	second := NewService(nil)
	second.SetNativeStagingDir(staging)
	defer second.Close()
	got := second.native.PollCompleted(7)
	if len(got) != 2 {
		t.Fatalf("outcomes after restart = %d, want 2", len(got))
	}
	byID := map[string]CompletedDownload{}
	for _, c := range got {
		byID[c.ExternalID] = c
	}
	bad := byID["vibarr_nzb_bbbbbbbbbbbb"]
	if !bad.Failed || bad.FailReason != "repair needed" || bad.OutputPath != filepath.Join(staging, "bad") {
		t.Fatalf("failed outcome not restored intact: %+v", bad)
	}
	ok := byID["vibarr_nzb_aaaaaaaaaaaa"]
	if ok.Failed || ok.SizeBytes != 1234 || ok.Name != "Example.Release.1080p" || ok.Kind != ClientKindVibarrUsenet {
		t.Fatalf("completed outcome not restored intact: %+v", ok)
	}
	if q := second.native.PollQueue(7); len(q) != 0 {
		t.Fatalf("finished jobs must not return to the queue, got %d", len(q))
	}
	stateDir := filepath.Join(staging, nativeStateDirName)
	for _, leftover := range []string{"vibarr_nzb_aaaaaaaaaaaa.json", "vibarr_nzb_aaaaaaaaaaaa.nzb"} {
		if _, err := os.Stat(filepath.Join(stateDir, leftover)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed once the job has finished", leftover)
		}
	}

	if err := second.native.Remove("vibarr_nzb_bbbbbbbbbbbb", false); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "vibarr_nzb_bbbbbbbbbbbb"+nativeOutcomeSuffix)); !os.IsNotExist(err) {
		t.Fatal("removing a finished job must delete its stored outcome")
	}
}

func TestNativeFinishedOutcomeWinsOverStaleJobFile(t *testing.T) {
	staging := t.TempDir()
	first := NewService(nil)
	first.SetNativeStagingDir(staging)
	finishTestJob(first.native, "vibarr_nzb_cccccccccccc", filepath.Join(staging, "out"), false, "")
	first.Close()

	// A crash between writing the outcome and deleting the job file leaves both on disk.
	stateDir := filepath.Join(staging, nativeStateDirName)
	stale := `{"external_id":"vibarr_nzb_cccccccccccc","client_id":7,"title":"Example.Release.1080p","priority":"normal"}`
	if err := os.WriteFile(filepath.Join(stateDir, "vibarr_nzb_cccccccccccc.json"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	nzb := `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="a.bin (1/1)"><groups><group>a.b.c</group></groups><segments><segment bytes="10" number="1">x@y</segment></segments></file></nzb>`
	if err := os.WriteFile(filepath.Join(stateDir, "vibarr_nzb_cccccccccccc.nzb"), []byte(nzb), 0o600); err != nil {
		t.Fatal(err)
	}

	second := NewService(nil)
	second.SetNativeStagingDir(staging)
	defer second.Close()
	if q := second.native.PollQueue(7); len(q) != 0 {
		t.Fatalf("a finished job must not be downloaded again, queue has %d", len(q))
	}
	if got := second.native.PollCompleted(7); len(got) != 1 {
		t.Fatalf("outcomes = %d, want 1", len(got))
	}
	if _, err := os.Stat(filepath.Join(stateDir, "vibarr_nzb_cccccccccccc.nzb")); !os.IsNotExist(err) {
		t.Fatal("stale job files of a finished job should be cleaned up on restore")
	}
}

func TestNativeFinishedOutcomesAreBounded(t *testing.T) {
	staging := t.TempDir()
	svc := NewService(nil)
	svc.SetNativeStagingDir(staging)
	defer svc.Close()
	for i := 0; i < maxNativeCompletedKeep+5; i++ {
		finishTestJob(svc.native, fmt.Sprintf("vibarr_nzb_%012x", i), filepath.Join(staging, "out"), false, "")
	}
	entries, err := os.ReadDir(filepath.Join(staging, nativeStateDirName))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxNativeCompletedKeep {
		t.Fatalf("state folder holds %d files, want %d", len(entries), maxNativeCompletedKeep)
	}
	if _, err := os.Stat(filepath.Join(staging, nativeStateDirName, fmt.Sprintf("vibarr_nzb_%012x", 0)+nativeOutcomeSuffix)); !os.IsNotExist(err) {
		t.Fatal("the oldest outcome should be dropped first")
	}
}

func TestNativeFinishedHookFires(t *testing.T) {
	staging := t.TempDir()
	svc := NewService(nil)
	svc.SetNativeStagingDir(staging)
	defer svc.Close()
	fired := make(chan struct{}, 1)
	svc.SetNativeFinishedHook(func() { fired <- struct{}{} })
	finishTestJob(svc.native, "vibarr_nzb_dddddddddddd", filepath.Join(staging, "out"), true, "no extractor")
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("finish hook was not called")
	}
}

func TestNativeLocalFaultIsRecordedAndSurvivesRestart(t *testing.T) {
	staging := t.TempDir()
	first := NewService(nil)
	first.SetNativeStagingDir(staging)
	job := &nativeUsenetJob{ExternalID: "vibarr_nzb_eeeeeeeeeeee", ClientID: 7, Title: "Example.Release.1080p", OutputDir: filepath.Join(staging, "out")}
	first.native.mu.Lock()
	first.native.queue = append(first.native.queue, job)
	first.native.mu.Unlock()
	first.native.failJobLocally(job, "disk write error")
	finishTestJob(first.native, "vibarr_nzb_ffffffffffff", filepath.Join(staging, "bad"), true, "archive is damaged")
	first.Close()

	second := NewService(nil)
	second.SetNativeStagingDir(staging)
	defer second.Close()
	byID := map[string]CompletedDownload{}
	for _, c := range second.native.PollCompleted(7) {
		byID[c.ExternalID] = c
	}
	if c := byID["vibarr_nzb_eeeeeeeeeeee"]; !c.Failed || !c.LocalFault {
		t.Fatalf("a failure caused by this install must be recorded as a local fault: %+v", c)
	}
	if c := byID["vibarr_nzb_ffffffffffff"]; !c.Failed || c.LocalFault {
		t.Fatalf("a failure caused by the release must not be recorded as a local fault: %+v", c)
	}
}

func TestUnpackFailuresAreClassifiedByWhoIsAtFault(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "example.rar")
	if err := os.WriteFile(archive, []byte("Rar!\x1a\x07\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := unpackArchive(context.Background(), dir, archive, "", 0, nil)
	if err == nil {
		t.Fatal("a truncated archive must fail to unpack")
	}
	if isLocalFault(err) {
		t.Fatalf("a damaged archive is the release's fault: %v", err)
	}

	for _, kind := range []unpack.Kind{unpack.KindNoTool, unpack.KindIO, unpack.KindDiskFull} {
		wrapped := fmt.Errorf("finalise: %w", &unpack.Error{Kind: kind, Archive: "example.zip"})
		if !isLocalFault(wrapped) {
			t.Errorf("unpack failure kind %v is this install's fault, not the release's", kind)
		}
	}
}
