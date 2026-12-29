package iptv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A playlist flooded with bare links fails with a plain message and leaves the saved channels alone.
func TestSyncPlaylistRefusesTooManyChannels(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	var body atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer up.Close()
	honest := "#EXTM3U\n#EXTINF:-1 tvg-id=\"a\",Alpha\nhttp://127.0.0.1/a.ts\n#EXTINF:-1 tvg-id=\"b\",Bravo\nhttp://127.0.0.1/b.ts\n"
	body.Store(honest)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", URL: up.URL + "/list.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	body.Store(honest + strings.Repeat("http://127.0.0.1/x\n", 250_000))
	_, err = svc.SyncPlaylist(ctx, pl.ID)
	var se *SyncError
	if !errors.As(err, &se) {
		t.Fatalf("a flooded playlist must fail the sync, got err=%v", err)
	}
	if !strings.Contains(se.Msg, "more than 250,000 channels") {
		t.Errorf("the message should name the limit, got %q", se.Msg)
	}
	got, err := svc.GetPlaylist(ctx, pl.ID)
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	if got.LastError != se.Msg || got.ChannelCount != 2 {
		t.Errorf("playlist should show the error and keep 2 channels, got error %q, count %d", got.LastError, got.ChannelCount)
	}

	body.Store(honest)
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("the honest list must sync again without a confirmation: %v", err)
	}
}

func TestParseM3UAcceptsListAtTheLimit(t *testing.T) {
	chans, err := ParseM3U(strings.NewReader(strings.Repeat("http://127.0.0.1/x\n", 250_000)))
	if err != nil || len(chans) != 250_000 {
		t.Fatalf("a list of exactly 250,000 channels must be read, got %d, err=%v", len(chans), err)
	}
}
