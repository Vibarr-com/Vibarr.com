package api_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/torrent"
)

// A .torrent file the settings page accepts (up to 1 MB) must reach the engine: base64 makes the
// request a third larger than the file.
func TestAddTorrentFileUpToThePageLimit(t *testing.T) {
	h := newNativeTorrentHousehold(t)
	if st, body := h.do(h.owner, "PUT", "/api/v1/downloads/torrent/settings", `{"enabled":true,"listen_port":0}`); st != http.StatusOK {
		t.Fatalf("save settings: %d %s", st, body)
	}
	const pieceLen = 16 << 10
	pieces := strings.Repeat("0123456789abcdefghij", 45000)
	data, err := torrent.Encode(map[string]any{
		"announce": "http://tracker.invalid/announce",
		"info":     map[string]any{"name": "Large.Listing.2024.mkv", "length": int64(45000 * pieceLen), "piece length": int64(pieceLen), "pieces": pieces},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 800<<10 || len(data) > 1<<20 {
		t.Fatalf("test torrent is %d bytes, want between 800 KiB and 1 MiB", len(data))
	}
	mi, err := torrent.ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	st, body := h.do(h.owner, "POST", "/api/v1/downloads/torrent/add", `{"torrent_base64":"`+base64.StdEncoding.EncodeToString(data)+`","title":"Large Listing"}`)
	if st != http.StatusCreated || !strings.Contains(body, mi.InfoHash.Hex()) {
		t.Fatalf("a %d byte .torrent file was not added: %d %s", len(data), st, body)
	}

	tooBig := base64.StdEncoding.EncodeToString(make([]byte, 3<<20))
	st, body = h.do(h.owner, "POST", "/api/v1/downloads/torrent/add", `{"torrent_base64":"`+tooBig+`"}`)
	if st != http.StatusRequestEntityTooLarge || !strings.Contains(body, "too large") {
		t.Fatalf("an oversized upload must be refused with a size message: %d %s", st, body)
	}
}
