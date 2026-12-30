package downloads

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func buildTestZipBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestNativeUsenetNestedArchiveUnpackAndCleanup(t *testing.T) {
	dir := t.TempDir()
	// Nested archive (outer.zip -> inner.zip -> Movie.mkv) plus leftover .par2/.sfv.
	mkvBytes := bytes.Repeat([]byte("NESTED-ARCHIVE-VIDEO-STREAM"), 32)
	innerZip := buildTestZipBytes(t, map[string][]byte{"Nested.Movie.2026.1080p.mkv": mkvBytes})
	outerZip := buildTestZipBytes(t, map[string][]byte{"inner.zip": innerZip})

	if err := os.WriteFile(filepath.Join(dir, "outer.zip"), outerZip, 0o644); err != nil {
		t.Fatalf("write outer.zip: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release.par2"), []byte("PAR2"), 0o644); err != nil {
		t.Fatalf("write par2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release.sfv"), []byte("SFV"), 0o644); err != nil {
		t.Fatalf("write sfv: %v", err)
	}

	if err := finalizeNativeJob(context.Background(), dir, 0, 2, ""); err != nil {
		t.Fatalf("finalizeNativeJob failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "Nested.Movie.2026.1080p.mkv"))
	if err != nil {
		t.Fatalf("expected nested MKV to be extracted: %v", err)
	}
	if !bytes.Equal(got, mkvBytes) {
		t.Fatalf("extracted nested MKV mismatch")
	}
	for _, leftover := range []string{"outer.zip", "inner.zip", "release.par2", "release.sfv"} {
		if _, err := os.Stat(filepath.Join(dir, leftover)); !os.IsNotExist(err) {
			t.Fatalf("expected leftover archive/parity file %s to be cleaned up", leftover)
		}
	}
}

func TestNativeUsenetDurableRestartPersistenceAndControls(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	stagingDir := filepath.Join(dir, "staging")
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}

	payload := bytes.Repeat([]byte("PERSISTED-USENET-VIDEO"), 32)
	art := testYEncPart("Persist.2026.1080p.mkv", int64(len(payload)), 1, 1, 1, int64(len(payload)), payload)
	nntpURL, stopNNTP := startTestNNTP(t, "u", "p", map[string][]byte{"persist1@vibarr.test": art})
	defer stopNNTP()

	nzbXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="u@t" date="1700000000" subject='Persist 2026 "Persist.2026.1080p.mkv" yEnc (1/1)'>
    <segments><segment bytes="%d" number="1">persist1@vibarr.test</segment></segments>
  </file>
</nzb>`, len(payload))
	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(nzbXML))
	}))
	defer nzbSrv.Close()

	ctx := context.Background()
	svc1 := NewService(dbm)
	svc1.SetNativeStagingDir(stagingDir)
	svc1.SetNativeAllowLoopbackForTest(true)

	client, err := svc1.AddClient(ctx, AddClientInput{
		Name: "BuiltIn", Kind: ClientKindVibarrUsenet, BaseURL: nntpURL, Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}

	// Pause built-in queue before grabbing so job sits durably persisted in paused state.
	if _, err := svc1.ControlBulk(ctx, client.ID, "pause_all"); err != nil {
		t.Fatalf("ControlBulk pause_all: %v", err)
	}
	_, disp, err := svc1.Grab(ctx, GrabInput{
		ReleaseTitle: "Persist.2026.1080p{{ArchivePass}}",
		Link:         nzbSrv.URL + "/persist.nzb",
		Protocol:     "usenet",
	})
	if err != nil {
		t.Fatalf("Grab: %v", err)
	}
	if _, err := svc1.ControlItem(ctx, ControlItemInput{
		ClientID: client.ID, ExternalID: disp.ExternalID, Action: "priority", Priority: "high",
	}); err != nil {
		t.Fatalf("ControlItem priority: %v", err)
	}
	// Simulate graceful Vibarr restart: close svc1 and boot fresh svc2 on the same Staging dir.
	svc1.Close()

	svc2 := NewService(dbm)
	defer svc2.Close()
	svc2.SetNativeStagingDir(stagingDir)
	svc2.SetNativeAllowLoopbackForTest(true)
	svc2.RestoreNativeQueue(ctx)

	q, qErrs := svc2.PollLiveQueues(ctx)
	if len(qErrs) > 0 || len(q) != 1 {
		t.Fatalf("expected 1 restored native job after restart, got %+v errs=%v", q, qErrs)
	}
	if q[0].ExternalID != disp.ExternalID || !q[0].Paused || q[0].Priority != "high" || q[0].Title != "Persist.2026.1080p" {
		t.Fatalf("restored job metadata mismatch: %+v", q[0])
	}

	// Resume restored job -> downloads from mock NNTP and completes cleanly.
	if _, err := svc2.ControlItem(ctx, ControlItemInput{
		ClientID: client.ID, ExternalID: disp.ExternalID, Action: "resume",
	}); err != nil {
		t.Fatalf("ControlItem resume: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var done *CompletedDownload
	for time.Now().Before(deadline) {
		comp, _ := svc2.PollCompleted(ctx)
		for i := range comp {
			if comp[i].ExternalID == disp.ExternalID {
				done = &comp[i]
				break
			}
		}
		if done != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if done == nil || done.Failed {
		t.Fatalf("restored job did not complete cleanly: %+v", done)
	}
	// Persisted .json/.nzb state must be removed once completed.
	if _, err := os.Stat(filepath.Join(stagingDir, nativeStateDirName, disp.ExternalID+".json")); !os.IsNotExist(err) {
		t.Fatalf("expected persisted state JSON to be deleted after completion")
	}

	// Workspace cutoff disables vibarr_usenet cleanly.
	cut, err := svc2.CutoffProtocols(ctx, []string{"usenet"})
	if err != nil {
		t.Fatalf("CutoffProtocols: %v", err)
	}
	if cut.DisabledClients != 1 {
		t.Fatalf("expected vibarr_usenet client to be disabled by usenet cutoff, got %+v", cut)
	}
}
