package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestPlaylistItemFollowsReplacedFile(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	cat := seedPlaylistsAndSubtitlesCatalog(t, h)

	rec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"Keepers"}`)
	var pl UserPlaylistDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &pl); err != nil || pl.ID == 0 {
		t.Fatalf("create playlist = %d %s", rec.Code, rec.Body.String())
	}
	path := fmt.Sprintf("/api/v1/playlists/%d", pl.ID)
	add := h.call(h.mem1Token, http.MethodPost, path+"/items", fmt.Sprintf(
		`{"items":[{"media_type":"tv","title_id":%d,"rel_path":%q},{"media_type":"movie","title_id":%d,"rel_path":%q}]}`,
		cat.sitcomTitleID, cat.sitcomEp1Rel, cat.oldMovieID, cat.oldMovieRel))
	if add.Code != http.StatusCreated {
		t.Fatalf("add items = %d %s", add.Code, add.Body.String())
	}

	const newEpisode, newMovie = "TV/Replaced/episode.mp4", "Movies/Replaced/movie.mp4"
	if err := h.s.db.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE episodes SET file_path = ? WHERE id = ?", newEpisode, cat.sitcomEp1ID); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE slots SET file_path = ? WHERE title_id = ?", newMovie, cat.oldMovieID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{cat.sitcomEp1Rel, cat.oldMovieRel} {
		if err := os.Remove(filepath.Join(cat.mediaDir, filepath.FromSlash(rel))); err != nil {
			t.Fatal(err)
		}
	}

	// Viewers share one library list until the library changes, or for up to a minute.
	h.s.invalidateWatchIndex()
	rec = h.call(h.mem1Token, http.MethodGet, path, "")
	var got UserPlaylistDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Items) != 2 {
		t.Fatalf("playlist = %d %s", rec.Code, rec.Body.String())
	}
	if ep := got.Items[0]; ep.RelPath != newEpisode || ep.EpisodeID != cat.sitcomEp1ID || ep.SeasonNumber != 1 || ep.EpisodeNumber != 1 {
		t.Errorf("episode = %q id %d S%dE%d, want %q id %d S1E1", ep.RelPath, ep.EpisodeID, ep.SeasonNumber, ep.EpisodeNumber, newEpisode, cat.sitcomEp1ID)
	}
	if mv := got.Items[1]; mv.RelPath != newMovie {
		t.Errorf("movie path = %q, want %q", mv.RelPath, newMovie)
	}
}
