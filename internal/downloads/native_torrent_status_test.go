package downloads

import (
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/torrent"
)

// The queue shows only what follows " - " beside the state word, so the reason a torrent is not
// moving has to sit there.
func TestBuiltInTorrentStatusPutsTheReasonWhereTheQueueShowsIt(t *testing.T) {
	detail := func(st torrent.TorrentStatus) string {
		_, status := builtInTorrentState(st)
		_, after, ok := strings.Cut(status, " - ")
		if !ok {
			return ""
		}
		return after
	}
	cases := []struct {
		name string
		st   torrent.TorrentStatus
		want string
	}{
		{"no peers", torrent.TorrentStatus{State: "downloading", TotalBytes: 100}, "0 peers (0 seeds)"},
		{"peers", torrent.TorrentStatus{State: "downloading", TotalBytes: 100, Peers: 4, Seeds: 3}, "4 peers (3 seeds)"},
		{"magnet without metadata", torrent.TorrentStatus{State: "metadata"}, "Fetching metadata, 0 peers"},
		{"vpn down", torrent.TorrentStatus{State: "downloading", TotalBytes: 100, VPNBlocked: true}, "Waiting for the VPN"},
		{"vpn down before metadata", torrent.TorrentStatus{State: "metadata", VPNBlocked: true}, "Waiting for the VPN"},
		{"paused", torrent.TorrentStatus{State: "paused", TotalBytes: 100}, "0 peers (0 seeds)"},
		{"finished", torrent.TorrentStatus{State: "seeding", TotalBytes: 100, DoneBytes: 100, Complete: true}, ""},
	}
	for _, c := range cases {
		if got := detail(c.st); got != c.want {
			t.Errorf("%s: detail = %q, want %q", c.name, got, c.want)
		}
	}
	if state, status := builtInTorrentState(torrent.TorrentStatus{State: "error", Error: "could not write the file", TotalBytes: 100}); state != "error" || status != "could not write the file" {
		t.Errorf("error = %q %q, want the plain error text", state, status)
	}
}
