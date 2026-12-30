package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func openRoutingDB(t *testing.T, dir string) *db.Manager {
	t.Helper()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func saveGeneralSetting(t *testing.T, dbm *db.Manager, key, value string) {
	t.Helper()
	err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, e := tx.Exec(
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, 'now') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json",
			key, fmt.Sprintf("%q", value))
		return e
	})
	if err != nil {
		t.Fatalf("save setting %s: %v", key, err)
	}
}

func mustAddClient(t *testing.T, svc *Service, name, kind, baseURL string) ClientConfig {
	t.Helper()
	c, err := svc.AddClient(context.Background(), AddClientInput{Name: name, Kind: kind, BaseURL: baseURL, Secret: "test-key-" + name})
	if err != nil {
		t.Fatalf("AddClient %s: %v", name, err)
	}
	return c
}

// mustAddProvider adds a built-in Usenet provider. No test here connects to it.
func mustAddProvider(t *testing.T, svc *Service, name string) ClientConfig {
	t.Helper()
	return mustAddClient(t, svc, name, ClientKindVibarrUsenet, "nntps://"+strings.ToLower(name)+".invalid:563")
}

// newRoutingService returns a Service whose built-in Usenet engine queues downloads without
// starting its worker, so grabs are routed and recorded but nothing is fetched.
func newRoutingService(t *testing.T, dbm *db.Manager) *Service {
	t.Helper()
	svc := NewService(dbm)
	svc.SetNativeStagingDir(t.TempDir())
	svc.native.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 40, nil })
	svc.native.mu.Lock()
	svc.native.running = true
	svc.native.mu.Unlock()
	t.Cleanup(svc.Close)
	return svc
}

func intPtr(v int) *int { return &v }

func routedNames(t *testing.T, svc *Service, protocol string) []string {
	t.Helper()
	clients, err := svc.enabledForProtocol(context.Background(), protocol)
	if err != nil {
		t.Fatalf("enabledForProtocol: %v", err)
	}
	names := make([]string, len(clients))
	for i, c := range clients {
		names[i] = c.Name
	}
	return names
}

const sampleNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="sample.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">sample@example.invalid</segment></segments></file></nzb>`

var (
	sampleIndexerOnce sync.Once
	sampleIndexerURL  string
)

// sampleIndexer serves a small valid release file for every request.
func sampleIndexer() string {
	sampleIndexerOnce.Do(func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-nzb")
			_, _ = io.WriteString(w, sampleNZB)
		}))
		sampleIndexerURL = srv.URL
	})
	return sampleIndexerURL
}

func grabUsenet(svc *Service, n int) (DownloadItem, Dispatch, error) {
	return svc.Grab(context.Background(), GrabInput{
		ReleaseTitle: fmt.Sprintf("Routing.Sample.%04d.1080p.WEB", n),
		Link:         fmt.Sprintf("%s/get?id=%d", sampleIndexer(), n),
		Protocol:     "usenet",
		SizeBytes:    2 << 30,
	})
}

func TestRotationOverThousandDownloadsStaysWithinOneOfEachShare(t *testing.T) {
	for _, weights := range [][]int{{3, 1}, {1, 1}, {5, 3, 2}, {7, 2, 1}, {100, 1}, {1}} {
		members := make([]rotationMember, len(weights))
		total := 0
		for i, w := range weights {
			members[i] = rotationMember{ID: int64(i + 1), Weight: w}
			total += w
		}
		counts := make([]int, len(weights))
		for n := 1; n <= 1000; n++ {
			pick, delta := rotationStep(members)
			counts[pick]++
			for i := range members {
				members[i].Credit += delta[i]
			}
			for i, w := range weights {
				exact := float64(n) * float64(w) / float64(total)
				if diff := float64(counts[i]) - exact; diff > 1 || diff < -1 {
					t.Fatalf("weights %v after %d downloads: member %d has %d, exact share is %.2f", weights, n, i, counts[i], exact)
				}
			}
		}
	}
}

func TestRotationInterleavesInsteadOfServingBlocks(t *testing.T) {
	members := []rotationMember{{ID: 1, Weight: 3}, {ID: 2, Weight: 1}}
	var order []int64
	for n := 0; n < 8; n++ {
		pick, delta := rotationStep(members)
		order = append(order, members[pick].ID)
		for i := range members {
			members[i].Credit += delta[i]
		}
	}
	if got := fmt.Sprint(order); got != "[1 1 2 1 1 1 2 1]" {
		t.Fatalf("turn order = %s", got)
	}
}

func TestRatioSharesOverThousandDownloadsAreExactAndSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	dbm := openRoutingDB(t, dir)
	svc := NewService(dbm)
	ctx := context.Background()
	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{a.ID, b.ID}}}); err != nil {
		t.Fatalf("SetClientOrder: %v", err)
	}
	if _, err := svc.PatchClient(ctx, a.ID, PatchClientInput{Weight: intPtr(3)}); err != nil {
		t.Fatalf("PatchClient: %v", err)
	}
	counts := map[int64]int{}
	ids := []int64{a.ID, b.ID}
	for n := 0; n < 499; n++ {
		id, _, err := svc.reserveTurn(ctx, ids)
		if err != nil {
			t.Fatalf("reserveTurn: %v", err)
		}
		counts[id]++
	}
	svc.Close()
	if err := dbm.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	dbm2 := openRoutingDB(t, dir)
	svc2 := NewService(dbm2)
	defer svc2.Close()
	for n := 499; n < 1000; n++ {
		id, _, err := svc2.reserveTurn(ctx, ids)
		if err != nil {
			t.Fatalf("reserveTurn after restart: %v", err)
		}
		counts[id]++
	}
	if counts[a.ID] != 750 || counts[b.ID] != 250 {
		t.Fatalf("3:1 over 1000 downloads across a restart gave %d and %d, want 750 and 250", counts[a.ID], counts[b.ID])
	}
}

func TestConcurrentGrabsNeverShareOrLoseATurn(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := NewService(dbm)
	defer svc.Close()
	ctx := context.Background()
	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")
	c := mustAddProvider(t, svc, "Gamma")
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{a.ID, b.ID, c.ID}}}); err != nil {
		t.Fatalf("SetClientOrder: %v", err)
	}
	if _, err := svc.PatchClient(ctx, a.ID, PatchClientInput{Weight: intPtr(5)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PatchClient(ctx, b.ID, PatchClientInput{Weight: intPtr(3)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PatchClient(ctx, c.ID, PatchClientInput{Weight: intPtr(2)}); err != nil {
		t.Fatal(err)
	}
	ids := []int64{a.ID, b.ID, c.ID}
	var mu sync.Mutex
	counts := map[int64]int{}
	var wg sync.WaitGroup
	for w := 0; w < 20; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 50; n++ {
				id, charge, err := svc.reserveTurn(ctx, ids)
				if err != nil {
					t.Errorf("reserveTurn: %v", err)
					return
				}
				if n%10 == 9 {
					// A client that turns the download down hands its turn back and is replaced.
					svc.refundTurn(ctx, charge)
					id, _, err = svc.reserveTurn(ctx, ids)
					if err != nil {
						t.Errorf("reserveTurn: %v", err)
						return
					}
				}
				mu.Lock()
				counts[id]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if counts[a.ID] != 500 || counts[b.ID] != 300 || counts[c.ID] != 200 {
		t.Fatalf("5:3:2 over 1000 concurrent downloads gave %d, %d and %d", counts[a.ID], counts[b.ID], counts[c.ID])
	}
}

func countDispatches(t *testing.T, svc *Service, from, to int) map[int64]int {
	t.Helper()
	counts := map[int64]int{}
	for n := from; n < to; n++ {
		_, disp, err := grabUsenet(svc, n)
		if err != nil {
			t.Fatalf("grab %d: %v", n, err)
		}
		counts[disp.ClientID]++
	}
	return counts
}

func TestRatioGrabsReachProvidersInTheirSharesAndPriorityModeUsesOnlyTheFirst(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	ctx := context.Background()
	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")

	if got := countDispatches(t, svc, 0, 8); got[a.ID] != 8 {
		t.Fatalf("priority mode spread downloads %v, want all 8 on Alpha", got)
	}
	var writes int
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM download_clients WHERE route_credit <> 0").Scan(&writes)
	if writes != 0 {
		t.Fatalf("priority mode stored rotation state for %d clients", writes)
	}

	saveGeneralSetting(t, dbm, "usenet_routing_mode", "ratio")
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{a.ID, b.ID}}}); err != nil {
		t.Fatalf("SetClientOrder: %v", err)
	}
	if _, err := svc.PatchClient(ctx, a.ID, PatchClientInput{Weight: intPtr(3)}); err != nil {
		t.Fatal(err)
	}
	if got := countDispatches(t, svc, 100, 140); got[a.ID] != 30 || got[b.ID] != 10 {
		t.Fatalf("3:1 over 40 downloads gave %d and %d, want 30 and 10", got[a.ID], got[b.ID])
	}
	if n := len(svc.native.PollQueue(0)); n != 48 {
		t.Fatalf("built-in queue holds %d downloads, want 48", n)
	}
}

func TestProviderThatFailedDoesNotSkewTheRatioWhenItReturns(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return now })
	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")
	saveGeneralSetting(t, dbm, "usenet_routing_mode", "ratio")
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{a.ID, b.ID}}}); err != nil {
		t.Fatal(err)
	}

	if got := countDispatches(t, svc, 0, 10); got[a.ID] != 5 || got[b.ID] != 5 {
		t.Fatalf("1:1 gave %d and %d", got[a.ID], got[b.ID])
	}

	svc.noteClientFailure(clientCreds{ID: a.ID, Name: a.Name}, errors.New("dial tcp: connection refused"))
	if got := countDispatches(t, svc, 10, 30); got[b.ID] != 20 {
		t.Fatalf("while Alpha cools off, 20 downloads went %v, want all on Beta", got)
	}

	now = now.Add(2 * clientCoolOff)
	if got := countDispatches(t, svc, 30, 50); got[a.ID] != 10 || got[b.ID] != 10 {
		t.Fatalf("after Alpha returned, 20 downloads split %d and %d; a returning provider must not get a catch-up burst", got[a.ID], got[b.ID])
	}
}

func TestFailOverFollowsLevelsAndReportsEveryReason(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")
	c := mustAddProvider(t, svc, "Gamma")
	if err := svc.SetClientOrder(context.Background(), ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{c.ID}, {a.ID}, {b.ID}}}); err != nil {
		t.Fatal(err)
	}

	// A Staging folder that cannot be created makes every provider turn the download down.
	blocker := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	svc.SetNativeStagingDir(filepath.Join(blocker, "staging"))
	_, disp, err := grabUsenet(svc, 1)
	var pe *PushError
	if !errors.As(err, &pe) {
		t.Fatalf("expected a PushError, got %v", err)
	}
	if len(disp.Attempts) != 3 || disp.Attempts[0].ClientID != c.ID || disp.Attempts[1].ClientID != a.ID || disp.Attempts[2].ClientID != b.ID {
		t.Fatalf("attempts = %+v, want Gamma then Alpha then Beta", disp.Attempts)
	}
	msg := err.Error()
	for _, want := range []string{"None of the 3 download clients", "Gamma:", "Alpha:", "Beta:"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("failure sentence %q lacks %q", msg, want)
		}
	}
	if !strings.HasSuffix(msg, ").") || strings.Contains(msg, "\n") {
		t.Fatalf("failure report is not one sentence: %q", msg)
	}
	if strings.Contains(msg, "test-key-") {
		t.Fatalf("failure sentence leaks a provider password: %q", msg)
	}
	var rows int
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM downloads").Scan(&rows)
	if rows != 0 {
		t.Fatalf("downloads rows = %d, want none for a release nobody took", rows)
	}

	svc.SetNativeStagingDir(t.TempDir())
	if _, disp, err := grabUsenet(svc, 2); err != nil || disp.ClientID != c.ID {
		t.Fatalf("once Staging works again the first level takes the download, went to %q (err %v)", disp.ClientName, err)
	}
}

func TestUnusableReleaseIsNotOfferedToOtherProviders(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	mustAddProvider(t, svc, "Alpha")
	mustAddProvider(t, svc, "Beta")
	idx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Replace(sampleNZB, "sample.mkv (1/1)", "&quot;setup.exe&quot; yEnc (1/1)", 1))
	}))
	defer idx.Close()
	_, _, err := svc.Grab(context.Background(), GrabInput{ReleaseTitle: "Routing.Sample.Bad.1080p", Link: idx.URL + "/get", Protocol: "usenet"})
	var pe *PushError
	if !errors.As(err, &pe) || len(pe.Attempts) != 1 || pe.Attempts[0].ClientName != "Alpha" {
		t.Fatalf("expected one attempt on Alpha, got %v", err)
	}
	if _, disp, err := grabUsenet(svc, 2); err != nil || disp.ClientName != "Alpha" {
		t.Fatalf("a bad release must not put its provider on hold: next grab went to %q (err %v)", disp.ClientName, err)
	}
}

func TestAddFailuresAreSortedByWhoseFaultTheyAre(t *testing.T) {
	if got := classifyAddError(errors.New(`Post "http://client/api": context deadline exceeded`)); got != faultUnknownOutcome {
		t.Fatalf("a request that timed out after it was sent = %v, want unknown outcome", got)
	}
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("i/o timeout")}
	if got := classifyAddError(fmt.Errorf("Post: %w", dial)); got != faultClient {
		t.Fatalf("a connection that was never made = %v, want client fault", got)
	}
	for msg, want := range map[string]addFault{
		"dial tcp 127.0.0.1:9: connect: connection refused":                faultClient,
		"unable to create Staging folder /x: not a directory":              faultClient,
		"Vibarr Built-In Usenet rejected NZB: XML syntax":                  faultRelease,
		`Vibarr Built-In Usenet blocked dangerous file "a.exe" inside NZB`: faultRelease,
		"invalid torrent: missing info dictionary":                         faultRelease,
		"read tcp 127.0.0.1:1->127.0.0.1:2: connection reset":              faultUnknownOutcome,
	} {
		if got := classifyAddError(errors.New(msg)); got != want {
			t.Errorf("classifyAddError(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestBusyOrLimitedProviderIsPassedOverWhileAnotherIsReady(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	ctx := context.Background()
	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")

	// Pausing the built-in downloader or running low on disk holds every provider at once:
	// the download is still queued on the first one.
	svc.native.PauseAll(true)
	if _, disp, err := grabUsenet(svc, 1); err != nil || disp.ClientID != a.ID {
		t.Fatalf("built-in downloader paused: grab must still be queued on the first, went to %q (err %v)", disp.ClientName, err)
	}
	svc.native.PauseAll(false)
	svc.native.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil })
	if _, disp, err := grabUsenet(svc, 2); err != nil || disp.ClientID != a.ID {
		t.Fatalf("disk nearly full: grab must still be queued on the first, went to %q (err %v)", disp.ClientName, err)
	}
	svc.native.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 40, nil })

	if _, err := svc.PatchClient(ctx, a.ID, PatchClientInput{MaxActive: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	if _, disp, err := grabUsenet(svc, 3); err != nil || disp.ClientID != b.ID {
		t.Fatalf("first provider at its limit: grab went to %q (err %v)", disp.ClientName, err)
	}
	if _, err := svc.PatchClient(ctx, a.ID, PatchClientInput{MaxActive: intPtr(0), MaxSizeGB: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	_, disp, err := grabUsenet(svc, 4)
	if err != nil || disp.ClientID != b.ID {
		t.Fatalf("download larger than the first provider's limit went to %q (err %v)", disp.ClientName, err)
	}
	if len(disp.Attempts) != 2 || !strings.Contains(disp.Attempts[0].Detail, "larger than this client's 1 GB limit") {
		t.Fatalf("the skipped provider's reason is not recorded: %+v", disp.Attempts)
	}
}

func TestRoutingLevelsAfterUpgradeKeepProvidersAndIgnoreOldExternalRows(t *testing.T) {
	type client struct{ name, kind string }
	added := []client{
		{"Sab", "sabnzbd"}, {"Provider-1", ClientKindVibarrUsenet}, {"Qbit", "qbittorrent"},
		{"Nzbget", "nzbget"}, {"Provider-2", ClientKindVibarrUsenet}, {"Transmission", "transmission"},
	}
	for _, disableOwn := range []bool{false, true} {
		t.Run(fmt.Sprintf("providers_off=%t", disableOwn), func(t *testing.T) {
			dir := t.TempDir()
			dbm := openRoutingDB(t, dir)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
				for _, c := range added {
					url := "http://127.0.0.1:19805"
					if c.kind == ClientKindVibarrUsenet {
						url = "nntps://news.invalid:563"
					}
					enabled := 1
					if disableOwn && c.kind == ClientKindVibarrUsenet {
						enabled = 0
					}
					if _, e := tx.Exec("INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
						c.name, c.kind, url, enabled, now, now); e != nil {
						return e
					}
				}
				// Put the table back to its shape from before routing levels existed.
				for _, col := range []string{"priority", "weight", "provider_role", "route_credit", "max_active", "min_size_gb", "max_size_gb"} {
					if _, e := tx.Exec("ALTER TABLE download_clients DROP COLUMN " + col); e != nil {
						return e
					}
				}
				_, e := tx.Exec("DROP TABLE IF EXISTS schema_migrations")
				return e
			})
			if err != nil {
				t.Fatalf("prepare old database: %v", err)
			}
			saveGeneralSetting(t, dbm, "downloader_mode", "external")
			if err := dbm.Close(); err != nil {
				t.Fatal(err)
			}

			upgraded := openRoutingDB(t, dir)
			svc := NewService(upgraded)
			defer svc.Close()
			want := "[Provider-1 Provider-2]"
			if disableOwn {
				want = "[]"
			}
			if got := fmt.Sprint(routedNames(t, svc, "usenet")); got != want {
				t.Fatalf("usenet order after upgrade = %s, want %s", got, want)
			}
			if got := fmt.Sprint(routedNames(t, svc, "torrent")); got != "[]" {
				t.Fatalf("old external torrent clients are routed after upgrade: %s", got)
			}
			if mode := svc.RoutingMode(context.Background(), "usenet"); mode != RoutingModePriority {
				t.Fatalf("routing mode after upgrade = %s, want priority", mode)
			}
			list, err := svc.ListClients(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != len(added) {
				t.Fatalf("upgrade must keep every saved row, listed %d of %d", len(list), len(added))
			}
			var before, after string
			_ = upgraded.Main.QueryRow("SELECT group_concat(id || ':' || priority) FROM download_clients").Scan(&before)
			if err := svc.ensureClientPriorities(context.Background()); err != nil {
				t.Fatal(err)
			}
			_ = upgraded.Main.QueryRow("SELECT group_concat(id || ':' || priority) FROM download_clients").Scan(&after)
			if before != after {
				t.Fatalf("running the upgrade step twice changed the levels: %s -> %s", before, after)
			}
		})
	}
}

func TestNewProvidersJoinTheEndOfAHandSetOrder(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := NewService(dbm)
	defer svc.Close()
	ctx := context.Background()
	p1 := mustAddProvider(t, svc, "Provider-1")
	p2 := mustAddProvider(t, svc, "Provider-2")
	if got := fmt.Sprint(routedNames(t, svc, "usenet")); got != "[Provider-1 Provider-2]" {
		t.Fatalf("providers in the order they were added: %s", got)
	}
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{p2.ID}, {p1.ID}}}); err != nil {
		t.Fatal(err)
	}
	mustAddProvider(t, svc, "Provider-3")
	if got := fmt.Sprint(routedNames(t, svc, "usenet")); got != "[Provider-2 Provider-1 Provider-3]" {
		t.Fatalf("a new provider must not jump ahead of a hand-set order: %s", got)
	}
}

func TestBackupProvidersFillInAfterPrimariesAndAreNeverRoutedTo(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := NewService(dbm)
	defer svc.Close()
	ctx := context.Background()
	p1 := mustAddProvider(t, svc, "Main")
	p2 := mustAddProvider(t, svc, "Fill-B")
	p3 := mustAddProvider(t, svc, "Second")
	p4 := mustAddProvider(t, svc, "Fill-A")
	backup := ProviderRoleBackup
	for _, id := range []int64{p2.ID, p4.ID} {
		if _, err := svc.PatchClient(ctx, id, PatchClientInput{ProviderRole: &backup}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{p3.ID}, {p1.ID}, {p4.ID}, {p2.ID}}}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(routedNames(t, svc, "usenet")); got != "[Second Main]" {
		t.Fatalf("providers that can be handed a download: %s", got)
	}
	all, err := svc.listCreds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := func(list []clientCreds) string {
		out := make([]string, len(list))
		for i, c := range list {
			out[i] = c.Name
		}
		return fmt.Sprint(out)
	}
	if got := names(orderUsenetProviders(all, p1.ID)); got != "[Main Second Fill-A Fill-B]" {
		t.Fatalf("article order for a download routed to Main: %s", got)
	}
	if got := names(orderUsenetProviders(all, p3.ID)); got != "[Second Main Fill-A Fill-B]" {
		t.Fatalf("article order for a download routed to Second: %s", got)
	}
	off := false
	if _, err := svc.PatchClient(ctx, p4.ID, PatchClientInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	all, _ = svc.listCreds(ctx)
	if got := names(orderUsenetProviders(all, p1.ID)); got != "[Main Second Fill-B]" {
		t.Fatalf("a provider that is switched off must be left out: %s", got)
	}

	// With every primary provider off, a backup provider is all the built-in downloader has left.
	for _, id := range []int64{p1.ID, p3.ID} {
		if _, err := svc.PatchClient(ctx, id, PatchClientInput{Enabled: &off}); err != nil {
			t.Fatal(err)
		}
	}
	if got := fmt.Sprint(routedNames(t, svc, "usenet")); got != "[Fill-B]" {
		t.Fatalf("routable providers with no primary provider: %s", got)
	}
}

func TestRoutingEditsAreValidatedInPlainWords(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := NewService(dbm)
	defer svc.Close()
	ctx := context.Background()
	a := mustAddProvider(t, svc, "Alpha")
	bad := []struct {
		in   PatchClientInput
		want string
	}{
		{PatchClientInput{Weight: intPtr(0)}, "weight must be a whole number from 1 to 100"},
		{PatchClientInput{Weight: intPtr(101)}, "weight must be a whole number from 1 to 100"},
		{PatchClientInput{Priority: intPtr(0)}, "priority must be a whole number from 1"},
		{PatchClientInput{MaxActive: intPtr(-1)}, "limit on downloads at once"},
		{PatchClientInput{MinSizeGB: intPtr(10), MaxSizeGB: intPtr(5)}, "cannot be larger than the largest"},
	}
	for _, tc := range bad {
		if _, err := svc.PatchClient(ctx, a.ID, tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("PatchClient(%+v) error = %v, want %q", tc.in, err, tc.want)
		}
	}
	for _, in := range []ClientOrderInput{
		{Protocol: "ftp", Levels: [][]int64{{a.ID}}},
		{Protocol: "usenet", Levels: [][]int64{{a.ID + 1000}}},
		{Protocol: "usenet", Levels: [][]int64{{a.ID}, {a.ID}}},
		{Protocol: "usenet", Levels: [][]int64{}},
	} {
		if err := svc.SetClientOrder(ctx, in); err == nil {
			t.Errorf("SetClientOrder(%+v) was accepted", in)
		}
	}
	got, err := svc.PatchClient(ctx, a.ID, PatchClientInput{Weight: intPtr(4), MaxActive: intPtr(3), MinSizeGB: intPtr(1), MaxSizeGB: intPtr(80)})
	if err != nil || got.Weight != 4 || got.MaxActive != 3 || got.MinSizeGB != 1 || got.MaxSizeGB != 80 || got.Priority != 1 {
		t.Fatalf("valid edit: %+v err %v", got, err)
	}
}

func TestPreviewNamesTheNextProviderWithoutSpendingItsTurn(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	ctx := context.Background()

	empty, err := svc.PreviewRoute(ctx, "torrent", 0)
	if err != nil || empty.ReasonCode != "no_client" || empty.NextID != 0 {
		t.Fatalf("no torrent client: %+v err %v", empty, err)
	}

	a := mustAddProvider(t, svc, "Alpha")
	b := mustAddProvider(t, svc, "Beta")
	first, err := svc.PreviewRoute(ctx, "usenet", 0)
	if err != nil || first.NextID != a.ID || first.ReasonCode != "first_available" || first.Mode != RoutingModePriority {
		t.Fatalf("priority preview: %+v err %v", first, err)
	}

	saveGeneralSetting(t, dbm, "usenet_routing_mode", "ratio")
	if err := svc.SetClientOrder(ctx, ClientOrderInput{Protocol: "usenet", Levels: [][]int64{{a.ID, b.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PatchClient(ctx, a.ID, PatchClientInput{Weight: intPtr(3)}); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 12; n++ {
		preview, err := svc.PreviewRoute(ctx, "usenet", 0)
		if err != nil || preview.ReasonCode != "ratio_turn" {
			t.Fatalf("ratio preview: %+v err %v", preview, err)
		}
		again, _ := svc.PreviewRoute(ctx, "usenet", 0)
		if again.NextID != preview.NextID {
			t.Fatal("looking at the preview twice changed the answer")
		}
		_, disp, err := grabUsenet(svc, n)
		if err != nil || disp.ClientID != preview.NextID {
			t.Fatalf("download %d went to %q, the preview said %q (err %v)", n, disp.ClientName, preview.NextName, err)
		}
	}
	last, _ := svc.PreviewRoute(ctx, "usenet", 0)
	shares := map[string]int{}
	for _, c := range last.Clients {
		shares[c.Name] = c.SharePct
	}
	if shares["Alpha"] != 75 || shares["Beta"] != 25 {
		t.Fatalf("shares = %v, want 75 and 25", shares)
	}
}
