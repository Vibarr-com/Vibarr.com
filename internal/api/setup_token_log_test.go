package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/logring"
)

// The one-time setup token is shown on the console of the machine running Vibarr only. It never
// reaches the Live Logs page, the log file or a remote log server.
func TestSetupTokenStaysOutOfStoredLogs(t *testing.T) {
	ring := logring.New(256)
	prevLog := slog.Default()
	slog.SetDefault(slog.New(logring.NewSlogHandler(nil, ring)))
	t.Cleanup(func() { slog.SetDefault(prevLog) })
	var console bytes.Buffer
	prevConsole := setupTokenConsole
	setupTokenConsole = &console
	t.Cleanup(func() { setupTokenConsole = prevConsole })

	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	tok := srv.SetupToken()
	if tok == "" {
		t.Fatal("no setup token on a fresh install")
	}
	sawNotice := false
	for _, e := range ring.List("debug", "", 0, 1000) {
		raw, _ := json.Marshal(e)
		line := string(raw)
		if strings.Contains(line, tok) {
			t.Fatalf("stored log entry holds the setup token: %q", line)
		}
		sawNotice = sawNotice || strings.Contains(strings.ToLower(e.Msg), "setup token")
	}
	if !sawNotice {
		t.Fatal("the stored logs do not say where to find the setup token")
	}
	if !strings.Contains(console.String(), tok) {
		t.Fatalf("the console does not show the setup token: %q", console.String())
	}
}
