package iptv

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestExportCleanedXMLTVGivesEveryChannelAGuideUnderTheCap(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	ctx := context.Background()
	svc := NewService(dbm, dir)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Test", URL: "http://127.0.0.1/pl.m3u"})
	if err != nil {
		t.Fatal(err)
	}
	// 300 channels with 60 programmes each: more than the export carries in total.
	const channels, perChannel = 300, 60
	nowStr := time.Now().UTC().Format(tsFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 1; i <= channels; i++ {
			fav := 0
			if i == channels {
				fav = 1
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO iptv_channels (playlist_id, name, tvg_id, stream_url, enabled, is_favorite, missing_since, updated_at)
				 VALUES (?, ?, ?, ?, 1, ?, '', ?)`,
				pl.ID, fmt.Sprintf("Channel %03d", i), fmt.Sprintf("ch%03d.tv", i), fmt.Sprintf("http://127.0.0.1/%d.ts", i), fav, nowStr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-30 * time.Minute)
	if err := dbm.WriteCache(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO iptv_epg_programs (source_id, channel_tvg_id, title, start_utc, end_utc) VALUES (1, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := 1; i <= channels; i++ {
			// Latest first, so the export has to pick the soonest itself.
			for k := perChannel - 1; k >= 0; k-- {
				st := base.Add(time.Duration(k) * 45 * time.Minute)
				if _, err := stmt.ExecContext(ctx, fmt.Sprintf("ch%03d.tv", i), fmt.Sprintf("Show %03d-%02d", i, k), st.Format(tsFormat), st.Add(45*time.Minute).Format(tsFormat)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := svc.ExportCleanedXMLTV(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	if listed := strings.Count(out, "<channel "); listed != channels {
		t.Fatalf("channels listed = %d, want %d", listed, channels)
	}
	for i := 1; i <= channels; i++ {
		// Programme 00 is on air now, 01 is next.
		for k := 0; k <= 1; k++ {
			if !strings.Contains(out, fmt.Sprintf("<title>Show %03d-%02d</title>", i, k)) {
				t.Fatalf("channel %03d is listed but its guide lacks programme %02d (now and next)", i, k)
			}
		}
	}
	if total := strings.Count(out, "<programme "); total > 10000 || total < 9000 {
		t.Fatalf("programmes = %d, want the 10,000 allowance used and not passed", total)
	}
}

func TestExportCleanedXMLTVReportsAReadFailure(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if raw, err := svc.ExportCleanedXMLTV(ctx); err == nil {
		t.Fatalf("a guide that could not be read was answered as an empty guide (%d bytes) instead of an error", len(raw))
	}
}

func TestExportCleanedXMLTVSpendsAShortShareOnWhatIsStillToCome(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	ctx := context.Background()
	svc := NewService(dbm, dir)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Test", URL: "http://127.0.0.1/pl.m3u"})
	if err != nil {
		t.Fatal(err)
	}
	// 300 channels share the allowance, about 33 programmes each; each has 23 that are already over.
	const channels, perChannel = 300, 60
	nowStr := time.Now().UTC().Format(tsFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 1; i <= channels; i++ {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO iptv_channels (playlist_id, name, tvg_id, stream_url, enabled, is_favorite, missing_since, updated_at)
				 VALUES (?, ?, ?, ?, 1, 0, '', ?)`,
				pl.ID, fmt.Sprintf("Channel %03d", i), fmt.Sprintf("ch%03d.tv", i), fmt.Sprintf("http://127.0.0.1/%d.ts", i), nowStr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-115 * time.Minute)
	if err := dbm.WriteCache(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO iptv_epg_programs (source_id, channel_tvg_id, title, start_utc, end_utc) VALUES (1, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := 1; i <= channels; i++ {
			for k := 0; k < perChannel; k++ {
				st := base.Add(time.Duration(k) * 5 * time.Minute)
				if _, err := stmt.ExecContext(ctx, fmt.Sprintf("ch%03d.tv", i), fmt.Sprintf("Show %03d-%02d", i, k), st.Format(tsFormat), st.Add(5*time.Minute).Format(tsFormat)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := svc.ExportCleanedXMLTV(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	for i := 1; i <= channels; i++ {
		// Programme 23 is on air now; 50 starts more than two hours from now.
		for _, k := range []int{23, 24, 50} {
			if !strings.Contains(out, fmt.Sprintf("<title>Show %03d-%02d</title>", i, k)) {
				t.Fatalf("channel %03d: its share went to programmes that are over, programme %02d is missing", i, k)
			}
		}
	}
}
