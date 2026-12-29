package hunt

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const sampleNZBFile = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="sample.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">sample@example.invalid</segment></segments></file></nzb>`

const sampleTorrentFile = "d8:announce22:http://tracker.invalid/4:infod6:lengthi1e4:name6:sample12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaaee"

var releaseFiles *httptest.Server

// TestMain starts the server the tests' release links point at: an indexer that hands out a
// small valid release file for every link.
func TestMain(m *testing.M) {
	releaseFiles = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/torrent/") {
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = io.WriteString(w, sampleTorrentFile)
			return
		}
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = io.WriteString(w, sampleNZBFile)
	}))
	code := m.Run()
	releaseFiles.Close()
	os.Exit(code)
}

// nzbLink and torrentLink return a link on the test indexer; rest keeps each link distinct.
func nzbLink(rest string) string { return releaseFiles.URL + "/nzb/" + strings.TrimLeft(rest, "/") }

func torrentLink(rest string) string {
	return releaseFiles.URL + "/torrent/" + strings.TrimLeft(rest, "/")
}
