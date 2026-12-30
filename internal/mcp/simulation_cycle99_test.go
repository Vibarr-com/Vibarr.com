package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCycle99MCPLibraryAddMovieTMDBIDAndSearchWildcardsKidFilter(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	reqSvc := requests.NewService(dbm, movSvc, tvSvc)
	blSvc := blacklist.NewService(dbm)

	// Allowlist a single title for the kid user after seeding 30 matching movies.
	var kidAllowedID int64
	h := NewHandler(Deps{
		DB:        dbm,
		Movies:    movSvc,
		TV:        tvSvc,
		Requests:  reqSvc,
		Blacklist: blSvc,
		VisibleTitleIDs: func(_ context.Context, u *auth.User) map[int64]bool {
			if u != nil && u.Role == "kid" {
				return map[int64]bool{kidAllowedID: true}
			}
			return nil
		},
	})

	owner := &auth.User{ID: 1, Username: "admin", Role: "owner", Scopes: []string{auth.ScopeAdmin}}
	member := &auth.User{ID: 2, Username: "alice", Role: "member", Scopes: []string{auth.ScopeRead, auth.ScopeMCPWrite}}
	kid := &auth.User{ID: 3, Username: "kiddo", Role: "kid", Scopes: []string{auth.ScopeRead}}

	// 1. Owner adds movie with tmdb_id via MCP library_add_movie
	out := callTool(t, h, owner, "library_add_movie", `{"title":"Dune","year":2021,"tmdb_id":438631}`)
	res, _ := out["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("library_add_movie failed: %+v", res)
	}
	sc, _ := res["structuredContent"].(map[string]any)
	movObj, _ := sc["movie"].(map[string]any)
	if int64(movObj["tmdb_id"].(float64)) != 438631 {
		t.Fatalf("expected tmdb_id=438631 preserved, got %+v", movObj)
	}

	// 2. Global blacklist by TMDB ID blocks member library_add_movie even under an alternate title
	if _, err := blSvc.Add(ctx, blacklist.AddInput{
		Scope: "global", MediaType: "movie", TMDBID: 999888, Title: "Blocked Original", Reason: "policy",
	}); err != nil {
		t.Fatalf("blacklist.Add: %v", err)
	}
	blOut := callTool(t, h, member, "library_add_movie", `{"title":"Alternate Title","year":2024,"tmdb_id":999888}`)
	blRes, _ := blOut["result"].(map[string]any)
	if isErr, _ := blRes["isError"].(bool); !isErr {
		t.Fatalf("expected TMDB-ID global blacklist to reject member library_add_movie, got %+v", blRes)
	}

	// 3. Seed 30 movies matching "Star" plus literal '%' and '_' titles
	for i := 1; i <= 30; i++ {
		m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
			Title: fmt.Sprintf("Star Quest %02d", i),
			Year:  2000 + i,
		})
		if err != nil {
			t.Fatalf("AddMovie %d: %v", i, err)
		}
		if i == 29 {
			kidAllowedID = m.ID
		}
	}
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "100% Wolf", Year: 2020}); err != nil {
		t.Fatalf("AddMovie 100%% Wolf: %v", err)
	}
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "1000 Ways", Year: 2014}); err != nil {
		t.Fatalf("AddMovie 1000 Ways: %v", err)
	}

	// 4. Kid search with default limit (25) must still find allowlisted movie #29 ("Star Quest 29")
	kidOut := callTool(t, h, kid, "library_search", `{"query":"Star","limit":5}`)
	kidRes, _ := kidOut["result"].(map[string]any)
	if isErr, _ := kidRes["isError"].(bool); isErr {
		t.Fatalf("kid library_search failed: %+v", kidRes)
	}
	kidBytes, _ := json.Marshal(kidRes["structuredContent"])
	var kidPayload struct {
		Items []struct {
			ID    int64 `json:"id"`
			Title any   `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal(kidBytes, &kidPayload); err != nil {
		t.Fatalf("unmarshal kid search: %v", err)
	}
	if len(kidPayload.Items) != 1 || kidPayload.Items[0].ID != kidAllowedID {
		t.Fatalf("expected kid search to return only allowlisted Star Quest 29 (id=%d), got %+v", kidAllowedID, kidPayload.Items)
	}

	// 5. Literal '%' search must match "100% Wolf" and NOT "1000 Ways"
	pctOut := callTool(t, h, owner, "library_search", `{"query":"100%"}`)
	pctRes, _ := pctOut["result"].(map[string]any)
	pctBytes, _ := json.Marshal(pctRes["structuredContent"])
	var pctPayload struct {
		Items []struct {
			Title struct {
				UntrustedText string `json:"untrusted_text"`
			} `json:"title"`
		} `json:"items"`
	}
	_ = json.Unmarshal(pctBytes, &pctPayload)
	if len(pctPayload.Items) != 1 || pctPayload.Items[0].Title.UntrustedText != "100% Wolf" {
		t.Fatalf("expected literal '100%%' search to match only '100%% Wolf', got %+v", pctPayload.Items)
	}
}
