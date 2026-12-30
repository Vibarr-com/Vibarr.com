package mcp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestMCPKidRequestEnforcesAllowlistAndProfileValidation(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	authSvc := auth.NewService(dbm, 24)
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	kidRow, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "kiddo",
		Password: "KidPassword123!",
		Role:     "kid",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.AddKidsAllowlist(ctx, kidRow.ID, "movie", 862, "Toy Story", 1995, "", owner.ID); err != nil {
		t.Fatal(err)
	}

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	ixSvc := indexers.NewService(dbm, movSvc)

	h := NewHandler(Deps{
		DB:       dbm,
		Auth:     authSvc,
		Movies:   movSvc,
		TV:       tvSvc,
		Requests: requests.NewService(dbm, movSvc, tvSvc),
		Sports:   sports.NewService(dbm, ixSvc, dlSvc),
		MemberRequestsEnabled: func(context.Context) bool {
			return true
		},
	})

	ownerUser := &auth.User{ID: owner.ID, Username: owner.Username, Role: "owner", Scopes: []string{auth.ScopeAdmin}}
	kidUser := &auth.User{ID: kidRow.ID, Username: kidRow.Username, Role: "kid", Scopes: []string{auth.ScopeRead, auth.ScopeMCPWrite}}

	// 1. Kid requesting a title NOT on their allowlist must be refused.
	blocked := callTool(t, h, kidUser, "requests_create", `{"media_type":"movie","tmdb_id":550,"title":"Fight Club","year":1999}`)
	if !mcpRespIsErr(blocked) {
		t.Fatalf("expected kid request for non-allowlisted title to be refused, got %+v", blocked)
	}
	if !strings.Contains(strings.ToLower(mcpRespText(blocked)), "allowlist") {
		t.Fatalf("expected allowlist error for kid request, got %q", mcpRespText(blocked))
	}

	// 2. Kid requesting without a tmdb_id must also be refused.
	noID := callTool(t, h, kidUser, "requests_create", `{"media_type":"movie","title":"Unlisted Movie","year":2024}`)
	if !mcpRespIsErr(noID) {
		t.Fatalf("expected kid request without tmdb_id to be refused, got %+v", noID)
	}

	// 3. Kid requesting their allowlisted title must succeed.
	allowed := callTool(t, h, kidUser, "requests_create", `{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`)
	if mcpRespIsErr(allowed) {
		t.Fatalf("expected allowlisted kid request to succeed, got %+v", allowed)
	}

	// 4. Owner adding a movie with an unknown slot profile must be refused.
	badProf := callTool(t, h, ownerUser, "library_add_movie", `{"title":"Dune","year":2021,"tmdb_id":438631,"slots":[{"label":"4K","profile":"does-not-exist"}]}`)
	if !mcpRespIsErr(badProf) {
		t.Fatalf("expected unknown slot profile to be refused, got %+v", badProf)
	}
	if !strings.Contains(strings.ToLower(mcpRespText(badProf)), "unknown profile") {
		t.Fatalf("expected unknown profile message, got %q", mcpRespText(badProf))
	}

	// 5. Owner creating a sports event with an unknown profile_id must be refused.
	badSport := callTool(t, h, ownerUser, "sports_event_create", `{"title":"Finals","league":"NBA","event_date":"2026-06-15","profile_id":"missing-profile"}`)
	if !mcpRespIsErr(badSport) {
		t.Fatalf("expected unknown sports profile_id to be refused, got %+v", badSport)
	}
	if !strings.Contains(strings.ToLower(mcpRespText(badSport)), "unknown profile") {
		t.Fatalf("expected unknown profile message for sports event, got %q", mcpRespText(badSport))
	}

	// 6. Kid calling system_status must only see counts for titles visible to them (not unallowed adult titles).
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Adult Movie", Year: 2024, TMDBID: 999111}); err != nil {
		t.Fatal(err)
	}
	statusOut := callTool(t, h, kidUser, "system_status", `{}`)
	if mcpRespIsErr(statusOut) {
		t.Fatalf("kid system_status failed: %+v", statusOut)
	}
	resMap, _ := statusOut["result"].(map[string]any)
	scMap, _ := resMap["structuredContent"].(map[string]any)
	if got := int(scMap["movie_count"].(float64)); got != 0 {
		t.Fatalf("expected kid system_status movie_count=0 (Adult Movie not allowlisted), got %d", got)
	}

	// 7. Owner adding a TV series via MCP library_add_series with an unknown profile must be refused,
	//    while a valid profile is persisted on the created series.
	badTV := callTool(t, h, ownerUser, "library_add_series", `{"title":"Severance","year":2022,"tmdb_id":95396,"profile":"no-such-tv-profile"}`)
	if !mcpRespIsErr(badTV) || !strings.Contains(strings.ToLower(mcpRespText(badTV)), "unknown profile") {
		t.Fatalf("expected unknown profile error on library_add_series, got %+v", badTV)
	}
	goodTV := callTool(t, h, ownerUser, "library_add_series", `{"title":"Severance","year":2022,"tmdb_id":95396,"profile":"2160p-dv-remux"}`)
	if mcpRespIsErr(goodTV) {
		t.Fatalf("expected valid profile on library_add_series to succeed, got %+v", goodTV)
	}
	tvRes, _ := goodTV["result"].(map[string]any)
	tvSC, _ := tvRes["structuredContent"].(map[string]any)
	tvObj, _ := tvSC["series"].(map[string]any)
	if tvObj["profile"] != "2160p-dv-remux" {
		t.Fatalf("expected persisted series profile 2160p-dv-remux, got %v", tvObj["profile"])
	}
}

func mcpRespIsErr(out map[string]any) bool {
	if out["error"] != nil {
		return true
	}
	res, _ := out["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	return isErr
}

func mcpRespText(out map[string]any) string {
	if e, ok := out["error"].(map[string]any); ok {
		s, _ := e["message"].(string)
		return s
	}
	res, _ := out["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	first, _ := content[0].(map[string]any)
	s, _ := first["text"].(string)
	return s
}
