package iptv

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestExportListsEveryChannelTheAppShows(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	const perPlaylist = 1500
	var ids []int64
	for _, name := range []string{"a", "b", "off"} {
		pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: name, URL: "http://127.0.0.1/" + name + ".m3u"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, pl.ID)
	}
	if err := svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for p, id := range ids {
			for i := 0; i < perPlaylist; i++ {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO iptv_channels (playlist_id, name, tvg_id, stream_url, enabled, missing_since, sort_order, updated_at) VALUES (?, ?, ?, 'http://127.0.0.1/x.ts', 1, '', ?, '')`,
					id, fmt.Sprintf("Ch %d-%d", p, i), fmt.Sprintf("p%d-%d.tv", p, i), i); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE iptv_playlists SET enabled = 0 WHERE id = ?`, ids[2])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const shown = 2 * perPlaylist
	if err := svc.db.WriteCache(ctx, func(tx *sql.Tx) error {
		for i := 0; i < shown; i++ {
			for k := 0; k < 4; k++ {
				st := testNow.Add(time.Duration(k) * time.Hour)
				if _, err := tx.ExecContext(ctx, `INSERT INTO iptv_epg_programs (source_id, channel_tvg_id, title, start_utc, end_utc) VALUES (1, ?, ?, ?, ?)`,
					fmt.Sprintf("p%d-%d.tv", i/perPlaylist, i%perPlaylist), fmt.Sprintf("Show %d", k), st.Format(tsFormat), st.Add(time.Hour).Format(tsFormat)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	m3u, err := svc.ExportCleanedM3U(ctx, "http://tv.example", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(m3u, "#EXTINF"); n != shown {
		t.Errorf("the playlist lists %d channels, want %d", n, shown)
	}
	raw, err := svc.ExportCleanedXMLTV(ctx)
	if err != nil {
		t.Fatal(err)
	}
	guide := string(raw)
	if n := strings.Count(guide, "<channel "); n != shown {
		t.Errorf("the guide lists %d channels, want %d", n, shown)
	}
	if n := strings.Count(guide, "<programme "); n != shown*4 {
		t.Errorf("the guide lists %d programmes, want all %d", n, shown*4)
	}
	if strings.Contains(m3u, "Ch 2-") || strings.Contains(guide, "p2-") {
		t.Error("channels of a switched-off playlist are exported")
	}
}
