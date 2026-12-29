package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/logring"
)

func streamLogsOnce(t *testing.T, srv *Server, lastEventID string, during func()) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/stream", nil).WithContext(ctx)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if during != nil {
			time.Sleep(100 * time.Millisecond)
			during()
		}
	}()
	srv.handleSystemLogsStream(rec, req)
	<-done
	return rec.Body.String()
}

func TestLogStreamReplaysWhenLastEventIDIsFromAnEarlierRun(t *testing.T) {
	srv, _, _, _ := newWatchIndexTestServer(t)
	srv.logs = logring.New(100)
	srv.logs.Append("info", "test", "boot-line-one", nil)
	srv.logs.Append("info", "test", "boot-line-two", nil)

	body := streamLogsOnce(t, srv, "4000", func() {
		srv.logs.Append("info", "test", "line-after-reconnect", nil)
	})
	for _, want := range []string{"boot-line-one", "boot-line-two", "line-after-reconnect"} {
		if !strings.Contains(body, want) {
			t.Errorf("stream is missing %q after a reconnect with an id from an earlier run:\n%s", want, body)
		}
	}
}

func TestLogStreamResumeSkipsLinesAlreadySent(t *testing.T) {
	srv, _, _, _ := newWatchIndexTestServer(t)
	srv.logs = logring.New(100)
	first := srv.logs.Append("info", "test", "already-sent-line", nil)
	srv.logs.Append("info", "test", "missed-line", nil)

	body := streamLogsOnce(t, srv, strconv.FormatInt(first.Seq, 10), func() {
		srv.logs.Append("info", "test", "new-line", nil)
	})
	if strings.Contains(body, "already-sent-line") {
		t.Errorf("resume replayed a line the client already has:\n%s", body)
	}
	for _, want := range []string{"missed-line", "new-line"} {
		if !strings.Contains(body, want) {
			t.Errorf("resume is missing %q:\n%s", want, body)
		}
	}
}

func TestLogStreamResumeAfterClearKeepsNewLines(t *testing.T) {
	srv, _, _, _ := newWatchIndexTestServer(t)
	srv.logs = logring.New(100)
	last := srv.logs.Append("info", "test", "cleared-line", nil)
	srv.logs.Clear()

	body := streamLogsOnce(t, srv, strconv.FormatInt(last.Seq, 10), func() {
		srv.logs.Append("info", "test", "line-after-clear", nil)
	})
	if strings.Contains(body, "cleared-line") || !strings.Contains(body, "line-after-clear") {
		t.Errorf("unexpected stream after clear:\n%s", body)
	}
}
