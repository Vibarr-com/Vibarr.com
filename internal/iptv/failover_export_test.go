package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogicalChannelMultiSourceFailoverAndCleanedExports(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	// Primary upstream fails 503; backup upstream serves valid HLS.
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:6,\nseg1.ts\n"))
	}))
	defer backupSrv.Close()

	m3u := "#EXTM3U\n" +
		`#EXTINF:-1 tvg-id="espn.us" group-title="Sports",ESPN Primary` + "\n" +
		primarySrv.URL + "/live/secret_provider_pass/espn.m3u8\n" +
		`#EXTINF:-1 tvg-id="espn.us" group-title="Sports",ESPN Backup` + "\n" +
		backupSrv.URL + "/backup/secret_backup_key/espn.m3u8\n"

	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name:    "Test Lineup",
		Content: m3u,
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}

	// 1. Auto-suggest detects the two ESPN sources sharing tvg-id="espn.us".
	sugs, err := svc.SuggestFailoverGroups(ctx)
	if err != nil || len(sugs) != 1 || len(sugs[0].Sources) != 2 {
		t.Fatalf("expected 1 failover suggestion with 2 sources, got %+v err=%v", sugs, err)
	}

	// 2. Create a logical failover channel linking Primary -> Backup.
	lc, err := svc.CreateLogicalChannel(ctx, CreateLogicalInput{
		Name:          "ESPN HD",
		ChannelNumber: 101,
		GroupTitle:    "Sports",
		TvgID:         "espn.us",
		SourceIDs:     []int64{sugs[0].Sources[0].ChannelID, sugs[0].Sources[1].ChannelID},
	})
	if err != nil {
		t.Fatalf("CreateLogicalChannel: %v", err)
	}

	// 3. ResolveLogicalStreamTarget fails over cleanly to Backup and cools down Primary!
	target, err := svc.ResolveLogicalStreamTarget(ctx, lc.ID, false)
	if err != nil {
		t.Fatalf("ResolveLogicalStreamTarget failover failed: %v", err)
	}
	if !strings.HasPrefix(target.URL, backupSrv.URL) {
		t.Fatalf("expected failover to backupSrv %s, got %s", backupSrv.URL, target.URL)
	}
	refreshed, err := svc.GetLogicalChannel(ctx, lc.ID)
	if err != nil || refreshed.Sources[0].CooldownUntil == "" {
		t.Fatalf("expected failed primary source to have cooldown_until set, got %+v err=%v", refreshed, err)
	}

	// 4. Create revocable export token & verify cleaned M3U never leaks upstream provider URLs/secrets.
	tok, err := svc.CreateExportToken(ctx, "Living Room Apple TV")
	if err != nil {
		t.Fatalf("CreateExportToken: %v", err)
	}
	if _, err := svc.VerifyExportToken(ctx, tok.RawToken); err != nil {
		t.Fatalf("VerifyExportToken: %v", err)
	}
	exportedM3U, err := svc.ExportCleanedM3U(ctx, "https://tv.example.com", tok.RawToken)
	if err != nil {
		t.Fatalf("ExportCleanedM3U: %v", err)
	}
	if strings.Contains(exportedM3U, "secret_provider_pass") || strings.Contains(exportedM3U, "secret_backup_key") {
		t.Fatalf("cleaned M3U MUST NEVER leak upstream provider URLs or credentials: %s", exportedM3U)
	}
	if !strings.Contains(exportedM3U, "https://tv.example.com/api/v1/iptv/export/stream/logical/") {
		t.Fatalf("cleaned M3U missing Vibarr logical proxy URL: %s", exportedM3U)
	}

	// 5. XMLTV export produces valid XML with the logical channel.
	xmlBytes, err := svc.ExportCleanedXMLTV(ctx)
	if err != nil {
		t.Fatalf("ExportCleanedXMLTV: %v", err)
	}
	if !strings.Contains(string(xmlBytes), `<channel id="espn.us">`) {
		t.Fatalf("cleaned XMLTV missing channel entry: %s", string(xmlBytes))
	}

	// 6. Revoking token immediately rejects VerifyExportToken.
	if err := svc.RevokeExportToken(ctx, tok.Token.ID); err != nil {
		t.Fatalf("RevokeExportToken: %v", err)
	}
	if _, err := svc.VerifyExportToken(ctx, tok.RawToken); err == nil {
		t.Fatalf("revoked export token must fail verification")
	}
}
