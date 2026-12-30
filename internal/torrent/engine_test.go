package torrent

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTorrentBencodeRoundtrip(t *testing.T) {
	in := map[string]any{
		"a":    int64(-42),
		"b":    "bytes\x00here",
		"list": []any{int64(0), "x", map[string]any{"k": "v"}},
		"z":    map[string]any{},
	}
	enc, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(enc, []byte("d1:ai-42e1:b10:bytes\x00here4:listli0e1:xd1:k1:vee1:zdee")) {
		t.Fatalf("unexpected encoding %q", enc)
	}
	out, err := Decode(enc)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Encode(out)
	if !bytes.Equal(enc, again) {
		t.Fatalf("roundtrip changed bytes: %q vs %q", enc, again)
	}
}

func TestTorrentBencodeRejectsMalformed(t *testing.T) {
	deep := strings.Repeat("l", MaxBencodeDepth+2) + strings.Repeat("e", MaxBencodeDepth+2)
	cases := map[string]string{
		"leading zero":     "i01e",
		"negative zero":    "i-0e",
		"empty int":        "ie",
		"overflow":         "i99999999999999999999e",
		"short string":     "5:ab",
		"string len zero":  "01:a",
		"duplicate key":    "d1:ai1e1:ai2ee",
		"non string key":   "di1ei2ee",
		"unterminated":     "l1:a",
		"trailing":         "i1ei2e",
		"deep nesting":     deep,
		"garbage":          "x",
		"negative str len": "-1:a",
	}
	for name, in := range cases {
		if _, err := Decode([]byte(in)); err == nil {
			t.Errorf("%s: %q decoded without error", name, in)
		}
	}
	if _, err := Decode([]byte(deep)); !errors.Is(err, ErrBencodeDepth) {
		t.Fatalf("deep nesting must report the depth guard, got %v", err)
	}
}

type testFile struct {
	path []string
	data []byte
}

func randomBytes(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// buildTorrent returns a .torrent for files (one file = single-file torrent) and the content.
func buildTorrent(t *testing.T, name string, files []testFile, pieceLen int, trackers []string, private bool) ([]byte, []byte) {
	t.Helper()
	var all []byte
	for _, f := range files {
		all = append(all, f.data...)
	}
	var pieces []byte
	for off := 0; off < len(all); off += pieceLen {
		h := sha1.Sum(all[off:min(off+pieceLen, len(all))])
		pieces = append(pieces, h[:]...)
	}
	info := map[string]any{"name": name, "piece length": int64(pieceLen), "pieces": string(pieces)}
	if private {
		info["private"] = int64(1)
	}
	if len(files) == 1 && len(files[0].path) == 0 {
		info["length"] = int64(len(files[0].data))
	} else {
		var list []any
		for _, f := range files {
			p := make([]any, len(f.path))
			for i, c := range f.path {
				p[i] = c
			}
			list = append(list, map[string]any{"length": int64(len(f.data)), "path": p})
		}
		info["files"] = list
	}
	top := map[string]any{"info": info}
	if len(trackers) > 0 {
		top["announce"] = trackers[0]
		tier := []any{}
		for _, tr := range trackers {
			tier = append(tier, tr)
		}
		top["announce-list"] = []any{tier}
	}
	data, err := Encode(top)
	if err != nil {
		t.Fatal(err)
	}
	return data, all
}

func TestTorrentMetainfoSingleAndMultiFile(t *testing.T) {
	single, content := buildTorrent(t, "Movie.2024.mkv", []testFile{{data: randomBytes(1, 70000)}}, 32<<10, []string{"http://tracker.example/announce"}, true)
	mi, err := ParseMetaInfo(single)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := RawDictValue(single, "info")
	if mi.InfoHash != sha1.Sum(info) || mi.Name != "Movie.2024.mkv" || mi.MultiFile || !mi.Private {
		t.Fatalf("single-file parse wrong: %+v", mi)
	}
	if mi.TotalLength != int64(len(content)) || mi.NumPieces() != 3 || mi.PieceSize(2) != 70000-2*(32<<10) {
		t.Fatalf("sizes wrong: total=%d pieces=%d", mi.TotalLength, mi.NumPieces())
	}
	if len(mi.Trackers) != 1 || mi.Trackers[0] != "http://tracker.example/announce" {
		t.Fatalf("trackers wrong: %v", mi.Trackers)
	}

	multi, _ := buildTorrent(t, "Show.S01", []testFile{
		{path: []string{"E01.mkv"}, data: randomBytes(2, 40000)},
		{path: []string{"Subs", "E01.srt"}, data: randomBytes(3, 1000)},
	}, 16<<10, nil, false)
	mm, err := ParseMetaInfo(multi)
	if err != nil {
		t.Fatal(err)
	}
	if !mm.MultiFile || len(mm.Files) != 2 || mm.Files[1].Offset != 40000 || strings.Join(mm.Files[1].Path, "/") != "Subs/E01.srt" {
		t.Fatalf("multi-file parse wrong: %+v", mm.Files)
	}
}

func TestTorrentMetainfoRejectsPathTraversal(t *testing.T) {
	bad := [][]string{
		{"..", "evil.mkv"},
		{"../evil.mkv"},
		{"/etc", "passwd"},
		{"..\\evil.mkv"},
		{"sub\\..\\..\\evil.mkv"},
		{"ok", "nul\x00byte.mkv"},
		{""},
		{"."},
		{"..."},
	}
	for _, p := range bad {
		data, _ := buildTorrent(t, "Show", []testFile{{path: p, data: []byte("x")}, {path: []string{"fine.mkv"}, data: []byte("y")}}, 16<<10, nil, false)
		if _, err := ParseMetaInfo(data); err == nil {
			t.Errorf("path %q was accepted", p)
		}
	}
	for _, name := range []string{"..", "a/b", "../x", ""} {
		data, _ := buildTorrent(t, name, []testFile{{data: []byte("x")}}, 16<<10, nil, false)
		if _, err := ParseMetaInfo(data); err == nil {
			t.Errorf("torrent name %q was accepted", name)
		}
	}
	if DiskName("CON.mkv") != "_CON.mkv" || DiskName("a:b?.mkv") != "a_b_.mkv" {
		t.Fatal("disk names must avoid reserved names and characters")
	}
}

func TestTorrentMagnetHexAndBase32(t *testing.T) {
	var h InfoHash
	for i := range h {
		h[i] = byte(i * 7)
	}
	tr := "udp://tracker.example:6969/announce"
	hexURI := "magnet:?xt=urn:btih:" + strings.ToUpper(h.Hex()) + "&dn=Some.Show.S01E01&tr=" + url.QueryEscape(tr) + "&tr=javascript:alert(1)"
	m, err := ParseMagnet(hexURI)
	if err != nil {
		t.Fatal(err)
	}
	if m.InfoHash != h || m.Name != "Some.Show.S01E01" || len(m.Trackers) != 1 || m.Trackers[0] != tr {
		t.Fatalf("hex magnet parsed wrong: %+v", m)
	}
	b32 := base32.StdEncoding.EncodeToString(h[:])
	m2, err := ParseMagnet("magnet:?xt=urn:btih:" + strings.ToLower(b32))
	if err != nil || m2.InfoHash != h {
		t.Fatalf("base32 magnet parsed wrong: %+v %v", m2, err)
	}
	for _, bad := range []string{"http://x", "magnet:?xt=urn:btih:abcd", "magnet:?dn=x", "magnet:?xt=urn:btih:" + strings.Repeat("z", 40)} {
		if _, err := ParseMagnet(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	m3, err := ParseMagnet("magnet:?xt=urn:btih:" + h.Hex() + "&dn=..%2F..%2Fevil")
	if err != nil || m3.Name != "" {
		t.Fatalf("an unsafe display name must be dropped, got %q %v", m3.Name, err)
	}
}

func TestTorrentConfigValidate(t *testing.T) {
	ok := DefaultConfig()
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if ok.Enabled || !ok.RequireVPN || !ok.PrivateOnlyNoPEX || ok.ListenPort != 51413 {
		t.Fatalf("unsafe defaults: %+v", ok)
	}
	mut := []func(*EngineConfig){
		func(c *EngineConfig) { c.ListenPort = 80 },
		func(c *EngineConfig) { c.MaxPeersPerTorrent = 5 },
		func(c *EngineConfig) { c.MaxActiveDownloads = 17 },
		func(c *EngineConfig) { c.MaxActiveSeeds = 0 },
		func(c *EngineConfig) { c.DownloadLimitKBps = -1 },
		func(c *EngineConfig) { c.DefaultSeedRatio = 51 },
		func(c *EngineConfig) { c.DefaultSeedMinutes = 43201 },
		func(c *EngineConfig) { c.SaveDir = "relative/dir" },
	}
	for i, m := range mut {
		c := DefaultConfig()
		m(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("case %d accepted: %+v", i, c)
		}
	}
}

func TestTorrentTokenBucketThrottles(t *testing.T) {
	b := &tokenBucket{}
	b.SetRate(64 << 10)
	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := b.Wait(context.Background(), 32<<10); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 400*time.Millisecond {
		t.Fatalf("96 KiB at 64 KiB/s passed in %v", el)
	}
	b.SetRate(0)
	start = time.Now()
	_ = b.Wait(context.Background(), 10<<20)
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("a rate of 0 must not throttle")
	}
}

// mockTracker is a minimal HTTP tracker that hands every peer the others' addresses.
type mockTracker struct {
	mu     sync.Mutex
	peers  map[string]map[string]netip.AddrPort
	events []string
	seen   map[string]int
	dict   bool
	srv    *httptest.Server
}

func newMockTracker(t *testing.T) *mockTracker {
	mt := &mockTracker{peers: map[string]map[string]netip.AddrPort{}, seen: map[string]int{}}
	mt.srv = httptest.NewServer(http.HandlerFunc(mt.serve))
	t.Cleanup(mt.srv.Close)
	return mt
}

func (mt *mockTracker) url() string { return mt.srv.URL + "/announce" }

func (mt *mockTracker) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ih, pid, ev := q.Get("info_hash"), q.Get("peer_id"), q.Get("event")
	port, _ := strconv.Atoi(q.Get("port"))
	mt.mu.Lock()
	defer mt.mu.Unlock()
	mt.seen[pid]++
	mt.events = append(mt.events, ev+":"+pid)
	if mt.peers[ih] == nil {
		mt.peers[ih] = map[string]netip.AddrPort{}
	}
	if ev == "stopped" {
		delete(mt.peers[ih], pid)
	} else if port > 0 {
		mt.peers[ih][pid] = netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port))
	}
	resp := map[string]any{"interval": int64(60), "complete": int64(1), "incomplete": int64(1)}
	if mt.dict {
		var list []any
		for id, ap := range mt.peers[ih] {
			if id != pid {
				list = append(list, map[string]any{"ip": ap.Addr().String(), "port": int64(ap.Port()), "peer id": id})
			}
		}
		resp["peers"] = list
	} else {
		var compact []byte
		for id, ap := range mt.peers[ih] {
			if id != pid {
				b := ap.Addr().As4()
				compact = append(compact, b[:]...)
				compact = binary.BigEndian.AppendUint16(compact, ap.Port())
			}
		}
		resp["peers"] = string(compact)
	}
	body, _ := Encode(resp)
	_, _ = w.Write(body)
}

func (mt *mockTracker) announcesFrom(peerID [20]byte) int {
	mt.mu.Lock()
	defer mt.mu.Unlock()
	return mt.seen[string(peerID[:])]
}

func (mt *mockTracker) sawEvent(event string, peerID [20]byte) bool {
	mt.mu.Lock()
	defer mt.mu.Unlock()
	for _, e := range mt.events {
		if e == event+":"+string(peerID[:]) {
			return true
		}
	}
	return false
}

func TestTorrentHTTPTrackerCompactDictAndFailure(t *testing.T) {
	mt := newMockTracker(t)
	tc := NewTrackerClient(true)
	var hash InfoHash
	hash[0] = 1
	req := AnnounceRequest{InfoHash: hash, Port: 6881, Left: 10, Event: "started", NumWant: 50}
	copy(req.PeerID[:], "-AA0001-aaaaaaaaaaaa")
	if _, err := tc.Announce(context.Background(), mt.url(), req); err != nil {
		t.Fatal(err)
	}
	other := req
	copy(other.PeerID[:], "-BB0001-bbbbbbbbbbbb")
	other.Port = 7000
	resp, err := tc.Announce(context.Background(), mt.url(), other)
	if err != nil || len(resp.Peers) != 1 || resp.Peers[0].Port() != 6881 || resp.Interval != 60*time.Second {
		t.Fatalf("compact reply wrong: %+v %v", resp, err)
	}
	mt.mu.Lock()
	mt.dict = true
	mt.mu.Unlock()
	resp, err = tc.Announce(context.Background(), mt.url(), other)
	if err != nil || len(resp.Peers) != 1 || resp.Peers[0].Port() != 6881 {
		t.Fatalf("dict reply wrong: %+v %v", resp, err)
	}

	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("d14:failure reason12:unregisterede"))
	}))
	defer fail.Close()
	if _, err := tc.Announce(context.Background(), fail.URL+"/a/passkey123/announce", req); err == nil ||
		!strings.Contains(err.Error(), "unregistered") || strings.Contains(err.Error(), "passkey123") {
		t.Fatalf("failure reason must be reported without the passkey, got %v", err)
	}

	strict := NewTrackerClient(false)
	if _, err := strict.Announce(context.Background(), mt.url(), req); err == nil {
		t.Fatal("a loopback tracker must be refused unless local trackers are allowed")
	}
	if err := strict.httpClient.CheckRedirect(httptest.NewRequest("GET", "http://127.0.0.1:1/announce", nil), []*http.Request{{}}); err == nil {
		t.Fatal("a redirect to a loopback address must be refused")
	}
}

func TestTorrentUDPTrackerAnnounce(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	var gotEvent atomic.Uint32
	var gotPort atomic.Uint32
	dropFirst := atomic.Bool{}
	dropFirst.Store(true)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n >= 16 && binary.BigEndian.Uint64(buf[0:]) == udpTrackerMagic && binary.BigEndian.Uint32(buf[8:]) == 0 {
				if dropFirst.Swap(false) {
					continue
				}
				out := make([]byte, 16)
				binary.BigEndian.PutUint32(out[4:], binary.BigEndian.Uint32(buf[12:]))
				binary.BigEndian.PutUint64(out[8:], 0xC0FFEE)
				_, _ = pc.WriteTo(out, from)
				continue
			}
			if n >= 98 && binary.BigEndian.Uint64(buf[0:]) == 0xC0FFEE && binary.BigEndian.Uint32(buf[8:]) == 1 {
				gotEvent.Store(binary.BigEndian.Uint32(buf[80:]))
				gotPort.Store(uint32(binary.BigEndian.Uint16(buf[96:])))
				out := make([]byte, 20, 32)
				binary.BigEndian.PutUint32(out[0:], 1)
				binary.BigEndian.PutUint32(out[4:], binary.BigEndian.Uint32(buf[12:]))
				binary.BigEndian.PutUint32(out[8:], 900)
				binary.BigEndian.PutUint32(out[12:], 3)
				binary.BigEndian.PutUint32(out[16:], 7)
				out = append(out, 10, 0, 0, 5, 0x1A, 0xE1)
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	tc := NewTrackerClient(true)
	tc.UDPTimeout = 200 * time.Millisecond
	req := AnnounceRequest{Port: 51413, Left: 5, Event: "started", NumWant: 10}
	resp, err := tc.Announce(context.Background(), "udp://"+pc.LocalAddr().String()+"/announce", req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Seeders != 7 || resp.Leechers != 3 || resp.Interval != 900*time.Second || len(resp.Peers) != 1 ||
		resp.Peers[0] != netip.MustParseAddrPort("10.0.0.5:6881") {
		t.Fatalf("UDP reply parsed wrong: %+v", resp)
	}
	if gotEvent.Load() != 2 || gotPort.Load() != 51413 {
		t.Fatalf("announce fields wrong: event=%d port=%d", gotEvent.Load(), gotPort.Load())
	}
	tc.UDPRetries = 2
	if _, err := tc.Announce(context.Background(), "udp://127.0.0.1:1/announce", req); err == nil {
		t.Fatal("a silent UDP tracker must time out with an error")
	}
}

type testEngine struct {
	*Engine
	save string
	vpn  *atomic.Bool
}

func newTestEngine(t *testing.T, mutate func(*EngineConfig)) *testEngine {
	t.Helper()
	dir := t.TempDir()
	vpn := &atomic.Bool{}
	vpn.Store(true)
	save := filepath.Join(dir, "save")
	e := New(Options{
		ConfigDir:      filepath.Join(dir, "config"),
		DefaultSaveDir: func() string { return save },
		VPNCheck: func(context.Context) (bool, string) {
			if vpn.Load() {
				return true, ""
			}
			return false, "test VPN is down"
		},
		AllowLocal:   true,
		ListenHost:   "127.0.0.1",
		TickInterval: 50 * time.Millisecond,
	})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ListenPort = 0
	if mutate != nil {
		mutate(&cfg)
	}
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = e.Shutdown(ctx)
	})
	return &testEngine{Engine: e, save: save, vpn: vpn}
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func mustStatus(t *testing.T, e *testEngine, hash string) TorrentStatus {
	t.Helper()
	s, err := e.Get(hash)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testFiles() []testFile {
	return []testFile{
		{path: []string{"Episode.01.mkv"}, data: randomBytes(11, 150000)},
		{path: []string{"Subs", "Episode.01.srt"}, data: randomBytes(12, 7000)},
		{path: []string{"empty.nfo"}, data: nil},
	}
}

func placeSeedFiles(t *testing.T, save, hash, name string, files []testFile) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(append([]string{save, "torrents", hash, name}, f.path...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func checkFilesMatch(t *testing.T, save, hash, name string, files []testFile) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(append([]string{save, "torrents", hash, name}, f.path...)...)
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("downloaded file missing: %v", err)
		}
		if !bytes.Equal(got, f.data) {
			t.Fatalf("%s differs from the seeded data", strings.Join(f.path, "/"))
		}
	}
}

func TestTorrentLoopbackSeedAndLeech(t *testing.T) {
	mt := newMockTracker(t)
	files := testFiles()
	data, _ := buildTorrent(t, "Test.Show.S01", files, 32<<10, []string{mt.url()}, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()

	seeder := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio = 1.0; c.DefaultSeedMinutes = 0 })
	placeSeedFiles(t, seeder.save, hash, "Test.Show.S01", files)
	if _, err := seeder.AddTorrentBytes(data, AddOptions{Title: "Test Show", Category: "tv"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "seeder to verify its files", func() bool { return mustStatus(t, seeder, hash).State == "seeding" })
	if s := seeder.Stats(); !s.Running || !s.Listening {
		t.Fatalf("an active engine must run and listen: %+v", s)
	}

	leecher := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio = 0; c.DefaultSeedMinutes = 0 })
	st, err := leecher.AddTorrentBytes(data, AddOptions{Title: "Test Show", Category: "tv"})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "downloading" && st.State != "queued" {
		t.Fatalf("new torrent state %q", st.State)
	}
	waitFor(t, 30*time.Second, "leecher to finish", func() bool { return mustStatus(t, leecher, hash).Complete })
	checkFilesMatch(t, leecher.save, hash, "Test.Show.S01", files)
	ls := mustStatus(t, leecher, hash)
	if ls.State != "seeding" || ls.Downloaded < mi.TotalLength || ls.Progress != 1 ||
		ls.ContentPath != filepath.Join(leecher.save, "torrents", hash, "Test.Show.S01") {
		t.Fatalf("leecher status wrong: %+v", ls)
	}

	waitFor(t, 15*time.Second, "seeder to stop at its ratio limit", func() bool { return mustStatus(t, seeder, hash).State == "completed" })
	ss := mustStatus(t, seeder, hash)
	if ss.Uploaded < mi.TotalLength || ss.Ratio < 1 || ss.Peers != 0 {
		t.Fatalf("seeder upload stats wrong: %+v", ss)
	}
	if !mt.sawEvent("started", seeder.peerID) || !mt.sawEvent("stopped", seeder.peerID) || !mt.sawEvent("completed", leecher.peerID) {
		t.Fatalf("tracker events missing: %v", mt.events)
	}

	if err := leecher.Pause(hash); err != nil {
		t.Fatal(err)
	}
	if s := mustStatus(t, leecher, hash); s.State != "paused" || s.Peers != 0 {
		t.Fatalf("pause did not take: %+v", s)
	}
	if !mt.sawEvent("stopped", leecher.peerID) {
		t.Fatal("pausing must send a stopped announce")
	}
	waitFor(t, 5*time.Second, "idle engine to close its listener", func() bool {
		s := leecher.Stats()
		return !s.Running && !s.Listening
	})
	if err := leecher.Resume(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "resume", func() bool { return mustStatus(t, leecher, hash).State == "seeding" })
	if err := leecher.Recheck(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "recheck", func() bool {
		s := mustStatus(t, leecher, hash)
		return s.State == "seeding" && s.Complete
	})
}

func TestTorrentMagnetFetchesMetadataFromPeers(t *testing.T) {
	mt := newMockTracker(t)
	files := testFiles()
	data, _ := buildTorrent(t, "Magnet.Show", files, 16<<10, []string{mt.url()}, false)
	mi, _ := ParseMetaInfo(data)
	hash := mi.InfoHash.Hex()

	seeder := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio = 0 })
	placeSeedFiles(t, seeder.save, hash, "Magnet.Show", files)
	if _, err := seeder.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "seeder", func() bool { return mustStatus(t, seeder, hash).State == "seeding" })

	leecher := newTestEngine(t, nil)
	uri := "magnet:?xt=urn:btih:" + hash + "&dn=Magnet.Show&tr=" + url.QueryEscape(mt.url())
	st, err := leecher.AddMagnet(uri, AddOptions{Category: "tv"})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "metadata" || st.Name != "Magnet.Show" {
		t.Fatalf("magnet must start by fetching metadata: %+v", st)
	}
	waitFor(t, 30*time.Second, "magnet download", func() bool { return mustStatus(t, leecher, hash).Complete })
	checkFilesMatch(t, leecher.save, hash, "Magnet.Show", files)
	if _, err := os.Stat(filepath.Join(leecher.opts.ConfigDir, metaDirName, hash+".info")); err != nil {
		t.Fatalf("fetched metadata must be kept for restarts: %v", err)
	}
}

func TestTorrentVPNGateFailsClosed(t *testing.T) {
	mt := newMockTracker(t)
	files := testFiles()
	data, _ := buildTorrent(t, "Vpn.Show", files, 32<<10, []string{mt.url()}, false)
	mi, _ := ParseMetaInfo(data)
	hash := mi.InfoHash.Hex()

	seeder := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio = 0 })
	placeSeedFiles(t, seeder.save, hash, "Vpn.Show", files)
	if _, err := seeder.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "seeder", func() bool { return mustStatus(t, seeder, hash).State == "seeding" })
	waitFor(t, 5*time.Second, "seeder announce", func() bool { return mt.announcesFrom(seeder.peerID) > 0 })

	blocked := newTestEngine(t, nil)
	blocked.vpn.Store(false)
	if _, err := blocked.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	s := mustStatus(t, blocked, hash)
	if mt.announcesFrom(blocked.peerID) != 0 {
		t.Fatal("no tracker announce may leave while the VPN is down")
	}
	if !s.VPNBlocked || s.Peers != 0 || s.DoneBytes != 0 {
		t.Fatalf("blocked torrent must have no peers and no data: %+v", s)
	}
	if mustStatus(t, seeder, hash).Peers != 0 {
		t.Fatal("the seeder must not have been contacted")
	}
	if st := blocked.Stats(); st.Listening || st.VPNOK {
		t.Fatalf("no listener may be open while the VPN is down: %+v", st)
	}
	blocked.vpn.Store(true)
	waitFor(t, 30*time.Second, "download once the VPN is back", func() bool { return mustStatus(t, blocked, hash).Complete })
	checkFilesMatch(t, blocked.save, hash, "Vpn.Show", files)

	noCheck := newTestEngine(t, nil)
	noCheck.SetVPNCheck(nil)
	if ok, reason := noCheck.vpnCheck(context.Background()); ok || reason == "" {
		t.Fatal("with RequireVPN on and no VPN check, the gate must stay closed")
	}
}

func TestTorrentIdleWhenDisabledOrEmpty(t *testing.T) {
	e := New(Options{DefaultSaveDir: func() string { return t.TempDir() }})
	if s := e.Stats(); s.Enabled || s.Running || s.Listening {
		t.Fatalf("a new engine must be idle: %+v", s)
	}
	if _, err := e.AddMagnet("magnet:?xt=urn:btih:"+strings.Repeat("ab", 20), AddOptions{}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("adding while off must fail, got %v", err)
	}
	cfg := DefaultConfig()
	cfg.Enabled, cfg.ListenPort = true, 0
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if s := e.Stats(); s.Running || s.Listening {
		t.Fatalf("an enabled engine with no torrents must stay idle: %+v", s)
	}
	_ = e.Shutdown(context.Background())
}

func TestTorrentRejectsSymlinkedTorrentFolder(t *testing.T) {
	e := newTestEngine(t, nil)
	data, _ := buildTorrent(t, "Link.Show", []testFile{{data: []byte("hello")}}, 16<<10, nil, false)
	mi, _ := ParseMetaInfo(data)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(e.save, "torrents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.save, "torrents", mi.InfoHash.Hex())); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err == nil {
		t.Fatal("a symlinked torrent folder must be refused")
	}
	if len(e.List()) != 0 {
		t.Fatal("a refused torrent must not stay in the list")
	}
}

func TestTorrentStateSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	save := filepath.Join(dir, "save")
	opts := Options{ConfigDir: filepath.Join(dir, "config"), DefaultSaveDir: func() string { return save }, AllowLocal: true,
		ListenHost: "127.0.0.1", TickInterval: 50 * time.Millisecond, VPNCheck: func(context.Context) (bool, string) { return true, "" }}
	cfg := DefaultConfig()
	cfg.Enabled, cfg.ListenPort = true, 0
	files := testFiles()
	data, _ := buildTorrent(t, "Saved.Show", files, 32<<10, nil, false)
	mi, _ := ParseMetaInfo(data)
	hash := mi.InfoHash.Hex()
	placeSeedFiles(t, save, hash, "Saved.Show", files)

	e := New(opts)
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ratio := 3.0
	if _, err := e.AddTorrentBytes(data, AddOptions{Title: "Saved", Category: "tv", SeedRatio: &ratio}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "check", func() bool { s, _ := e.Get(hash); return s.Complete })
	if err := e.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(opts.ConfigDir, stateFileName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file must be saved privately: %v", err)
	}

	e2 := New(opts)
	if err := e2.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	defer e2.Shutdown(context.Background())
	s, err := e2.Get(hash)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Complete || s.Title != "Saved" || s.Category != "tv" || s.State != "seeding" {
		t.Fatalf("restored torrent wrong: %+v", s)
	}
	if err := e2.Remove(hash, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(save, "torrents", hash)); !os.IsNotExist(err) {
		t.Fatal("remove with delete files must delete the torrent folder")
	}
}

func TestTorrentPrivateTorrentsSkipPeerExchange(t *testing.T) {
	e := newTestEngine(t, nil)
	data, _ := buildTorrent(t, "Private.Show", []testFile{{data: []byte("x")}}, 16<<10, nil, true)
	if _, err := e.AddTorrentBytes(data, AddOptions{Paused: true}); err != nil {
		t.Fatal(err)
	}
	mi, _ := ParseMetaInfo(data)
	tr := e.lookup(mi.InfoHash)
	if tr.pexAllowed() {
		t.Fatal("peer exchange must be off for private torrents")
	}
	h, err := parseExtHandshake(buildExtHandshake(10, 1234, false)[6:])
	if err != nil || h.IDs["ut_pex"] != 0 || h.IDs["ut_metadata"] != localUTMetadata || h.ListenPort != 1234 {
		t.Fatalf("extended handshake wrong: %+v %v", h, err)
	}
}
