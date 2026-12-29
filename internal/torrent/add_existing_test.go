package torrent

import (
	"testing"
	"time"
)

// Adding the .torrent file for a magnet that is still waiting for its metadata must give the
// torrent its metadata instead of leaving it waiting.
func TestTorrentFileSuppliesMetadataForWaitingMagnet(t *testing.T) {
	files := testFiles()
	data, _ := buildTorrent(t, "From.File", files, 32<<10, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	e := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio = 0; c.DefaultSeedMinutes = 0 })
	st, err := e.AddMagnet("magnet:?xt=urn:btih:"+hash, AddOptions{Title: "From File"})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "metadata" {
		t.Fatalf("a new magnet should wait for metadata, got %q", st.State)
	}
	placeSeedFiles(t, e.save, hash, "From.File", files)
	st, err = e.AddTorrentBytes(data, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if st.TotalBytes != mi.TotalLength || st.State == "metadata" {
		t.Fatalf("the torrent file did not supply the metadata: state %q, %d bytes", st.State, st.TotalBytes)
	}
	if st.Title != "From File" {
		t.Fatalf("the title given with the magnet was lost: %q", st.Title)
	}
	waitFor(t, 10*time.Second, "the existing files to be verified", func() bool { return mustStatus(t, e, hash).State == "seeding" })
	checkFilesMatch(t, e.save, hash, "From.File", files)
}

func TestTorrentFileRevivesMagnetThatTimedOutOnMetadata(t *testing.T) {
	data, _ := buildTorrent(t, "Late.File", testFiles(), 32<<10, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	e := newTestEngine(t, nil)
	if _, err := e.AddMagnet("magnet:?xt=urn:btih:"+hash, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	tr := e.lookup(mi.InfoHash)
	tr.mu.Lock()
	tr.errMsg = metadataTimeoutMsg
	tr.mu.Unlock()
	e.reschedule()
	if s := mustStatus(t, e, hash); s.State != "error" {
		t.Fatalf("expected the magnet to show its metadata error, got %q", s.State)
	}
	st, err := e.AddTorrentBytes(data, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Error != "" || st.State != "downloading" {
		t.Fatalf("the torrent file should restart the failed magnet, got state %q error %q", st.State, st.Error)
	}
}
