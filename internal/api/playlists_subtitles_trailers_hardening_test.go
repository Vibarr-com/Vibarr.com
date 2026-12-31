package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/subtext"
)

func TestUploadedSubtitleStripsNestedScriptTags(t *testing.T) {
	for _, cue := range []string{
		"<scr<script>ipt>alert(1)</scr</script>ipt>Hello",
		"<scr{\\i1}ipt>alert(1)</scr{\\i1}ipt>Hello",
	} {
		srt := "1\n00:00:01,000 --> 00:00:02,000\n" + cue + "\n"
		vtt, err := sanitizeAndNormalizeUploadedSubtitle([]byte(srt))
		if err != nil {
			t.Fatalf("%q: %v", cue, err)
		}
		low := strings.ToLower(vtt)
		if strings.Contains(low, "<script") || strings.Contains(low, "</script") {
			t.Errorf("script tag survived subtitle cleanup of %q: %q", cue, vtt)
		}
		if !strings.Contains(vtt, "Hello") {
			t.Errorf("cue text lost for %q: %q", cue, vtt)
		}
	}
}

// Players honour a style block only before the first cue; later the same line is dialogue.
func TestUploadedSubtitleStripsHiddenStyleBlock(t *testing.T) {
	raw := "WEBVTT\n\n<scr{\\i1}ipt>STYLE\n::cue { color: red }\n\n1\n00:00:01.000 --> 00:00:02.000\nHello\n"
	vtt, err := sanitizeAndNormalizeUploadedSubtitle([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(vtt, "STYLE") || strings.Contains(vtt, "::cue") {
		t.Errorf("style block survived subtitle cleanup: %q", vtt)
	}
	if !strings.Contains(vtt, "Hello") {
		t.Errorf("cue text lost: %q", vtt)
	}
}

func TestUploadedSubtitleDeeplyNestedMarkupIsRefusedOrHarmless(t *testing.T) {
	head := "1\n00:00:01,000 --> 00:00:02,000\n"
	for _, cue := range []string{
		strings.Repeat("<scr", 2000) + "<script>" + strings.Repeat("ipt>", 2000) + "Hello",
		strings.Repeat("{\\", 50) + "i1" + strings.Repeat("}", 50) + "Hello",
	} {
		if vtt, err := sanitizeAndNormalizeUploadedSubtitle([]byte(head + cue + "\n")); err == nil && (strings.Contains(vtt, "<") || strings.Contains(vtt, "{\\")) {
			t.Errorf("deeply nested markup left live tags behind: %.80q", vtt)
		}
	}
}

func TestUploadedSubtitleStaysCleanWhenShifted(t *testing.T) {
	srt := "1\n00:00:01,000 --> 00:00:02,000\n<scr{\\{\\i1}i1}ipt>alert(1)</scr{\\{\\i1}i1}ipt>Hello\n"
	vtt, err := sanitizeAndNormalizeUploadedSubtitle([]byte(srt))
	if err != nil {
		t.Fatal(err)
	}
	shifted := strings.ToLower(subtext.RenderVTT(vtt, 500))
	if strings.Contains(shifted, "<script") || strings.Contains(shifted, "</script") {
		t.Errorf("script tag appears once the stored track is shifted: %q", shifted)
	}
	if !strings.Contains(shifted, "hello") {
		t.Errorf("cue text lost: %q", shifted)
	}
}

func TestTrailerLookupHonorsBlockedGenres(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	ctx := context.Background()

	fakeTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"key":"dQw4w9WgXcQ","name":"Trailer","site":"YouTube","type":"Trailer","official":true}]}`))
	}))
	defer fakeTMDB.Close()
	origBase := trailerTMDBAPIBase
	origClient := trailerHTTPClient
	trailerTMDBAPIBase = fakeTMDB.URL
	trailerHTTPClient = fakeTMDB.Client()
	t.Cleanup(func() {
		trailerTMDBAPIBase = origBase
		trailerHTTPClient = origClient
	})

	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE users SET prefs_json = '{"blocked_genres":["horror"]}' WHERE id = ?`, h.member2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.seedTMDBCache("showcase:movie:7103:en-US", "showcase", map[string]any{
		"tmdb_id":    7103,
		"media_type": "movie",
		"title":      "Haunted Cabin",
		"genres":     []string{"Horror"},
	})

	if rec := h.call(h.mem2Token, http.MethodGet, "/api/v1/discover/movie/7103/trailer", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("restricted profile trailer = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := h.call(h.mem1Token, http.MethodGet, "/api/v1/discover/movie/7103/trailer", ""); rec.Code != http.StatusOK {
		t.Fatalf("unrestricted member trailer = %d %s, want 200", rec.Code, rec.Body.String())
	}
	// A cached trailer must not bypass the restriction either.
	if rec := h.call(h.mem2Token, http.MethodGet, "/api/v1/discover/movie/7103/trailer", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("restricted profile cached trailer = %d, want 403", rec.Code)
	}
}

func TestPlaylistItemRejectsOversizedPath(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)

	rec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"Long Paths"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create playlist = %d %s", rec.Code, rec.Body.String())
	}
	var pl UserPlaylistDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &pl); err != nil {
		t.Fatal(err)
	}
	long := "Movies/" + strings.Repeat("a", 5000) + ".mkv"
	add := h.call(h.mem1Token, http.MethodPost, fmt.Sprintf("/api/v1/playlists/%d/items", pl.ID), fmt.Sprintf(`{"rel_path":%q}`, long))
	if add.Code != http.StatusBadRequest {
		t.Fatalf("oversized rel_path = %d, want 400", add.Code)
	}
	var stored int
	if err := h.s.db.ReadMain().QueryRow("SELECT COUNT(*) FROM user_playlist_items WHERE playlist_id = ?", pl.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("oversized path was stored (%d rows)", stored)
	}
}
