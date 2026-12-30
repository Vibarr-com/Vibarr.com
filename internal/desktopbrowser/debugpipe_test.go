package desktopbrowser

import (
	"bufio"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBuiltInBrowserOpensNoDebugPort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows still uses the port")
	}
	piped := false
	for _, a := range browserLaunchArgs(t.TempDir(), 1024, 640) {
		if strings.HasPrefix(a, "--remote-debugging-port") || strings.HasPrefix(a, "--remote-debugging-address") {
			t.Errorf("%s lets every local account drive the browser", a)
		}
		piped = piped || a == "--remote-debugging-pipe"
	}
	if !piped {
		t.Error("the browser was not told to take its commands over the private pipe")
	}
}

type pipeMessage struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
}

// fakePipeBrowser answers every command with reply and reports each command it received.
func fakePipeBrowser(t *testing.T, reply func(pipeMessage, func(any))) (*browserProc, <-chan pipeMessage) {
	t.Helper()
	link, childEnds, err := newCDPPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, out := childEnds[0], childEnds[1]
	t.Cleanup(func() { _ = in.Close(); _ = out.Close() })
	got := make(chan pipeMessage, 32)
	go func() {
		defer out.Close()
		send := func(v any) {
			raw, _ := json.Marshal(v)
			_, _ = out.Write(append(raw, 0))
		}
		br := bufio.NewReader(in)
		for {
			raw, err := br.ReadBytes(0)
			if err != nil {
				return
			}
			var msg pipeMessage
			if json.Unmarshal(raw[:len(raw)-1], &msg) != nil {
				return
			}
			got <- msg
			reply(msg, send)
		}
	}()
	bp := &browserProc{cdp: link, overPipe: true, pending: map[int64]chan cdpReply{}, done: make(chan struct{})}
	bp.guard.Store(&selfScope{host: "media.example.com:9705"})
	go bp.readCDPLoop()
	t.Cleanup(bp.close)
	return bp, got
}

func answerAttach(msg pipeMessage, send func(any)) {
	switch msg.Method {
	case "Target.getTargets":
		send(map[string]any{"id": msg.ID, "result": map[string]any{"targetInfos": []map[string]string{
			{"targetId": "W", "type": "service_worker"}, {"targetId": "P", "type": "page"},
		}}})
	case "Target.attachToTarget":
		send(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": "PAGE"}})
		send(map[string]any{"id": msg.ID, "result": map[string]any{"sessionId": "PAGE"}})
	default:
		send(map[string]any{"id": msg.ID, "sessionId": msg.SessionID, "result": map[string]any{}})
	}
}

func TestPipeCommandsReachThePageSession(t *testing.T) {
	bp, got := fakePipeBrowser(t, func(msg pipeMessage, send func(any)) {
		answerAttach(msg, send)
		if msg.Method == "Page.enable" {
			send(map[string]any{"method": "Page.javascriptDialogOpening", "sessionId": "PAGE", "params": map[string]any{"type": "alert"}})
		}
	})
	if err := bp.attachPage(); err != nil {
		t.Fatal(err)
	}
	if _, err := bp.cdpCall("Page.enable", nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ method, session string }{
		{"Target.getTargets", ""},
		{"Target.attachToTarget", ""},
		{"Page.enable", "PAGE"},
		{"Page.handleJavaScriptDialog", "PAGE"},
	} {
		select {
		case msg := <-got:
			if msg.Method != want.method || msg.SessionID != want.session {
				t.Fatalf("got %s on session %q, want %s on %q", msg.Method, msg.SessionID, want.method, want.session)
			}
			if msg.Method == "Target.attachToTarget" && !strings.Contains(string(msg.Params), `"targetId":"P"`) {
				t.Fatalf("attached to %s, want the page", msg.Params)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("never saw %s", want.method)
		}
	}
}

func TestPipeWaitsForASlowBrowser(t *testing.T) {
	bp, _ := fakePipeBrowser(t, func(msg pipeMessage, send func(any)) {
		if msg.Method == "Target.getTargets" {
			time.Sleep(7 * time.Second)
		}
		answerAttach(msg, send)
	})
	if err := bp.attachPage(); err != nil {
		t.Fatalf("a browser that took 7 seconds to start was given up on: %v", err)
	}
}

func TestPipeSessionEndsWhenItsPageIsGone(t *testing.T) {
	bp, _ := fakePipeBrowser(t, func(msg pipeMessage, send func(any)) {
		answerAttach(msg, send)
		if msg.Method == "Page.enable" {
			send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "OTHER"}})
			send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "PAGE"}})
		}
	})
	if err := bp.attachPage(); err != nil {
		t.Fatal(err)
	}
	_, _ = bp.cdpCall("Page.enable", nil)
	select {
	case <-bp.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the browser stayed open with no page in it")
	}
}

func TestPipeRefusesAnEndlessMessage(t *testing.T) {
	link, childEnds, err := newCDPPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	defer childEnds[0].Close()
	go func() {
		defer childEnds[1].Close()
		chunk := []byte(strings.Repeat("x", 1<<20))
		for i := 0; i < 20; i++ {
			if _, err := childEnds[1].Write(chunk); err != nil {
				return
			}
		}
	}()
	if _, err := link.ReadText(); err == nil || err == io.EOF {
		t.Fatalf("ReadText = %v, want a size error", err)
	}
}
