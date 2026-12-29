package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWatchLibraryPagesSearchesAndKeepsAccessRules(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")
	ctx := context.Background()

	for i := 0; i < 230; i++ {
		rel := fmt.Sprintf("Movies/Local Film %03d (2001)/Local Film %03d (2001).mkv", i, i)
		if i == 229 {
			rel = "Movies/Needle Home Video (2003)/Needle Home Video (2003).mkv"
		}
		full := filepath.Join(h.mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	overview := strings.Repeat("A long plot summary that every title carries. ", 9)
	now := time.Now().UTC().Format(time.RFC3339)
	var pickedID, needleShowID int64
	if err := h.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 5000; i++ {
			title := fmt.Sprintf("Catalogue Movie %04d", i)
			if i == 4321 {
				title = "Zebra Needle Story"
			}
			if i == 1234 {
				title = "Catalogue \u00c9lite Squad"
			}
			var id int64
			if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, overview, poster_url, created_at, updated_at) VALUES ('movie', ?, ?, ?, '/img/p.jpg', ?, ?) RETURNING id",
				title, 1950+i%70, overview, now, now).Scan(&id); err != nil {
				return err
			}
			if i == 7 {
				pickedID = id
			}
		}
		for i := 0; i < 300; i++ {
			var id int64
			if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, overview, created_at, updated_at) VALUES ('tv', ?, 2015, ?, ?, ?) RETURNING id",
				fmt.Sprintf("Catalogue Show %03d", i), overview, now, now).Scan(&id); err != nil {
				return err
			}
			for e := 1; e <= 10; e++ {
				name := fmt.Sprintf("Chapter %d", e)
				if i == 150 && e == 4 {
					name = "The Needle Episode"
					needleShowID = id
				}
				if i == 151 && e == 2 {
					name = "\u00c9LITE again"
				}
				if _, err := tx.Exec("INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, ?, 'missing', ?, ?)",
					id, e, name, now, now); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{"delivery_mode": "ondemand"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH delivery_mode = %d %s", resp.StatusCode, raw)
	}

	type answer struct {
		size     int
		took     time.Duration
		alloc    uint64
		ids      []int64
		titles   []string
		years    []int
		episodes map[int64]int
		files    []string
		body     map[string]any
	}
	get := func(cookie *http.Cookie, query string) answer {
		t.Helper()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		resp, raw := h.doJSON(t, cookie, http.MethodGet, "/api/v1/player/library"+query, nil)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET player/library%s = %d %s", query, resp.StatusCode, raw)
		}
		a := answer{size: len(raw), took: took, alloc: after.TotalAlloc - before.TotalAlloc, body: decodeMap(t, raw), episodes: map[int64]int{}}
		cat, _ := a.body["ondemand_catalog"].([]any)
		for _, it := range cat {
			m := it.(map[string]any)
			id := int64(m["title_id"].(float64))
			a.ids = append(a.ids, id)
			a.titles = append(a.titles, m["title"].(string))
			a.years = append(a.years, int(m["year"].(float64)))
			eps, _ := m["episodes"].([]any)
			a.episodes[id] = len(eps)
		}
		files, _ := a.body["files"].([]any)
		for _, f := range files {
			a.files = append(a.files, f.(map[string]any)["rel_path"].(string))
		}
		return a
	}
	num := func(a answer, key string) int {
		t.Helper()
		v, ok := a.body[key].(float64)
		if !ok {
			t.Fatalf("answer has no %q: %v", key, a.body[key])
		}
		return int(v)
	}

	full := get(h.ownerCookie, "")
	if len(full.ids) != 0 || len(full.files) != 200 {
		t.Errorf("unpaged answer: %d titles, %d files; want no titles and the 200-file cap", len(full.ids), len(full.files))
	}
	if _, paged := full.body["has_more"]; paged {
		t.Fatal("the unpaged answer must keep its old shape")
	}

	first := get(h.ownerCookie, "?limit=120")
	t.Logf("5,300 titles: unpaged answer %d bytes in %s (%d bytes allocated); first page of 120: %d bytes in %s (%d bytes allocated)",
		full.size, full.took, full.alloc, first.size, first.took, first.alloc)
	if len(first.ids) != 120 || num(first, "ondemand_total") != 5300 || num(first, "files_titles_total") != 230 || first.body["has_more"] != true {
		t.Fatalf("first page: %d titles, totals %v/%v, has_more %v", len(first.ids), first.body["ondemand_total"], first.body["files_titles_total"], first.body["has_more"])
	}
	if len(first.files) != 120 {
		t.Fatalf("first page lists %d files, want 120 (one per title)", len(first.files))
	}

	seenTitles := map[int64]bool{}
	seenFiles := map[string]bool{}
	for offset := 0; ; offset += 500 {
		pg := get(h.ownerCookie, fmt.Sprintf("?limit=500&offset=%d", offset))
		for _, id := range pg.ids {
			if seenTitles[id] {
				t.Fatalf("title %d came twice", id)
			}
			seenTitles[id] = true
		}
		for _, f := range pg.files {
			seenFiles[f] = true
		}
		if pg.body["has_more"] != true {
			break
		}
		if offset > 6000 {
			t.Fatal("paging never ends")
		}
	}
	if len(seenTitles) != 5300 || len(seenFiles) != 230 {
		t.Fatalf("all pages together: %d titles and %d files, want 5300 and all 230 files", len(seenTitles), len(seenFiles))
	}

	found := get(h.ownerCookie, "?limit=120&q=NEEDLE")
	if len(found.ids) != 2 || num(found, "ondemand_total") != 2 || found.episodes[needleShowID] != 10 {
		t.Fatalf("search: titles %v, total %v, episodes of the matching show %d", found.titles, found.body["ondemand_total"], found.episodes[needleShowID])
	}
	if len(found.files) != 1 || !strings.Contains(found.files[0], "Needle Home Video") {
		t.Fatalf("search must find the file past the old 200-file cap, got %v", found.files)
	}
	if accent := get(h.ownerCookie, "?limit=120&q=%C3%A9lite"); len(accent.ids) != 2 || num(accent, "ondemand_total") != 2 {
		t.Fatalf("search must ignore case for accented letters too (a title and an episode name), got %v", accent.titles)
	}
	if wild := get(h.ownerCookie, "?limit=120&q=%25"); len(wild.ids) != 0 || len(wild.files) != 0 {
		t.Fatalf("a percent sign must be searched as text, got %d titles and %d files", len(wild.ids), len(wild.files))
	}

	if one := get(h.ownerCookie, fmt.Sprintf("?limit=120&title_id=%d", needleShowID)); len(one.ids) != 1 || one.ids[0] != needleShowID || one.episodes[needleShowID] != 10 || len(one.files) != 0 {
		t.Fatalf("title_id must return just that title, got %v and %d files", one.titles, len(one.files))
	}

	byYear := get(h.ownerCookie, "?limit=5&sort=year")
	for i := 1; i < len(byYear.years); i++ {
		if byYear.years[i] > byYear.years[i-1] {
			t.Fatalf("sort=year must list newest first, got %v", byYear.years)
		}
	}
	if len(byYear.years) != 5 || byYear.years[0] != 2019 {
		t.Fatalf("sort=year: %v", byYear.years)
	}
	if last := get(h.ownerCookie, "?limit=1&order=desc"); len(last.titles) != 1 || last.titles[0] != "Zebra Needle Story" {
		t.Fatalf("order=desc: %v", last.titles)
	}

	// Member without streaming rights: files only, no catalogue, paged or not.
	mem := get(h.memCookie, "?limit=120&q=needle")
	if len(mem.ids) != 0 || num(mem, "ondemand_total") != 0 || mem.body["can_stream_ondemand"] != false || len(mem.files) != 1 {
		t.Fatalf("member without streaming rights: %d titles, %d files", len(mem.ids), len(mem.files))
	}
	if mem.body["media_dir"] != "" {
		t.Fatalf("a member must not learn the media folder, got %v", mem.body["media_dir"])
	}

	// Child: only picked titles, never a file or title nobody picked.
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{"username": "kiddo", "password": "KidPassword7!", "role": "kid"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create kid = %d %s", resp.StatusCode, raw)
	}
	kidID := int64(decodeMap(t, raw)["id"].(float64))
	if resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", kidID), map[string]any{"can_stream_ondemand": true}); resp.StatusCode != http.StatusOK {
		t.Fatalf("grant kid streaming = %d %s", resp.StatusCode, raw)
	}
	if resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/title-allowlist", kidID), map[string]any{"title_id": pickedID}); resp.StatusCode >= 300 {
		t.Fatalf("pick a title for the kid = %d %s", resp.StatusCode, raw)
	}
	resp, raw = h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{"username": "kiddo", "password": "KidPassword7!"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("kid login = %d %s", resp.StatusCode, raw)
	}
	var kidCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "vibarr_session" {
			kidCookie = c
		}
	}
	kidWhole := get(kidCookie, "")
	kidPage := get(kidCookie, "?limit=120")
	if len(kidWhole.ids) != 0 {
		t.Fatalf("kid, unpaged: titles %v, want none", kidWhole.titles)
	}
	if len(kidPage.ids) != 1 || kidPage.ids[0] != pickedID || num(kidPage, "ondemand_total") != 1 || kidPage.body["has_more"] != false {
		t.Fatalf("kid, paged: titles %v total %v has_more %v", kidPage.titles, kidPage.body["ondemand_total"], kidPage.body["has_more"])
	}
	if len(kidPage.files) != 0 || num(kidPage, "files_titles_total") != 0 {
		t.Fatalf("kid sees files nobody picked: %v", kidPage.files)
	}
	if beyond := get(kidCookie, "?limit=120&offset=1"); len(beyond.ids) != 0 {
		t.Fatalf("kid, second page: %v", beyond.titles)
	}
	if peek := get(kidCookie, fmt.Sprintf("?limit=120&title_id=%d", needleShowID)); len(peek.ids) != 0 || len(peek.files) != 0 {
		t.Fatalf("kid reaches a title nobody picked by its id: %v", peek.titles)
	}
	if hunt := get(kidCookie, "?limit=120&q=needle"); len(hunt.ids) != 0 || len(hunt.files) != 0 || num(hunt, "ondemand_total") != 0 {
		t.Fatalf("kid search reaches titles nobody picked: %v %v", hunt.titles, hunt.files)
	}

	// Signed out: no catalogue at all.
	if resp, _ := h.doJSON(t, nil, http.MethodGet, "/api/v1/player/library?limit=120", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous paged library = %d, want 401", resp.StatusCode)
	}
}
