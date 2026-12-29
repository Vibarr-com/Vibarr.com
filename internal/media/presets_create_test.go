package media

import (
	"context"
	"strings"
	"testing"
)

func TestNewProfileNeverReplacesAnExistingOne(t *testing.T) {
	long := strings.Repeat("Living Room ", 4)
	for _, names := range [][]string{
		{"Фильмы", "Сериалы", "电影"},
		{"Archive", "Archive", "archive!"},
		{long + "One", long + "Two"},
	} {
		dbm := openPresetDB(t)
		ctx := context.Background()
		saved := map[string]string{}
		for _, name := range names {
			p, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: name, VideoCodec: "hevc"})
			if err != nil {
				t.Fatalf("create %q: %v", name, err)
			}
			saved[p.ID] = p.Name
		}
		stored := LoadCustomPresets(ctx, dbm)
		if len(stored) != len(names) {
			t.Fatalf("creating %q stored %d profiles, want %d", names, len(stored), len(names))
		}
		for i, p := range stored {
			if p.Name != strings.TrimSpace(names[i]) || saved[p.ID] != p.Name {
				t.Fatalf("profile %d is %q (%s), want %q", i, p.Name, p.ID, names[i])
			}
		}
	}
}

func TestEditingAProfileKeepsItsID(t *testing.T) {
	dbm := openPresetDB(t)
	ctx := context.Background()
	p, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: "Archive", VideoCodec: "hevc"})
	if err != nil {
		t.Fatal(err)
	}
	p.Name = "Renamed"
	if _, err := SaveCustomPreset(ctx, dbm, p); err != nil {
		t.Fatal(err)
	}
	stored := LoadCustomPresets(ctx, dbm)
	if len(stored) != 1 || stored[0].ID != p.ID || stored[0].Name != "Renamed" {
		t.Fatalf("stored = %+v", stored)
	}
}
