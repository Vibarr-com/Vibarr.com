package downloads

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCycle159QueueGuardSupportsNativeUsenetAndProtectsDiskAndProviderErrors(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm)
	defer svc.Close()

	cl, err := svc.AddClient(ctx, AddClientInput{
		Name:     "Vibarr Built-In",
		Kind:     ClientKindVibarrUsenet,
		BaseURL:  "nntps://news.example.com:563?conns=8",
		Username: "user",
		Secret:   "pass",
		Category: "vibarr",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}

	_, err = svc.SaveSwaparrConfig(ctx, SwaparrConfig{
		Enabled:             true,
		DryRun:              false,
		MaxStrikes:          1,
		MaxDownloadMin:      60,
		MinSpeedKBps:        500,
		IgnoreUsenetQueued:  true,
		RemoveFailedImports: true,
		RemoveFromClient:    false,
		BlocklistOnRemove:   true,
	})
	if err != nil {
		t.Fatalf("SaveSwaparrConfig: %v", err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, row := range []struct {
		extID string
		title string
	}{
		{"vibarr_nzb_queued", "Queued.Movie.2026.2160p"},
		{"vibarr_nzb_lowdisk", "LowDisk.Movie.2026.2160p"},
		{"vibarr_nzb_badauth", "AuthFail.Movie.2026.2160p"},
		{"vibarr_nzb_connlim", "ConnLimit.Movie.2026.2160p"},
		{"vibarr_nzb_encrypted", "Encrypted.Release.2026.1080p"},
	} {
		_, err := dbm.Main.ExecContext(ctx,
			`INSERT INTO downloads (client_id, external_id, release_title, protocol, state, created_at, updated_at)
			 VALUES (?, ?, ?, 'usenet', 'downloading', ?, ?)`,
			cl.ID, row.extID, row.title, now, now,
		)
		if err != nil {
			t.Fatalf("insert download %s: %v", row.extID, err)
		}
	}

	// 1) IgnoreUsenetQueued must respect ClientKindVibarrUsenet at 0% / 0 KB/s,
	//    AND Low-Disk Safety Brake stall reason must never be struck or blocklisted!
	live := []LiveQueueItem{
		{
			ClientID:    cl.ID,
			ClientName:  cl.Name,
			Kind:        ClientKindVibarrUsenet,
			Protocol:    "usenet",
			ExternalID:  "vibarr_nzb_queued",
			Title:       "Queued.Movie.2026.2160p",
			Category:    "vibarr",
			State:       "downloading",
			ProgressPct: 0,
			RemainingMB: 1200,
			SpeedKBps:   0,
			AddedAt:     time.Now().Add(-30 * time.Minute).Unix(),
		},
		{
			ClientID:    cl.ID,
			ClientName:  cl.Name,
			Kind:        ClientKindVibarrUsenet,
			Protocol:    "usenet",
			ExternalID:  "vibarr_nzb_lowdisk",
			Title:       "LowDisk.Movie.2026.2160p",
			Category:    "vibarr",
			State:       "paused",
			Paused:      true,
			Stalled:     true,
			StallReason: "Paused by Low-Disk Safety Brake: Staging has 2.0 GB free (floor 10 GB)",
			ProgressPct: 42.0,
		},
	}
	rep := svc.evaluateStalledWithLimits(ctx, live, nil, nil)
	if rep.Stalled != 0 || rep.Swapped != 0 {
		t.Fatalf("expected 0 stalled/swapped for queued + low-disk native Usenet items, got stalled=%d swapped=%d", rep.Stalled, rep.Swapped)
	}

	// 2) EvaluateFailedImports must NOT blocklist Low-Disk / AuthFailed / TooManyConns,
	//    but MUST catch and blocklist a genuinely broken/encrypted archive!
	completed := []CompletedDownload{
		{
			ClientID:   cl.ID,
			ClientName: cl.Name,
			Kind:       ClientKindVibarrUsenet,
			ExternalID: "vibarr_nzb_lowdisk",
			Name:       "LowDisk.Movie.2026.2160p",
			Failed:     true,
			FailReason: "disk write error in Staging: no space left",
		},
		{
			ClientID:   cl.ID,
			ClientName: cl.Name,
			Kind:       ClientKindVibarrUsenet,
			ExternalID: "vibarr_nzb_badauth",
			Name:       "AuthFail.Movie.2026.2160p",
			Failed:     true,
			FailReason: "Usenet authentication failed (481 Invalid credentials)",
		},
		{
			ClientID:   cl.ID,
			ClientName: cl.Name,
			Kind:       ClientKindVibarrUsenet,
			ExternalID: "vibarr_nzb_connlim",
			Name:       "ConnLimit.Movie.2026.2160p",
			Failed:     true,
			FailReason: "Usenet server connection limit reached (502 Too many connections) — lower Max Simultaneous Connections",
		},
		{
			ClientID:   cl.ID,
			ClientName: cl.Name,
			Kind:       ClientKindVibarrUsenet,
			ExternalID: "vibarr_nzb_encrypted",
			Name:       "Encrypted.Release.2026.1080p",
			Failed:     true,
			FailReason: "archive extraction failed: encrypted password-protected RAR",
		},
	}
	_, _ = svc.EvaluateFailedImports(ctx, completed)

	var bl []string
	rows, err := dbm.Main.QueryContext(ctx, "SELECT release_title FROM release_blocklist")
	if err != nil {
		t.Fatalf("query blocklist: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err == nil {
			bl = append(bl, title)
		}
	}
	if len(bl) != 1 || bl[0] != "Encrypted.Release.2026.1080p" {
		t.Fatalf("expected ONLY Encrypted.Release.2026.1080p blocklisted, got %v", bl)
	}
}

func TestCycle159NativeUsenetFailsFastOnAuthErrorInsteadOfDMCA(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	stagingDir := filepath.Join(dir, "staging")
	_ = os.MkdirAll(stagingDir, 0o755)

	// Start mock NNTP server expecting user="realuser", pass="realpass"
	nntpURL, stopNNTP := startTestNNTP(t, "realuser", "realpass", map[string][]byte{})
	defer stopNNTP()

	nzbXML := `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="u@t" date="1700000000" subject='AuthTest "AuthTest.2026.mkv" yEnc (1/3)'>
    <segments>
      <segment bytes="100" number="1">seg1@vibarr.test</segment>
      <segment bytes="100" number="2">seg2@vibarr.test</segment>
      <segment bytes="100" number="3">seg3@vibarr.test</segment>
    </segments>
  </file>
</nzb>`
	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(nzbXML))
	}))
	defer nzbSrv.Close()

	ctx := context.Background()
	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(stagingDir)
	svc.SetNativeAllowLoopbackForTest(true)
	svc.native.SetFreeBytesForTest(func(string) (uint64, error) {
		return 100 << 30, nil
	})

	// Configure WRONG password so every pool returns ErrAuthFailed.
	if _, err := svc.AddClient(ctx, AddClientInput{
		Name: "BuiltIn", Kind: ClientKindVibarrUsenet, BaseURL: nntpURL, Username: "realuser", Secret: "WRONGPASS",
	}); err != nil {
		t.Fatalf("AddClient: %v", err)
	}

	_, disp, err := svc.Grab(ctx, GrabInput{
		ReleaseTitle: "AuthTest.2026.1080p.WEB-DL",
		Link:         nzbSrv.URL + "/authtest.nzb",
		Protocol:     "usenet",
	})
	if err != nil {
		t.Fatalf("Grab: %v", err)
	}

	// Wrong credentials are the user's to fix: the job must stop at once with a clear reason, stay
	// in the queue, and never be reported as a failed release.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		comp, _ := svc.PollCompleted(ctx)
		for _, c := range comp {
			if c.ExternalID == disp.ExternalID {
				t.Fatalf("bad NNTP credentials must not fail the release, got %+v", c)
			}
		}
		for _, it := range svc.native.PollQueue(0) {
			if it.ExternalID != disp.ExternalID || it.State != "paused" {
				continue
			}
			if !strings.Contains(strings.ToLower(it.Status), "username or password") {
				t.Fatalf("expected a clear sign-in reason, got %q", it.Status)
			}
			if strings.Contains(it.Status, "WRONGPASS") {
				t.Fatalf("pause reason leaked password: %q", it.Status)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s to pause on bad credentials", disp.ExternalID)
}
