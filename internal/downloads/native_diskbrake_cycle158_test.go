package downloads

import (
	"bytes"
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

func TestCycle158NativeUsenetLowDiskSafetyBrakePausesAndResumes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	stagingDir := filepath.Join(dir, "staging")
	_ = os.MkdirAll(stagingDir, 0o755)

	payload := bytes.Repeat([]byte("LOW-DISK-BRAKE-TEST"), 32)
	art := testYEncPart("Brake.2026.1080p.mkv", int64(len(payload)), 1, 1, 1, int64(len(payload)), payload)
	nntpURL, stopNNTP := startTestNNTP(t, "u", "p", map[string][]byte{"brake1@vibarr.test": art})
	defer stopNNTP()

	nzbXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="u@t" date="1700000000" subject='Brake 2026 "Brake.2026.1080p.mkv" yEnc (1/1)'>
    <segments><segment bytes="%d" number="1">brake1@vibarr.test</segment></segments>
  </file>
</nzb>`, len(payload))
	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(nzbXML))
	}))
	defer nzbSrv.Close()

	ctx := context.Background()
	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(stagingDir)
	svc.SetNativeAllowLoopbackForTest(true)

	// Start with only 2 GB free (< default 10 GB Low-Disk Safety Brake floor).
	var freeBytes atomic.Uint64
	freeBytes.Store(2 << 30)
	svc.native.SetFreeBytesForTest(func(string) (uint64, error) {
		return freeBytes.Load(), nil
	})

	cl, err := svc.AddClient(ctx, AddClientInput{
		Name: "BuiltIn", Kind: ClientKindVibarrUsenet, BaseURL: nntpURL, Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}

	_, disp, err := svc.Grab(ctx, GrabInput{
		ReleaseTitle: "Brake.2026.1080p.WEB-DL",
		Link:         nzbSrv.URL + "/brake.nzb",
		Protocol:     "usenet",
	})
	if err != nil {
		t.Fatalf("Grab: %v", err)
	}

	// Job must pause cleanly with a Low-Disk Safety Brake message instead of failing or downloading.
	deadline := time.Now().Add(3 * time.Second)
	var pausedItem *LiveQueueItem
	for time.Now().Before(deadline) {
		q, _ := svc.PollLiveQueues(ctx)
		if len(q) == 1 && q[0].Paused && strings.Contains(q[0].Status, "Low-Disk Safety Brake") {
			pausedItem = &q[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pausedItem == nil {
		q, _ := svc.PollLiveQueues(ctx)
		comp, _ := svc.PollCompleted(ctx)
		t.Fatalf("expected job paused by Low-Disk Safety Brake, got queue=%+v completed=%+v", q, comp)
	}

	// Free up disk space (50 GB free) and resume -> completes cleanly!
	freeBytes.Store(50 << 30)
	if _, err := svc.ControlItem(ctx, ControlItemInput{
		ClientID: cl.ID, ExternalID: disp.ExternalID, Action: "resume",
	}); err != nil {
		t.Fatalf("resume failed: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	var done *CompletedDownload
	for time.Now().Before(deadline) {
		comp, _ := svc.PollCompleted(ctx)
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
		t.Fatalf("expected resumed job to complete cleanly after freeing disk space, got %+v", done)
	}
}
