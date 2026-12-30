package requests

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
)

const OptionsNamespace = "requests"

var (
	ErrNotPending       = errors.New("request is not pending")
	ErrNotFound         = errors.New("request not found")
	ErrDuplicateRequest = errors.New("an open request for this title already exists")
	ErrQuotaExceeded    = errors.New("weekly request quota reached")
	ErrTooManyPending   = errors.New("too many pending requests for this account")
	ErrAlreadyInLibrary = errors.New("This title is already in the library.")
	ErrEmptyOptPatch    = errors.New("no request options specified")
	ErrTitleTooLong     = errors.New("title is too long (300 characters at most)")
	ErrNotesTooLong     = errors.New("notes are too long (2000 characters at most)")
)

type OverrideRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	MediaType   string `json:"media_type"` // any | movie | tv
	Role        string `json:"role"`       // any | member | owner
	AutoApprove *bool  `json:"auto_approve,omitempty"`
	ProfileID   string `json:"profile_id,omitempty"`
}

type OverrideDecision struct {
	AutoApprove       bool   `json:"auto_approve"`
	ProfileID         string `json:"profile_id"`
	ProfileOverridden bool   `json:"-"`
	MatchedRuleName   string `json:"matched_rule_name,omitempty"`
}

type Options struct {
	DefaultWeeklyQuota  int            `json:"default_weekly_quota"`   // 0..100, default 5 (0 = unlimited)
	AutoApproveMembers  bool           `json:"auto_approve_members"`   // default false (kids are NEVER auto-approved)
	DefaultMovieProfile string         `json:"default_movie_profile"`  // decision.BuiltinProfiles ID, default "any"
	Add4KSlotOnApprove  bool           `json:"add_4k_slot_on_approve"` // default false
	AutoAddOnApprove    bool           `json:"auto_add_on_approve"`    // default true
	AllowTVAllSeasons   bool           `json:"allow_tv_all_seasons"`   // default true (entire show)
	AllowTVSeasons      bool           `json:"allow_tv_seasons"`       // default true (select seasons)
	AllowTVEpisodes     bool           `json:"allow_tv_episodes"`      // default true (single episodes)
	OverrideRules       []OverrideRule `json:"override_rules"`         // ordered conditional rules (max 20)
	OverrideProfile     string         `json:"-"`                      // matched rule profile applied on auto-approve (movies and TV)
}

type OptionsPatch struct {
	DefaultWeeklyQuota  *int            `json:"default_weekly_quota"`
	AutoApproveMembers  *bool           `json:"auto_approve_members"`
	DefaultMovieProfile *string         `json:"default_movie_profile"`
	Add4KSlotOnApprove  *bool           `json:"add_4k_slot_on_approve"`
	AutoAddOnApprove    *bool           `json:"auto_add_on_approve"`
	AllowTVAllSeasons   *bool           `json:"allow_tv_all_seasons"`
	AllowTVSeasons      *bool           `json:"allow_tv_seasons"`
	AllowTVEpisodes     *bool           `json:"allow_tv_episodes"`
	OverrideRules       *[]OverrideRule `json:"override_rules"`
}

func DefaultOptions() Options {
	return Options{
		DefaultWeeklyQuota:  5,
		AutoApproveMembers:  false,
		DefaultMovieProfile: decision.DefaultProfileID,
		Add4KSlotOnApprove:  false,
		AutoAddOnApprove:    true,
		AllowTVAllSeasons:   true,
		AllowTVSeasons:      true,
		AllowTVEpisodes:     true,
		OverrideRules:       []OverrideRule{},
	}
}

// EvaluateOverrides applies the first matching enabled override rule while preserving fail-closed
// permissions (owners always auto-approve; child-safe profiles never auto-approve).
func EvaluateOverrides(opts Options, role string, isOwner, userAutoApprove bool, mediaType string) OverrideDecision {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	rl := strings.ToLower(strings.TrimSpace(role))
	dec := OverrideDecision{
		AutoApprove: CanAutoApprove(rl, isOwner, userAutoApprove, opts),
		ProfileID:   opts.DefaultMovieProfile,
	}
	if dec.ProfileID == "" {
		dec.ProfileID = decision.DefaultProfileID
	}
	for _, rule := range opts.OverrideRules {
		if !rule.Enabled {
			continue
		}
		if rule.MediaType != "" && rule.MediaType != "any" && rule.MediaType != mt {
			continue
		}
		if rule.Role != "" && rule.Role != "any" {
			if rule.Role == "owner" && !isOwner {
				continue
			}
			if rule.Role == "member" && (isOwner || rl != "member") {
				continue
			}
		}
		dec.MatchedRuleName = rule.Name
		if rule.ProfileID != "" {
			dec.ProfileID = rule.ProfileID
			dec.ProfileOverridden = true
		}
		if rule.AutoApprove != nil && !isOwner && rl == "member" {
			dec.AutoApprove = *rule.AutoApprove
		}
		break
	}
	if rl == "kid" {
		dec.AutoApprove = false
	}
	if isOwner {
		dec.AutoApprove = true
	}
	return dec
}

// CanAutoApprove is the household base rule EvaluateOverrides starts from: owners always
// auto-approve; kids never do; members do when per-user auto_approve or auto_approve_members is on.
// Request submission goes through EvaluateRequestSubmission, which also applies override rules.
func CanAutoApprove(role string, isOwner, userAutoApprove bool, opts Options) bool {
	if isOwner {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(role), "member") && (userAutoApprove || opts.AutoApproveMembers)
}

// Options reads persisted household request options from settings (namespace='requests').
func (s *Service) Options(ctx context.Context) (Options, error) {
	opts := DefaultOptions()
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT key, value_json FROM settings WHERE namespace = ?", OptionsNamespace)
	if err != nil {
		return opts, err
	}
	raw := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			_ = rows.Close()
			return opts, err
		}
		raw[k] = v
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return opts, err
	}
	_ = rows.Close()

	if v, ok := raw["default_weekly_quota"]; ok {
		var n int
		if json.Unmarshal([]byte(v), &n) == nil && n >= 0 && n <= 100 {
			opts.DefaultWeeklyQuota = n
		}
	}
	if v, ok := raw["auto_approve_members"]; ok {
		var b bool
		if json.Unmarshal([]byte(v), &b) == nil {
			opts.AutoApproveMembers = b
		}
	}
	if v, ok := raw["default_movie_profile"]; ok {
		var p string
		if json.Unmarshal([]byte(v), &p) == nil {
			if _, found := decision.Resolve(ctx, s.db, p); found {
				opts.DefaultMovieProfile = p
			}
		}
	}
	if v, ok := raw["add_4k_slot_on_approve"]; ok {
		var b bool
		if json.Unmarshal([]byte(v), &b) == nil {
			opts.Add4KSlotOnApprove = b
		}
	}
	if v, ok := raw["auto_add_on_approve"]; ok {
		var b bool
		if json.Unmarshal([]byte(v), &b) == nil {
			opts.AutoAddOnApprove = b
		}
	}
	if v, ok := raw["allow_tv_all_seasons"]; ok {
		var b bool
		if json.Unmarshal([]byte(v), &b) == nil {
			opts.AllowTVAllSeasons = b
		}
	}
	if v, ok := raw["allow_tv_seasons"]; ok {
		var b bool
		if json.Unmarshal([]byte(v), &b) == nil {
			opts.AllowTVSeasons = b
		}
	}
	if v, ok := raw["allow_tv_episodes"]; ok {
		var b bool
		if json.Unmarshal([]byte(v), &b) == nil {
			opts.AllowTVEpisodes = b
		}
	}
	if v, ok := raw["override_rules"]; ok {
		var rules []OverrideRule
		if json.Unmarshal([]byte(v), &rules) == nil {
			opts.OverrideRules = rules
		}
	}
	if opts.OverrideRules == nil {
		opts.OverrideRules = []OverrideRule{}
	}
	return opts, nil
}

// SaveOptions validates and upserts owner-provided household request defaults.
func (s *Service) SaveOptions(ctx context.Context, p OptionsPatch) (Options, error) {
	if p.DefaultWeeklyQuota == nil && p.AutoApproveMembers == nil &&
		p.DefaultMovieProfile == nil && p.Add4KSlotOnApprove == nil && p.AutoAddOnApprove == nil &&
		p.AllowTVAllSeasons == nil && p.AllowTVSeasons == nil && p.AllowTVEpisodes == nil && p.OverrideRules == nil {
		return Options{}, ErrEmptyOptPatch
	}

	cur, err := s.Options(ctx)
	if err != nil {
		return Options{}, err
	}
	nextAll := cur.AllowTVAllSeasons
	nextSea := cur.AllowTVSeasons
	nextEp := cur.AllowTVEpisodes
	if p.AllowTVAllSeasons != nil {
		nextAll = *p.AllowTVAllSeasons
	}
	if p.AllowTVSeasons != nil {
		nextSea = *p.AllowTVSeasons
	}
	if p.AllowTVEpisodes != nil {
		nextEp = *p.AllowTVEpisodes
	}
	if !nextAll && !nextSea && !nextEp {
		return Options{}, errors.New("at least one TV request scope (entire show, seasons, or episodes) must remain enabled")
	}

	updates := map[string]any{}
	if p.DefaultWeeklyQuota != nil {
		if *p.DefaultWeeklyQuota < 0 || *p.DefaultWeeklyQuota > 100 {
			return Options{}, errors.New("default_weekly_quota must be between 0 and 100")
		}
		updates["default_weekly_quota"] = *p.DefaultWeeklyQuota
	}
	if p.AutoApproveMembers != nil {
		updates["auto_approve_members"] = *p.AutoApproveMembers
	}
	if p.DefaultMovieProfile != nil {
		prof := strings.TrimSpace(*p.DefaultMovieProfile)
		if _, ok := decision.Resolve(ctx, s.db, prof); !ok {
			return Options{}, fmt.Errorf("unknown default_movie_profile %q", prof)
		}
		updates["default_movie_profile"] = prof
	}
	if p.Add4KSlotOnApprove != nil {
		updates["add_4k_slot_on_approve"] = *p.Add4KSlotOnApprove
	}
	if p.AutoAddOnApprove != nil {
		updates["auto_add_on_approve"] = *p.AutoAddOnApprove
	}
	if p.AllowTVAllSeasons != nil {
		updates["allow_tv_all_seasons"] = *p.AllowTVAllSeasons
	}
	if p.AllowTVSeasons != nil {
		updates["allow_tv_seasons"] = *p.AllowTVSeasons
	}
	if p.AllowTVEpisodes != nil {
		updates["allow_tv_episodes"] = *p.AllowTVEpisodes
	}
	if p.OverrideRules != nil {
		if len(*p.OverrideRules) > 20 {
			return Options{}, errors.New("at most 20 request override rules are allowed")
		}
		cleaned := make([]OverrideRule, 0, len(*p.OverrideRules))
		for i, r := range *p.OverrideRules {
			name := strings.TrimSpace(r.Name)
			if name == "" {
				name = fmt.Sprintf("Rule %d", i+1)
			}
			if len(name) > 80 {
				name = name[:80]
			}
			id := strings.TrimSpace(r.ID)
			if id == "" {
				id = fmt.Sprintf("rule_%d", i+1)
			}
			mt := strings.ToLower(strings.TrimSpace(r.MediaType))
			if mt != "movie" && mt != "tv" {
				mt = "any"
			}
			rl := strings.ToLower(strings.TrimSpace(r.Role))
			if rl != "member" && rl != "owner" {
				rl = "any"
			}
			prof := strings.TrimSpace(r.ProfileID)
			if prof != "" {
				if _, ok := decision.Resolve(ctx, s.db, prof); !ok {
					return Options{}, fmt.Errorf("override rule %q references unknown profile %q", name, prof)
				}
			}
			cleaned = append(cleaned, OverrideRule{
				ID:          id,
				Name:        name,
				Enabled:     r.Enabled,
				MediaType:   mt,
				Role:        rl,
				AutoApprove: r.AutoApprove,
				ProfileID:   prof,
			})
		}
		updates["override_rules"] = cleaned
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for k, v := range updates {
			b, _ := json.Marshal(v)
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
					"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
				OptionsNamespace, k, string(b), now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return Options{}, err
	}

	return s.Options(ctx)
}
