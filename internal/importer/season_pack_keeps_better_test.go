package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ownEpisode puts an episode with the given recorded quality and a subtitle in the library.
func (h *packHarness) ownEpisode(t *testing.T, ep, quality string) (video, sub string) {
	t.Helper()
	rel := "TV/Show/Season 01/Show - S01E" + ep + ".mkv"
	video = filepath.Join(h.mediaDir, filepath.FromSlash(rel))
	sub = strings.TrimSuffix(video, ".mkv") + ".en.srt"
	if err := os.MkdirAll(filepath.Dir(video), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(video, []byte("own copy "+ep), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sub, []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = 11, measured_quality = ? WHERE title_id = ? AND episode_number = CAST(? AS INTEGER)",
			rel, quality, h.titleID, ep)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return video, sub
}

func (h *packHarness) quality(t *testing.T, ep int) string {
	t.Helper()
	var q string
	if err := h.dbm.Main.QueryRow("SELECT measured_quality FROM episodes WHERE title_id = ? AND episode_number = ?", h.titleID, ep).Scan(&q); err != nil {
		t.Fatal(err)
	}
	return q
}

// The staged pack is 1080p WEB-DL.
func TestSeasonPackReplacesOnlyWorseLibraryEpisodes(t *testing.T) {
	for _, tc := range []struct {
		name, quality string
		replaced      bool
	}{
		{"higher resolution stays", `{"resolution":"2160p","source":"web-dl"}`, false},
		{"better source stays", `{"resolution":"1080p","source":"remux"}`, false},
		{"same quality stays", `{"resolution":"1080p","source":"web-dl"}`, false},
		{"unknown quality stays", ``, false},
		{"unknown source stays", `{"resolution":"1080p","source":"unknown"}`, false},
		{"lower resolution is upgraded", `{"resolution":"720p","source":"bluray"}`, true},
		{"worse source is upgraded", `{"resolution":"1080p","source":"hdtv"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPackHarness(t, 3)
			video, sub := h.ownEpisode(t, "01", tc.quality)
			res, err := h.imp.ImportOne(context.Background(), h.itemID, h.packDir)
			if err != nil || res.Status != "imported" || res.LeftBehind != 0 {
				t.Fatalf("import: %+v err=%v", res, err)
			}
			if got := h.available(t); len(got) != 3 {
				t.Fatalf("the missing episodes should be imported, got %v", got)
			}
			body, err := os.ReadFile(video)
			if err != nil {
				t.Fatal(err)
			}
			if replaced := string(body) != "own copy 01"; replaced != tc.replaced {
				t.Fatalf("library file replaced = %v, want %v", replaced, tc.replaced)
			}
			if tc.replaced {
				return
			}
			if got := h.quality(t, 1); got != tc.quality {
				t.Fatalf("recorded quality of a kept file changed to %q", got)
			}
			if _, err := os.Stat(sub); err != nil {
				t.Fatalf("the subtitle of a kept file must stay: %v", err)
			}
		})
	}
}

func TestSeasonPackWithNothingBetterChangesNothing(t *testing.T) {
	h := newPackHarness(t, 3)
	var videos []string
	for _, ep := range []string{"01", "02", "03"} {
		v, _ := h.ownEpisode(t, ep, `{"resolution":"2160p","source":"remux"}`)
		videos = append(videos, v)
	}
	res, err := h.imp.ImportOne(context.Background(), h.itemID, h.packDir)
	if err == nil || !strings.Contains(res.Reason, "already in the library") {
		t.Fatalf("the reason should say the library already has these episodes: %+v err=%v", res, err)
	}
	if st := h.state(t); st != "failed" {
		t.Fatalf("download state = %q, want failed", st)
	}
	if got := h.available(t); len(got) != 3 {
		t.Fatalf("episodes must stay available, got %v", got)
	}
	for _, v := range videos {
		if b, err := os.ReadFile(v); err != nil || !strings.HasPrefix(string(b), "own copy") {
			t.Fatalf("%s was changed: %v", v, err)
		}
	}
}

// A release picked for one episode may replace that episode at the same resolution, never at a lower one.
func TestSeasonPackPickedForAnEpisodeReplacesItAtTheSameResolution(t *testing.T) {
	for _, tc := range []struct {
		ep, quality string
		want        bool
	}{
		{"02", `{"resolution":"1080p","source":"bluray"}`, true},
		{"02", `{"resolution":"2160p","source":"web-dl"}`, false},
		// A search for the whole season is recorded under its first episode.
		{"01", `{"resolution":"1080p","source":"bluray"}`, false},
		{"01", `{"resolution":"720p","source":"bluray"}`, true},
	} {
		h := newPackHarness(t, 3)
		video, _ := h.ownEpisode(t, tc.ep, tc.quality)
		if err := h.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE downloads SET episode_id = (SELECT id FROM episodes WHERE title_id = ? AND episode_number = CAST(? AS INTEGER)) WHERE id = ?", h.titleID, tc.ep, h.itemID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		res, err := h.imp.ImportOne(context.Background(), h.itemID, h.packDir)
		if err != nil || res.Status != "imported" {
			t.Fatalf("import: %+v err=%v", res, err)
		}
		body, _ := os.ReadFile(video)
		if got := string(body) != "own copy "+tc.ep; got != tc.want {
			t.Errorf("episode %s %s: replaced = %v, want %v", tc.ep, tc.quality, got, tc.want)
		}
	}
}

func TestSeasonPackKeepsABetterEpisodeInAnotherLibraryFolder(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose func(root, video string) error
		kept bool
	}{
		{"file present", func(string, string) error { return nil }, true},
		{"drive not connected", func(root, _ string) error { return os.RemoveAll(filepath.Join(root, "TV")) }, true},
		{"file deleted", func(_, video string) error { return os.Remove(video) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) { testPackWithEpisodeInOtherFolder(t, tc.lose, tc.kept) })
	}
}

func testPackWithEpisodeInOtherFolder(t *testing.T, lose func(root, video string) error, kept bool) {
	t.Helper()
	h := newPackHarness(t, 3)
	video, _ := h.ownEpisode(t, "01", `{"resolution":"2160p","source":"remux"}`)
	other := t.TempDir()
	rel, err := filepath.Rel(h.mediaDir, video)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(other, rel)
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(video, moved); err != nil {
		t.Fatal(err)
	}
	rootID := strings.Repeat("b", 32)
	if err := h.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO library_roots (id, label, path, created_at, updated_at) VALUES (?, 'Second', ?, '', '')", rootID, other); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE episodes SET root_id = ? WHERE title_id = ? AND episode_number = 1", rootID, h.titleID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := lose(other, moved); err != nil {
		t.Fatal(err)
	}
	res, err := h.imp.ImportOne(context.Background(), h.itemID, h.packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("import: %+v err=%v", res, err)
	}
	if got := h.quality(t, 1); strings.Contains(got, "2160p") != kept {
		t.Fatalf("library copy in the other folder kept = %v, want %v: %s", !kept, kept, got)
	}
}
