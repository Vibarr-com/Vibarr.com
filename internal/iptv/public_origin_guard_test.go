package iptv

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestPlaylistIsPublicDecryptsWithMatchingAADAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, dir)
	ctx := context.Background()

	pubPL, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "Public Provider",
		URL:  "https://1.1.1.1/playlist.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist public: %v", err)
	}
	if !svc.playlistIsPublic(ctx, pubPL.ID) {
		t.Fatalf("expected URL-backed public playlist %d to be classified as public", pubPL.ID)
	}
	// Once latched as public, even if the origin later resolves to a private address
	// (DNS rebinding), playlistIsPublic must remain true.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE iptv_playlists SET url = ? WHERE id = ?", dbm.EncryptSecret("iptv.source_url", "http://192.168.1.50/lineup.m3u"), pubPL.ID); err != nil {
		t.Fatalf("simulate rebind: %v", err)
	}
	if !svc.playlistIsPublic(ctx, pubPL.ID) {
		t.Fatalf("expected latched public playlist %d to stay public after DNS rebinding", pubPL.ID)
	}

	lanPL, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "LAN Tuner",
		URL:  "http://192.168.1.50/lineup.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist lan: %v", err)
	}
	if svc.playlistIsPublic(ctx, lanPL.ID) {
		t.Fatalf("expected LAN playlist %d to be classified as private", lanPL.ID)
	}

	// Corrupt stored ciphertext to verify fail-closed classification for unreadable URL playlists.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE iptv_playlists SET url = ? WHERE id = ?", "enc:v1:corrupted", lanPL.ID); err != nil {
		t.Fatalf("corrupt url: %v", err)
	}
	if !svc.playlistIsPublic(ctx, lanPL.ID) {
		t.Fatalf("expected unreadable URL playlist %d to fail closed as public", lanPL.ID)
	}
}

func TestPlaylistIsPublicDoesNotLatchOnCancelledOrFailedDNS(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, dir)
	ctx := context.Background()

	// Stub DNS to fail immediately so the test does not wait on real network DNS.
	origLookup := streamLookupNetIP
	streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		return nil, errors.New("dns temporary failure")
	}
	t.Cleanup(func() { streamLookupNetIP = origLookup })

	// Seed a hostname-backed LAN playlist while DNS is unavailable: CreatePlaylist must NOT
	// permanently latch is_public = 1 on lookup failure.
	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "LAN Hostname Tuner",
		URL:  "http://hdhomerun.local/lineup.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}

	// On a live call with DNS failing, playlistIsPublic fails closed for that call (returns true)
	// but must NOT persist is_public = 1 in SQLite.
	if !svc.playlistIsPublic(ctx, pl.ID) {
		t.Fatalf("expected failed DNS lookup to fail closed for the current call")
	}
	var isPublic int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT is_public FROM iptv_playlists WHERE id = ?", pl.ID).Scan(&isPublic); err != nil {
		t.Fatalf("query is_public: %v", err)
	}
	if isPublic != 0 {
		t.Fatalf("failed DNS lookup must not permanently latch is_public=1, got %d", isPublic)
	}
	if !hostIsPrivateOrUnresolved(ctx, "slow.example.invalid") {
		t.Fatalf("expected hostIsPrivateOrUnresolved to fail closed on failed DNS")
	}
}

func TestSegmentTokenBindsKindSourceAndLogicalStreamPath(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, dir)
	logicalTarget := StreamTarget{
		ID:              7,
		SourceChannelID: 42,
		URL:             "https://1.1.1.1/live/index.m3u8",
		PublicOrigin:    true,
		Logical:         true,
	}
	rawTarget := StreamTarget{
		ID:              7,
		SourceChannelID: 7,
		URL:             "http://192.168.1.50/live/index.m3u8",
		PublicOrigin:    false,
		Logical:         false,
	}

	tok := svc.sealSegmentForTarget(logicalTarget, "https://1.1.1.1/live/seg01.ts")
	if _, err := svc.openSegmentForTarget(rawTarget, tok); err == nil {
		t.Fatal("expected logical channel segment token to be rejected on raw channel with same numeric ID")
	}

	opened, err := svc.openSegmentForTarget(logicalTarget, tok)
	if err != nil {
		t.Fatalf("openSegmentForTarget logical: %v", err)
	}
	if opened.sourceChannelID != 42 || !opened.publicOrigin {
		t.Fatalf("expected sourceChannelID=42 publicOrigin=true, got %+v", opened)
	}

	base, _ := url.Parse("https://1.1.1.1/live/index.m3u8")
	body := []byte("#EXTM3U\n#EXTINF:6.0,\nseg01.ts\n")

	logicalReq := httptest.NewRequest(http.MethodGet, "/api/v1/player/iptv/logical/7/stream", nil)
	logicalOut := string(svc.rewriteHLSForTarget(body, base, logicalTarget, logicalReq))
	if !strings.Contains(logicalOut, "\nstream?seg=") {
		t.Fatalf("expected logical web route to emit relative stream?seg=..., got:\n%s", logicalOut)
	}

	rawReq := httptest.NewRequest(http.MethodGet, "/api/v1/player/iptv/stream/7", nil)
	rawOut := string(svc.rewriteHLSForTarget(body, base, rawTarget, rawReq))
	if !strings.Contains(rawOut, "\n7?seg=") {
		t.Fatalf("expected raw route to emit relative 7?seg=..., got:\n%s", rawOut)
	}
}

func TestUpdateSourceRejectsPartiallyEditedMaskedURL(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, dir)
	ctx := context.Background()

	origURL := "https://1.1.1.1/get.php?username=alice&password=supersecret&type=m3u"
	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "Provider",
		URL:  origURL,
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}

	masked := RedactURL(origURL)
	editedMasked := strings.ReplaceAll(masked, "type=m3u", "type=m3u_plus")
	if !strings.Contains(editedMasked, maskToken) {
		t.Fatalf("expected masked URL to contain mask token, got %q", masked)
	}
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: &editedMasked}); err == nil {
		t.Fatal("expected UpdatePlaylist to reject URL containing masked placeholder")
	}

	// Also reject percent-encoded bullet placeholder.
	encMasked := "https://1.1.1.1/get.php?username=alice&password=%E2%80%A2%E2%80%A2&type=m3u_plus"
	if _, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: &encMasked}); err == nil {
		t.Fatal("expected UpdatePlaylist to reject URL containing percent-encoded mask bullets")
	}
}

func TestParseXMLTVEnforcesProgramCountCap(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	start := now.Format("20060102150405 +0000")
	stop := now.Add(time.Hour).Format("20060102150405 +0000")
	var b strings.Builder
	b.WriteString(`<tv><channel id="ch1"><display-name>News</display-name></channel>`)
	for i := 0; i < 6; i++ {
		b.WriteString(`<programme start="` + start + `" stop="` + stop + `" channel="ch1"><title>Show</title></programme>`)
	}
	b.WriteString(`</tv>`)

	_, err := parseXMLTVCappedWithMaxPrograms(strings.NewReader(b.String()), now, MaxEPGBytes, 5)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge when programme count exceeds cap, got %v", err)
	}
}

func TestSyncPlaylistKeepsChannelsOnTransientDNSFailureAndRetries(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	m3u := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-id=\"ch1\",Channel One\n" +
		"https://cdn-a.example/live/1.m3u8\n" +
		"#EXTINF:-1 tvg-id=\"ch2\",Channel Two\n" +
		"https://cdn-b.example/live/2.m3u8\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-mpegurl")
		_, _ = w.Write([]byte(m3u))
	}))
	defer srv.Close()

	failB := false
	origLookup := streamLookupNetIP
	streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		switch strings.ToLower(host) {
		case "cdn-a.example":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "cdn-b.example":
			if failB {
				return nil, errors.New("temporary dns failure")
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.35")}, nil
		default:
			return origLookup(ctx, network, host)
		}
	}
	t.Cleanup(func() {
		streamLookupNetIP = origLookup
		hostPrivacy.Lock()
		clear(hostPrivacy.m)
		hostPrivacy.Unlock()
	})
	hostPrivacy.Lock()
	clear(hostPrivacy.m)
	hostPrivacy.Unlock()

	svc := NewService(dbm, dir)
	ctx := context.Background()
	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "Public CDN List",
		URL:  srv.URL + "/list.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	// Mark playlist as public (simulating a public-origin playlist) while keeping srv reachable.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE iptv_playlists SET is_public = 1 WHERE id = ?", pl.ID); err != nil {
		t.Fatal(err)
	}

	// First sync: both CDN hosts resolve to public IPs -> 2 channels saved.
	res1, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("first SyncPlaylist: %v", err)
	}
	if res1.Count != 2 {
		t.Fatalf("first sync count = %d, want 2", res1.Count)
	}

	// Second sync (after clearing prior fingerprint): cdn-b.example has a transient DNS outage ->
	// Channel Two must NOT be deleted, and the playlist fingerprint must NOT be cached so the
	// next sync retries automatically.
	failB = true
	hostPrivacy.Lock()
	clear(hostPrivacy.m)
	hostPrivacy.Unlock()
	svc.attemptMu.Lock()
	clear(svc.fingerprints)
	svc.attemptMu.Unlock()
	res2, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("second SyncPlaylist: %v", err)
	}
	if res2.Count != 2 || res2.Removed != 0 {
		t.Fatalf("transient DNS failure altered lineup: count=%d removed=%d, want count=2 removed=0", res2.Count, res2.Removed)
	}
	var chCount int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_channels WHERE playlist_id = ?", pl.ID).Scan(&chCount); err != nil {
		t.Fatal(err)
	}
	if chCount != 2 {
		t.Fatalf("expected 2 saved channels preserved during transient DNS failure, got %d", chCount)
	}
	// Third sync (non-forced): DNS recovers and because fingerprint was not cached on partial
	// resolution, it must NOT short-circuit as unchanged.
	failB = false
	res3, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("third SyncPlaylist: %v", err)
	}
	if res3.Unchanged {
		t.Fatalf("expected non-forced sync after transient DNS failure to retry instead of returning Unchanged")
	}

	// Permanent NXDOMAIN (host does not exist) must prune the dead channel normally.
	streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		switch strings.ToLower(host) {
		case "cdn-a.example":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "cdn-b.example":
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		default:
			return origLookup(ctx, network, host)
		}
	}
	hostPrivacy.Lock()
	clear(hostPrivacy.m)
	hostPrivacy.Unlock()
	svc.attemptMu.Lock()
	clear(svc.fingerprints)
	svc.attemptMu.Unlock()
	res4, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("fourth SyncPlaylist (NXDOMAIN): %v", err)
	}
	if res4.Count != 1 || res4.Removed != 1 {
		t.Fatalf("NXDOMAIN should remove dead channel: count=%d removed=%d, want count=1 removed=1", res4.Count, res4.Removed)
	}

	// Within the 6h NXDOMAIN fingerprint TTL, an immediate sync of identical bytes should
	// return Unchanged instead of rewriting the whole lineup on every refresh.
	res4b, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("repeat SyncPlaylist (within NXDOMAIN TTL): %v", err)
	}
	if !res4b.Unchanged {
		t.Fatalf("expected immediate repeat sync after NXDOMAIN to return Unchanged within 6h TTL")
	}

	// Once the 6h TTL expires and the host resolves again (with identical playlist bytes),
	// the next non-forced sync must re-check DNS and restore Channel Two.
	future := time.Now().UTC().Add(7 * time.Hour)
	svc.Now = func() time.Time { return future }
	streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		switch strings.ToLower(host) {
		case "cdn-a.example":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "cdn-b.example":
			return []netip.Addr{netip.MustParseAddr("93.184.216.35")}, nil
		default:
			return origLookup(ctx, network, host)
		}
	}
	hostPrivacy.Lock()
	clear(hostPrivacy.m)
	hostPrivacy.Unlock()
	res5, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("fifth SyncPlaylist (after NXDOMAIN recovery): %v", err)
	}
	if res5.Unchanged || res5.Count != 2 {
		t.Fatalf("expected non-forced sync after NXDOMAIN TTL expiry to restore channel, got unchanged=%v count=%d", res5.Unchanged, res5.Count)
	}
}

func TestSyncPlaylistBudgetSkippedUsesFingerprintTTL(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	// Build a playlist with maxSyncPublicHostLookups + 2 distinct hosts so the final
	// hosts hit the per-sync DNS lookup budget (hostUnresolvedBudget).
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	totalHosts := maxSyncPublicHostLookups + 2
	for i := 0; i < totalHosts; i++ {
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"ch%d\",Channel %d\nhttps://h%d.cdn.example/live.m3u8\n", i, i, i)
	}
	m3u := b.String()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-mpegurl")
		_, _ = w.Write([]byte(m3u))
	}))
	defer srv.Close()

	origLookup := streamLookupNetIP
	streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		if strings.HasSuffix(strings.ToLower(host), ".cdn.example") {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return origLookup(ctx, network, host)
	}
	t.Cleanup(func() {
		streamLookupNetIP = origLookup
		hostPrivacy.Lock()
		clear(hostPrivacy.m)
		hostPrivacy.Unlock()
	})
	hostPrivacy.Lock()
	clear(hostPrivacy.m)
	hostPrivacy.Unlock()

	svc := NewService(dbm, dir)
	ctx := context.Background()
	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "Large Public List",
		URL:  srv.URL + "/large.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE iptv_playlists SET is_public = 1 WHERE id = ?", pl.ID); err != nil {
		t.Fatal(err)
	}

	res1, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("first SyncPlaylist: %v", err)
	}
	if res1.Count != maxSyncPublicHostLookups || res1.Skipped != 2 {
		t.Fatalf("first sync got count=%d skipped=%d, want count=%d skipped=2", res1.Count, res1.Skipped, maxSyncPublicHostLookups)
	}

	// Within the 6h TTL, an immediate repeat sync returns Unchanged.
	res2, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("repeat SyncPlaylist: %v", err)
	}
	if !res2.Unchanged {
		t.Fatalf("expected immediate repeat sync after budget skip to return Unchanged within 6h TTL")
	}

	// After 6h TTL expires, the next non-forced sync must re-run instead of staying stuck forever.
	future := time.Now().UTC().Add(7 * time.Hour)
	svc.Now = func() time.Time { return future }
	res3, err := svc.SyncPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("post-TTL SyncPlaylist: %v", err)
	}
	if res3.Unchanged {
		t.Fatalf("expected sync after 6h TTL expiry to re-check budget-skipped hosts")
	}
}
