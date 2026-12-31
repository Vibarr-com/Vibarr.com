package desktopbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSanitizeNavigateURLBlocksUnspecifiedSelfAddress(t *testing.T) {
	for _, blocked := range []string{
		"http://0.0.0.0:9705/",
		"http://0:9705/",
		"http://[::]:9705/",
		"http://[::ffff:127.0.0.1]:9705/",
	} {
		if _, err := SanitizeNavigateURL(blocked, "192.168.1.10:9705"); err == nil {
			t.Errorf("SanitizeNavigateURL(%q) succeeded, want it refused as this server", blocked)
		}
	}
	if _, err := SanitizeNavigateURL("http://0.0.0.0:8080/", "192.168.1.10:9705"); err != nil {
		t.Errorf("another local service was refused: %v", err)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSelfScopeBehindProxyUsesListenPort(t *testing.T) {
	sc := selfScope{host: "media.example.com", listenPort: 19883}
	for raw, want := range map[string]bool{
		"http://127.0.0.1:19883/api/v1/settings": true,
		"http://localhost:19883/":                true,
		"http://media.example.com:19883/":        true,
		"https://media.example.com/":             true,
		"https://media.example.com:443/":         true,
		"https://MEDIA.example.com./":            true,
		"http://127.0.0.1:8080/":                 false,
		"https://example.com/":                   false,
		"https://media.example.com:8443/":        false,
	} {
		if got := sc.matches(context.Background(), mustURL(t, raw)); got != want {
			t.Errorf("matches(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestSelfScopeBlocksCDPPortOnAnyHost(t *testing.T) {
	sc := selfScope{host: "media.example.com", listenPort: 9705, cdpPort: "41234"}
	if !sc.ports()["41234"] {
		t.Fatalf("ports() missing cdpPort 41234: %+v", sc.ports())
	}
	for raw, want := range map[string]bool{
		"http://127.0.0.1:41234/json/list":   true,
		"ws://127.0.0.1:41234/devtools/page": true,
		"http://rebind.evil.test:41234/json": true,
		"ws://rebind.evil.test:41234/":       true,
		"http://rebind.evil.test:8080/":      false,
	} {
		if got := sc.matches(context.Background(), mustURL(t, raw)); got != want {
			t.Errorf("matches(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestListenPortIsLearnedFromTheConnection(t *testing.T) {
	m := NewManager(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.noteListenPort(r)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	target := mustURL(t, "http://127.0.0.1:"+port+"/api/v1/settings")

	// The owner's address shows no port (reverse proxy), so only the connection reveals it.
	before := selfScope{host: "media.example.com", listenPort: int(m.listenPort.Load())}
	if before.matches(context.Background(), target) {
		t.Fatal("test server unexpectedly sits on the default port")
	}
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := int(m.listenPort.Load()); got != mustAtoi(t, port) {
		t.Fatalf("listen port = %d, want %s", got, port)
	}
	after := selfScope{host: "media.example.com", listenPort: int(m.listenPort.Load())}
	if !after.matches(context.Background(), target) {
		t.Fatal("loopback on the real listen port is still reachable behind a proxy")
	}
}

func TestSelfScopeBlocksOwnInterfaceAddress(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	var own net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			own = n.IP
			break
		}
	}
	if own == nil {
		t.Skip("no non-loopback IPv4 address on this machine")
	}
	sc := selfScope{host: "media.example.com:9705"}
	if !sc.matches(context.Background(), mustURL(t, "http://"+own.String()+":9705/")) {
		t.Errorf("this machine's own address %s on the server port was not treated as this server", own)
	}
	if sc.matches(context.Background(), mustURL(t, "http://"+own.String()+":8080/")) {
		t.Errorf("another service on this machine was treated as this server")
	}
}

func TestSelfScopeResolvesNamesOnTheServerPort(t *testing.T) {
	var lookups atomic.Int32
	sc := selfScope{host: "192.168.1.10:9705", lookup: func(_ context.Context, host string) ([]net.IP, error) {
		lookups.Add(1)
		switch host {
		case "rebind.example":
			return []net.IP{net.ParseIP("203.0.113.9"), net.ParseIP("127.0.0.1")}, nil
		case "public.example":
			return []net.IP{net.ParseIP("203.0.113.9")}, nil
		}
		return nil, errors.New("no such host")
	}}
	ctx := context.Background()
	if !sc.matches(ctx, mustURL(t, "http://rebind.example:9705/")) {
		t.Error("a name that resolves to loopback on the server port was allowed")
	}
	if sc.matches(ctx, mustURL(t, "http://public.example:9705/")) {
		t.Error("a public host on the same port number was refused")
	}
	if !sc.matches(ctx, mustURL(t, "http://unknown.example:9705/")) {
		t.Error("a name that could not be resolved on the server port was allowed")
	}
	before := lookups.Load()
	if sc.matches(ctx, mustURL(t, "https://public.example/")) {
		t.Error("a public host on another port was refused")
	}
	if lookups.Load() != before {
		t.Error("ordinary requests must not trigger a lookup")
	}
}

func TestPausedRequestsToThisServerAreFailed(t *testing.T) {
	got := make(chan map[string]string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		for id, target := range map[string]string{
			"self":   "http://127.0.0.1:9705/api/v1/settings",
			"public": "https://example.com/logo.png",
			"cdp":    "http://127.0.0.1:45111/json/list",
		} {
			ev, _ := json.Marshal(map[string]any{
				"method": "Fetch.requestPaused",
				"params": map[string]any{"requestId": id, "resourceType": "Image", "request": map[string]any{"url": target}},
			})
			if ws.WriteText(ev) != nil {
				return
			}
		}
		for {
			raw, err := ws.ReadText()
			if err != nil {
				return
			}
			var msg struct {
				Method string `json:"method"`
				Params struct {
					RequestID string `json:"requestId"`
				} `json:"params"`
			}
			if json.Unmarshal(raw, &msg) == nil {
				got <- map[string]string{msg.Params.RequestID: msg.Method}
			}
		}
	}))
	defer srv.Close()

	conn, err := DialLocalWS("ws"+strings.TrimPrefix(srv.URL, "http"), 2*time.Second)
	if err != nil {
		t.Fatalf("DialLocalWS: %v", err)
	}
	bp := &browserProc{cdp: conn, pending: map[int64]chan cdpReply{}, done: make(chan struct{})}
	bp.guard.Store(&selfScope{host: "media.example.com:9705", cdpPort: "45111"})
	go bp.readCDPLoop()
	defer bp.close()

	answers := map[string]string{}
	for len(answers) < 3 {
		select {
		case m := <-got:
			for k, v := range m {
				answers[k] = v
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("paused requests left unanswered: got %v", answers)
		}
	}
	want := map[string]string{"self": "Fetch.failRequest", "public": "Fetch.continueRequest", "cdp": "Fetch.failRequest"}
	for id, method := range want {
		if answers[id] != method {
			t.Errorf("request %q answered with %q, want %q", id, answers[id], method)
		}
	}
}

// Runs against a real Chromium when VIBARR_TEST_BROWSER_BIN names one.
func TestBrowserCannotReachThisServer(t *testing.T) {
	bin := os.Getenv("VIBARR_TEST_BROWSER_BIN")
	if bin == "" || runtime.GOOS == "windows" {
		t.Skip("set VIBARR_TEST_BROWSER_BIN to a Chromium binary to run")
	}
	var selfHits, pageHits atomic.Int32
	self := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selfHits.Add(1)
		t.Logf("reached this server: %s", r.URL.Path)
	}))
	defer self.Close()
	_, selfPort, _ := net.SplitHostPort(strings.TrimPrefix(self.URL, "http://"))

	var outsidePort string
	var seen sync.Map
	outside := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pageHits.Add(1)
		seen.Store(r.URL.Path, true)
		switch r.URL.Path {
		case "/hop":
			http.Redirect(w, r, "http://localhost:"+selfPort+"/api/v1/redirected", http.StatusFound)
		case "/ok.png":
			w.WriteHeader(http.StatusNoContent)
		case "/inner":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body><img src="/inner-ran"><img src="http://127.0.0.1:` + selfPort + `/api/v1/other-site-frame">
				<script>fetch("http://127.0.0.1:` + selfPort + `/api/v1/other-site-fetch", {mode: "no-cors"}).catch(() => {});</script></body></html>`))
		case "/worker.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(`fetch("/worker-ran"); fetch("http://127.0.0.1:` + selfPort + `/api/v1/worker", {mode: "no-cors"}).catch(() => {});`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>
				<img src="http://127.0.0.1:` + selfPort + `/api/v1/img">
				<img src="/ok.png">
				<iframe src="/hop"></iframe>
				<iframe src="http://localhost:` + outsidePort + `/inner"></iframe>
				<script>new Worker("/worker.js");
				const w = window.open("");
				if (w) { w.location = "http://127.0.0.1:` + selfPort + `/api/v1/popup"; }</script>
				<form id="f" target="_blank" action="http://127.0.0.1:` + selfPort + `/api/v1/new-tab-form"></form>
				<script>document.getElementById("f").submit();</script>
				<script>fetch("http://0.0.0.0:` + selfPort + `/api/v1/fetch", {mode: "no-cors"}).catch(() => {});
				setTimeout(() => { location.href = "http://127.1:` + selfPort + `/api/v1/nav"; }, 400);</script>
			</body></html>`))
		}
	}))
	outside.Start()
	defer outside.Close()
	_, outsidePort, _ = net.SplitHostPort(strings.TrimPrefix(outside.URL, "http://"))

	base := t.TempDir()
	candidates := managedBinaryCandidates(filepath.Join(base, "runtime"))
	if len(candidates) == 0 {
		t.Skip("no managed browser location on this platform")
	}
	if err := os.MkdirAll(filepath.Dir(candidates[0]), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidates[0], []byte("#!/bin/sh\nexec \""+bin+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	m := NewManager(base)
	defer m.Shutdown()
	m.SetListenPort(mustAtoi(t, selfPort))
	if _, err := m.ensureSession(outside.URL+"/", "media.example.com", 1024, 640); err != nil {
		t.Fatalf("ensureSession: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	loaded := func() bool {
		for _, path := range []string{"/", "/ok.png", "/hop", "/inner-ran", "/worker-ran"} {
			if _, ok := seen.Load(path); !ok {
				return false
			}
		}
		return true
	}
	for !loaded() && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if !loaded() {
		t.Fatalf("the outside page, its frame from another site or its worker did not run (hits=%d)", pageHits.Load())
	}
	time.Sleep(2 * time.Second)
	if n := selfHits.Load(); n != 0 {
		t.Fatalf("pages in the built-in browser reached this server %d times", n)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			t.Fatalf("not a number: %q", s)
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func TestBlockedSubframeDoesNotRaiseANotice(t *testing.T) {
	answered := make(chan string, 4)
	cdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		send := func(method string, params map[string]any) {
			ev, _ := json.Marshal(map[string]any{"method": method, "params": params})
			_ = ws.WriteText(ev)
		}
		send("Page.frameNavigated", map[string]any{"frame": map[string]any{"id": "MAIN", "url": "https://example.com/"}})
		for _, frame := range []string{"SUB", "MAIN"} {
			send("Fetch.requestPaused", map[string]any{
				"requestId": frame, "frameId": frame, "resourceType": "Document",
				"request": map[string]any{"url": "http://127.0.0.1:9705/"},
			})
		}
		for {
			raw, err := ws.ReadText()
			if err != nil {
				return
			}
			var msg struct {
				Method string `json:"method"`
				Params struct {
					RequestID string `json:"requestId"`
				} `json:"params"`
			}
			if json.Unmarshal(raw, &msg) == nil && strings.HasPrefix(msg.Method, "Fetch.") {
				answered <- msg.Params.RequestID
			}
		}
	}))
	defer cdp.Close()

	uiSide := make(chan *WSConn, 1)
	release := make(chan struct{})
	ui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			return
		}
		uiSide <- ws
		<-release
		ws.Close()
	}))
	defer ui.Close()
	defer close(release)
	owner, err := DialLocalWS("ws"+strings.TrimPrefix(ui.URL, "http"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	notices := make(chan string, 8)
	go func() {
		for {
			raw, err := owner.ReadText()
			if err != nil {
				return
			}
			var msg struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &msg) == nil && msg.Type == "notice" {
				notices <- msg.Type
			}
		}
	}()

	conn, err := DialLocalWS("ws"+strings.TrimPrefix(cdp.URL, "http"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	bp := &browserProc{cdp: conn, pending: map[int64]chan cdpReply{}, done: make(chan struct{})}
	bp.guard.Store(&selfScope{host: "media.example.com:9705"})
	bp.client = <-uiSide
	go bp.readCDPLoop()
	defer bp.close()

	for i := 0; i < 2; i++ {
		select {
		case <-answered:
		case <-time.After(5 * time.Second):
			t.Fatal("paused requests left unanswered")
		}
	}
	select {
	case <-notices:
	case <-time.After(3 * time.Second):
		t.Fatal("a blocked main-frame load must tell the owner")
	}
	select {
	case <-notices:
		t.Fatal("a blocked sub-frame raised a notice as well")
	case <-time.After(500 * time.Millisecond):
	}
}

func TestNamesOnTheListenPortAreRefusedWhateverTheyResolveTo(t *testing.T) {
	public := func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("203.0.113.9")}, nil
	}
	ctx := context.Background()
	sc := selfScope{host: "media.example.com", listenPort: 9705, lookup: public}
	if !sc.matches(ctx, mustURL(t, "http://flip.example:9705/api/v1/settings")) {
		t.Error("a name on the listen port was allowed because a lookup called it public")
	}
	if sc.matches(ctx, mustURL(t, "http://203.0.113.9:9705/")) {
		t.Error("a public address on the same port number was refused")
	}
	if sc.matches(ctx, mustURL(t, "https://flip.example/")) {
		t.Error("an ordinary site was refused")
	}
	web := selfScope{host: "media.example.com", listenPort: 443, lookup: public}
	if web.matches(ctx, mustURL(t, "https://public.example/")) {
		t.Error("a server on port 443 must not refuse the whole web")
	}
}

func TestLookupAnswersAreReusedBriefly(t *testing.T) {
	var calls atomic.Int32
	lookup := cachedLookup(func(context.Context, string) ([]net.IP, error) {
		calls.Add(1)
		return []net.IP{net.ParseIP("203.0.113.9")}, nil
	})
	for i := 0; i < 5; i++ {
		if _, err := lookup(context.Background(), "public.example"); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("5 requests to one host made %d lookups, want 1", calls.Load())
	}
}

func TestFramesInTheirOwnProcessGetTheSameCheck(t *testing.T) {
	type sent struct {
		Method    string `json:"method"`
		SessionID string `json:"sessionId"`
	}
	got := make(chan sent, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		attach, _ := json.Marshal(map[string]any{
			"method": "Target.attachedToTarget",
			"params": map[string]any{"sessionId": "CHILD", "waitingForDebugger": true},
		})
		_ = ws.WriteText(attach)
		for i := 0; i < 4; i++ {
			raw, err := ws.ReadText()
			if err != nil {
				return
			}
			var msg sent
			_ = json.Unmarshal(raw, &msg)
			got <- msg
			if msg.Method == "Runtime.runIfWaitingForDebugger" {
				paused, _ := json.Marshal(map[string]any{
					"method": "Fetch.requestPaused", "sessionId": "CHILD",
					"params": map[string]any{"requestId": "R1", "resourceType": "Image", "request": map[string]any{"url": "http://127.0.0.1:9705/api/v1/settings"}},
				})
				_ = ws.WriteText(paused)
			}
		}
		_, _ = ws.ReadText()
	}))
	defer srv.Close()

	conn, err := DialLocalWS("ws"+strings.TrimPrefix(srv.URL, "http"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	bp := &browserProc{cdp: conn, pending: map[int64]chan cdpReply{}, done: make(chan struct{})}
	bp.guard.Store(&selfScope{host: "media.example.com:9705"})
	go bp.readCDPLoop()
	defer bp.close()

	want := []string{"Fetch.enable", "Target.setAutoAttach", "Runtime.runIfWaitingForDebugger", "Fetch.failRequest"}
	for _, method := range want {
		select {
		case msg := <-got:
			if msg.Method != method || msg.SessionID != "CHILD" {
				t.Fatalf("got %s on session %q, want %s on the child session", msg.Method, msg.SessionID, method)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("never saw %s for the child frame", method)
		}
	}
}

func TestAddressesThatDoNotParseAreStillJudgedByTheirHost(t *testing.T) {
	bp := &browserProc{}
	bp.guard.Store(&selfScope{host: "media.example.com:9705", cdpPort: "45111"})
	for raw, want := range map[string]bool{
		"http://%zz@127.0.0.1:9705/api/v1/settings":    true,
		"http://a:%zz@localhost:9705/api/v1/settings":  true,
		"http://127.0.0.1:9705/api/%zz":                true,
		"http://[::1]:9705/%":                          true,
		"http://x@127.0.0.1:45111/json/%zz":            true,
		"http://127.0.0.1:port/%zz":                    true,
		"https://%zz@example.com/logo.png":             false,
		"https://example.com/%zz?next=@127.0.0.1:9705": false,
		"data:text/html,%zz":                           false,
	} {
		if got := bp.requestBlocked(raw); got != want {
			t.Errorf("requestBlocked(%q) = %v, want %v", raw, got, want)
		}
	}
}
