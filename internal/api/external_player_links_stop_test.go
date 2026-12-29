package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type firstWriteHook struct {
	*httptest.ResponseRecorder
	hook func()
	done bool
}

func (w *firstWriteHook) Write(p []byte) (int, error) {
	if !w.done {
		w.done = true
		w.hook()
	}
	return w.ResponseRecorder.Write(p)
}

func TestExternalPlayerStreamShowsInNowPlayingAndObeysOwnerStop(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)

	mint := eh.doJSON(eh.memberCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{"path": eh.allowedRel})
	if mint.Code != http.StatusOK {
		t.Fatalf("mint = %d %s", mint.Code, mint.Body.String())
	}
	var links struct {
		StreamURL string `json:"stream_url"`
	}
	if err := json.Unmarshal(mint.Body.Bytes(), &links); err != nil {
		t.Fatal(err)
	}

	var liveKey string
	rec := &firstWriteHook{ResponseRecorder: httptest.NewRecorder()}
	rec.hook = func() {
		tr := eh.srv.watchTracker()
		tr.mu.Lock()
		defer tr.mu.Unlock()
		for _, st := range tr.streams {
			if st.userID == eh.member.ID {
				liveKey = st.directKey
			}
		}
	}
	eh.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+links.StreamURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("external-stream = %d %s", rec.Code, rec.Body.String())
	}
	if liveKey == "" {
		t.Fatal("a running external-player stream is not registered as an active stream, so the owner cannot see or stop it")
	}

	eh.srv.stopDirectKeyStreams(context.Background(), liveKey, true, "bedtime")
	again := httptest.NewRecorder()
	eh.h.ServeHTTP(again, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+links.StreamURL, nil))
	if again.Code != http.StatusForbidden {
		t.Fatalf("external-stream right after the owner stopped it = %d, want 403", again.Code)
	}
}
