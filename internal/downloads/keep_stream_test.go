package downloads_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/torrent"
)

type closedGate struct{}

var errGateClosed = errors.New("the VPN is down")

func (closedGate) CheckTorrent(context.Context, string, string) error { return errGateClosed }

func TestKeptTorrentStreamIsRecordedOnce(t *testing.T) {
	svc, dbm, _ := builtInTorrentService(t, "both")
	ctx := context.Background()
	content := bytes.Repeat([]byte("piece"), 8000)
	data, hash := singleFileTorrent(t, "Moon.2009.mkv", content)
	mi, err := torrent.ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	var titleID, slotID int64
	if err := dbm.Main.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Moon', 2009, 't', 't') RETURNING id").Scan(&titleID); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRow("INSERT INTO slots (title_id, label, created_at, updated_at) VALUES (?, '1080p', 't', 't') RETURNING id", titleID).Scan(&slotID); err != nil {
		t.Fatal(err)
	}
	in := downloads.KeptStream{TitleID: titleID, Movie: true, ReleaseTitle: "Moon.2009.1080p.WEB-DL.H264-GRP"}
	keep := func() (int64, error) {
		return svc.KeepTorrentStream(ctx, in, mi, func(i int) ([]byte, bool) { return content[:mi.PieceSize(0)], i == 0 })
	}
	refused := func(want error) {
		t.Helper()
		if _, err := keep(); !errors.Is(err, want) {
			t.Fatalf("keep = %v, want %v", err, want)
		}
		if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM downloads"); n != 0 {
			t.Fatalf("a refused stream left %d download records", n)
		}
		if _, err := svc.BuiltInTorrent(ctx).Get(hash); err == nil {
			t.Fatal("a refused stream was added to the torrent client")
		}
	}

	cfg := svc.TorrentSettings(ctx)
	cfg.Enabled = false
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	refused(torrent.ErrDisabled)
	cfg.Enabled = true
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	svc.SetTorrentGate(closedGate{})
	refused(errGateClosed)
	svc.SetTorrentGate(nil)
	if _, err := dbm.Main.Exec("INSERT INTO release_blocklist (release_title, created_at) VALUES (?, 't')", in.ReleaseTitle); err != nil {
		t.Fatal(err)
	}
	refused(downloads.ErrReleaseBlocklisted)
	if _, err := dbm.Main.Exec("DELETE FROM release_blocklist"); err != nil {
		t.Fatal(err)
	}

	id, err := keep()
	if err != nil {
		t.Fatal(err)
	}
	d, err := svc.GetDownload(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if d.ExternalID != hash || d.SlotID != slotID || d.TitleID == nil || *d.TitleID != titleID || d.ClientID == nil || d.State != "grabbed" {
		t.Fatalf("download record: %+v", d)
	}
	if st, err := svc.BuiltInTorrent(ctx).Get(hash); err != nil || st.DoneBytes != mi.PieceSize(0) {
		t.Fatalf("the pieces already streamed were not reused: %+v %v", st, err)
	}
	if n := enabledCount(t, dbm, "SELECT COUNT(*) FROM slots WHERE status = 'grabbed'"); n != 1 {
		t.Fatal("the movie is still missing, so it would be downloaded a second time")
	}
	if again, err := keep(); err != nil || again != id {
		t.Fatalf("keeping it twice = %d %v, want download %d", again, err, id)
	}
}
