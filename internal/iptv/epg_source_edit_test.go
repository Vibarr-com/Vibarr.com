package iptv

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestUpdateEPGSourceIsNotHalfSavedWhenOneWriteFails(t *testing.T) {
	// Each case makes one of the two writes of an edit fail.
	for _, failing := range []string{"time_offset_minutes", "name"} {
		t.Run(failing, func(t *testing.T) {
			dir := t.TempDir()
			dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dbm.Close() })
			ctx := context.Background()
			svc := NewService(dbm, dir)
			src, err := svc.CreateEPGSource(ctx, SourceInput{Name: "Guide A", URL: "http://127.0.0.1/a.xml"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := dbm.Main.Exec(`CREATE TRIGGER fail_write BEFORE UPDATE OF ` + failing + ` ON iptv_epg_sources
				WHEN NEW.` + failing + ` != OLD.` + failing + ` BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
				t.Fatal(err)
			}
			name, off := "Guide B", 60
			if _, err := svc.UpdateEPGSource(ctx, src.ID, SourcePatch{Name: &name, TimeOffsetMinutes: &off}); err == nil {
				t.Fatal("expected the edit to fail")
			}
			var gotName string
			var gotOff int
			if err := dbm.Main.QueryRow(`SELECT name, time_offset_minutes FROM iptv_epg_sources WHERE id = ?`, src.ID).Scan(&gotName, &gotOff); err != nil {
				t.Fatal(err)
			}
			if gotName != "Guide A" || gotOff != 0 {
				t.Fatalf("the edit answered an error but part of it was saved: name = %q, offset = %d", gotName, gotOff)
			}

			if _, err := dbm.Main.Exec(`DROP TRIGGER fail_write`); err != nil {
				t.Fatal(err)
			}
			got, err := svc.UpdateEPGSource(ctx, src.ID, SourcePatch{Name: &name, TimeOffsetMinutes: &off})
			if err != nil || got.Name != "Guide B" || got.TimeOffsetMinutes != 60 {
				t.Fatalf("edit after the failure = %+v, err = %v, want both changes saved", got, err)
			}
		})
	}
}

func TestUpdateEPGSourceUnknownIDWithOffset(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm, dir)
	off := 30
	_, withOffset := svc.UpdateEPGSource(context.Background(), 999, SourcePatch{TimeOffsetMinutes: &off})
	_, without := svc.UpdateEPGSource(context.Background(), 999, SourcePatch{})
	if withOffset == nil || without == nil || withOffset.Error() != without.Error() {
		t.Fatalf("unknown source: with offset %v, without %v, want the same error", withOffset, without)
	}
}
