package desktopbrowser

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type sentCommand struct {
	ID     int64          `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

// fakeBrowser returns a session wired to a stand-in for Chromium that first raises the given events,
// then reports every command it receives and answers all of them except page input.
func fakeBrowser(t *testing.T, events ...map[string]any) (*browserProc, <-chan sentCommand) {
	t.Helper()
	got := make(chan sentCommand, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := UpgradeWS(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		for _, ev := range events {
			raw, _ := json.Marshal(ev)
			if ws.WriteText(raw) != nil {
				return
			}
		}
		for {
			raw, err := ws.ReadText()
			if err != nil {
				return
			}
			var cmd sentCommand
			if json.Unmarshal(raw, &cmd) != nil {
				continue
			}
			got <- cmd
			if strings.HasPrefix(cmd.Method, "Input.") {
				continue
			}
			reply, _ := json.Marshal(map[string]any{"id": cmd.ID, "result": map[string]any{}})
			_ = ws.WriteText(reply)
		}
	}))
	t.Cleanup(srv.Close)
	conn, err := DialLocalWS("ws"+strings.TrimPrefix(srv.URL, "http"), 2*time.Second)
	if err != nil {
		t.Fatalf("DialLocalWS: %v", err)
	}
	bp := &browserProc{cdp: conn, pending: map[int64]chan cdpReply{}, done: make(chan struct{})}
	t.Cleanup(bp.close)
	go bp.readCDPLoop()
	return bp, got
}

func waitForCommand(t *testing.T, got <-chan sentCommand, method string, limit time.Duration) sentCommand {
	t.Helper()
	deadline := time.After(limit)
	for {
		select {
		case cmd := <-got:
			if cmd.Method == method {
				return cmd
			}
		case <-deadline:
			t.Fatalf("%s was not sent within %s", method, limit)
		}
	}
}

func TestLeavingAPageWithUnsavedChangesIsAllowed(t *testing.T) {
	for kind, want := range map[string]bool{"beforeunload": true, "alert": false, "confirm": false, "prompt": false} {
		_, got := fakeBrowser(t, map[string]any{
			"method": "Page.javascriptDialogOpening",
			"params": map[string]any{"type": kind, "message": ""},
		})
		cmd := waitForCommand(t, got, "Page.handleJavaScriptDialog", 5*time.Second)
		if cmd.Params["accept"] != want {
			t.Errorf("%s dialog answered with accept=%v, want %v", kind, cmd.Params["accept"], want)
		}
	}
}

// connectOwner attaches a browser window to the session the way the web page does.
func connectOwner(t *testing.T, bp *browserProc, stillAuthorized func() bool) *WSConn {
	t.Helper()
	m := NewManager(t.TempDir())
	m.active = bp
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeWSWithAuth(w, r, "", stillAuthorized)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(m.Shutdown)
	ws, err := DialLocalWS("ws"+strings.TrimPrefix(srv.URL, "http"), 2*time.Second)
	if err != nil {
		t.Fatalf("DialLocalWS: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	return ws
}

func sendAll(t *testing.T, ws *WSConn, messages ...string) {
	t.Helper()
	for _, msg := range messages {
		if err := ws.WriteText([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestToolbarWorksWhileThePageIgnoresInput(t *testing.T) {
	bp, got := fakeBrowser(t)
	ws := connectOwner(t, bp, nil)
	sendAll(t, ws,
		`{"type":"mouse","action":"move","x":1,"y":1}`,
		`{"type":"mouse","action":"down","x":1,"y":1}`,
		`{"type":"mouse","action":"up","x":1,"y":1}`,
		`{"type":"mouse","action":"wheel","x":1,"y":1,"deltaY":40}`,
		`{"type":"key","action":"down","key":"a","text":"a"}`,
		`{"type":"key","action":"up","key":"a"}`,
		`{"type":"paste","text":"hello"}`,
		`{"type":"navigate","url":"https://example.com/"}`,
	)
	var input []string
	deadline := time.After(3 * time.Second)
	for {
		select {
		case cmd := <-got:
			if strings.HasPrefix(cmd.Method, "Input.") {
				kind, _ := cmd.Params["type"].(string)
				input = append(input, kind)
			}
			if cmd.Method != "Page.navigate" {
				continue
			}
		case <-deadline:
			t.Fatalf("the new address was never opened; input sent: %q", input)
		}
		break
	}
	if want := "mouseMoved mousePressed mouseReleased mouseWheel keyDown keyUp "; strings.Join(input, " ") != want {
		t.Errorf("input order = %q, want %q", strings.Join(input, " "), want)
	}
}

func TestMovingTheMouseDoesNotRepeatTheSignInCheck(t *testing.T) {
	bp, got := fakeBrowser(t)
	var checks atomic.Int32
	ws := connectOwner(t, bp, func() bool { checks.Add(1); return true })
	start := time.Now()
	for range 100 {
		sendAll(t, ws, `{"type":"mouse","action":"move","x":1,"y":1}`)
	}
	for range 100 {
		waitForCommand(t, got, "Input.dispatchMouseEvent", 5*time.Second)
	}
	limit := 2 + int32(time.Since(start)/time.Second)
	if n := checks.Load(); n < 1 || n > limit {
		t.Errorf("sign-in checked %d times for 100 mouse moves, want 1 to %d", n, limit)
	}
}

func TestRevokedOwnerIsCutOffOnTheNextCheck(t *testing.T) {
	bp, got := fakeBrowser(t)
	var revoked atomic.Bool
	ws := connectOwner(t, bp, func() bool { return !revoked.Load() })
	sendAll(t, ws, `{"type":"mouse","action":"move","x":1,"y":1}`)
	waitForCommand(t, got, "Input.dispatchMouseEvent", 5*time.Second)
	revoked.Store(true)
	time.Sleep(authRecheckEvery + 50*time.Millisecond)
	sendAll(t, ws, `{"type":"navigate","url":"https://example.com/"}`)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case cmd := <-got:
			if cmd.Method == "Page.navigate" {
				t.Fatal("a revoked owner could still open a page")
			}
			if cmd.Method == "Page.stopScreencast" && bp.paused.Load() {
				return
			}
		case <-deadline:
			t.Fatal("the revoked connection was left open")
		}
	}
}

func TestDraggingTellsThePageWhichButtonIsHeld(t *testing.T) {
	bp, got := fakeBrowser(t)
	ws := connectOwner(t, bp, nil)
	for _, tc := range []struct {
		message, button string
		buttons         float64
	}{
		{`{"type":"mouse","action":"move","x":1,"y":1,"button":"left","buttons":1}`, "left", 1},
		{`{"type":"mouse","action":"move","x":2,"y":2,"button":"right","buttons":2}`, "right", 2},
		{`{"type":"mouse","action":"move","x":3,"y":3,"button":"middle","buttons":4}`, "middle", 4},
		{`{"type":"mouse","action":"move","x":4,"y":4,"button":"left","buttons":9}`, "left", 1},
	} {
		sendAll(t, ws, tc.message)
		cmd := waitForCommand(t, got, "Input.dispatchMouseEvent", 5*time.Second)
		if cmd.Params["type"] != "mouseMoved" || cmd.Params["button"] != tc.button || cmd.Params["buttons"] != tc.buttons {
			t.Errorf("%s reached the page as %v", tc.message, cmd.Params)
		}
	}
	sendAll(t, ws, `{"type":"mouse","action":"move","x":5,"y":5,"button":"none","buttons":0}`)
	cmd := waitForCommand(t, got, "Input.dispatchMouseEvent", 5*time.Second)
	if _, held := cmd.Params["button"]; held {
		t.Errorf("a plain move reached the page with a button: %v", cmd.Params)
	}
}
