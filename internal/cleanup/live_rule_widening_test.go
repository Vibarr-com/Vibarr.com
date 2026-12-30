package cleanup_test

import (
	"context"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestClearingFilterOnLiveRuleNeedsConfirmation(t *testing.T) {
	_, svc, _, _ := setupCleanupEnv(t)
	ctx := context.Background()
	empty := ""
	live := false

	for name, clear := range map[string]cleanup.UpdateRuleInput{
		"profiles":    {MatchProfilesCSV: &empty},
		"resolutions": {MatchResolutionsCSV: &empty},
	} {
		rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{Name: "scoped " + name, MatchProfilesCSV: "anime-1080p", MatchResolutionsCSV: "720p"})
		if err != nil {
			t.Fatalf("%s: CreateRule: %v", name, err)
		}
		// A rule still in dry-run can be widened freely.
		if _, err := svc.UpdateRule(ctx, rule.ID, clear); err != nil {
			t.Fatalf("%s: widening a dry-run rule: %v", name, err)
		}
		restore := "anime-1080p"
		restoreRes := "720p"
		if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{MatchProfilesCSV: &restore, MatchResolutionsCSV: &restoreRes, DryRun: &live, ConfirmLive: true}); err != nil {
			t.Fatalf("%s: going live: %v", name, err)
		}

		if _, err := svc.UpdateRule(ctx, rule.ID, clear); !errors.Is(err, cleanup.ErrConfirmRequired) {
			t.Fatalf("%s: clearing the filter of a live rule must need confirmation, got %v", name, err)
		}
		got, err := svc.GetRule(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.MatchProfilesCSV != "anime-1080p" || got.MatchResolutionsCSV != "720p" {
			t.Fatalf("%s: refused update changed the rule: %+v", name, got)
		}

		clear.ConfirmLive = true
		if _, err := svc.UpdateRule(ctx, rule.ID, clear); err != nil {
			t.Fatalf("%s: confirmed widening: %v", name, err)
		}
	}
}
