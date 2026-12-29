package downloads

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestLowDiskPausedJobResumesOnItsOwnWhenSpaceReturns(t *testing.T) {
	old := diskBrakeRecheckEvery
	diskBrakeRecheckEvery = 50 * time.Millisecond
	defer func() { diskBrakeRecheckEvery = old }()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	stagingDir := filepath.Join(dir, "staging")
	_ = os.MkdirAll(stagingDir, 0o755)

	payload := []byte(strings.Repeat("BRAKE-AUTO-RESUME", 40))
	art := testYEncPart("Auto.2026.1080p.mkv", int64(len(payload)), 1, 1, 1, int64(len(payload)), payload)
	nntpURL, stopNNTP := startTestNNTP(t, "u", "p", map[string][]byte{"auto1@vibarr.test": art})
	defer stopNNTP()
	nzbXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="u@t" date="1700000000" subject='Auto 2026 "Auto.2026.1080p.mkv" yEnc (1/1)'>
    <segments><segment bytes="%d" number="1">auto1@vibarr.test</segment></segments>
  </file>
</nzb>`, len(payload))
	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(nzbXML)) }))
	defer nzbSrv.Close()

	ctx := context.Background()
	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(stagingDir)
	svc.SetNativeAllowLoopbackForTest(true)
	var freeBytes atomic.Uint64
	freeBytes.Store(2 << 30)
	svc.native.SetFreeBytesForTest(func(string) (uint64, error) { return freeBytes.Load(), nil })

	if _, err := svc.AddClient(ctx, AddClientInput{Name: "BuiltIn", Kind: ClientKindVibarrUsenet, BaseURL: nntpURL, Username: "u", Secret: "p"}); err != nil {
		t.Fatal(err)
	}
	_, disp, err := svc.Grab(ctx, GrabInput{ReleaseTitle: "Auto.2026.1080p.WEB-DL", Link: nzbSrv.URL + "/a.nzb", Protocol: "usenet"})
	if err != nil {
		t.Fatal(err)
	}

	var status string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if q, _ := svc.PollLiveQueues(ctx); len(q) == 1 && q[0].Paused && strings.Contains(q[0].Status, "Low-Disk Safety Brake") {
			status = q[0].Status
			break
		}
	}
	if status == "" {
		t.Fatal("job was not paused by the Low-Disk Safety Brake")
	}
	if !strings.Contains(status, "Free up space") || !strings.Contains(status, "on its own") {
		t.Fatalf("the brake message must say what to do, got %q", status)
	}

	// Space comes back: the job resumes without anyone pressing Resume.
	freeBytes.Store(50 << 30)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		comp, _ := svc.PollCompleted(ctx)
		for _, c := range comp {
			if c.ExternalID == disp.ExternalID && !c.Failed {
				return
			}
		}
	}
	q, _ := svc.PollLiveQueues(ctx)
	t.Fatalf("the brake-paused job did not resume after space returned: %+v", q)
}
