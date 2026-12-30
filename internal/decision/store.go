package decision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	ProfilesNamespace = "intent_profiles"
	maxCustomProfiles = 50
)

var (
	ErrProfileNotFound = errors.New("profile not found")
	ErrBuiltinProfile  = errors.New("built-in profiles are read-only")
	ErrProfileExists   = errors.New("profile id already exists")
	ErrProfileInUse    = errors.New("profile is in use")

	profileSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)

	canonicalResOrder = []string{"2160p", "1080p", "720p", "480p"}
	validResSet       = map[string]bool{"2160p": true, "1080p": true, "720p": true, "480p": true}
	validSourceSet    = map[string]bool{"remux": true, "bluray": true, "web-dl": true, "webrip": true, "hdtv": true}
	validRejectFlags  = map[string]bool{
		"cam": true, "ts": true, "screener": true, "br_disk": true, "3d": true,
		"hardcoded_subs": true, "ai_upscale": true, "dv_no_fallback": true, "sample": true,
	}
	validLanguageSet = map[string]bool{
		"english": true, "german": true, "french": true, "spanish": true,
		"italian": true, "russian": true, "polish": true, "dutch": true,
		"portuguese": true, "hindi": true, "japanese": true, "korean": true,
		"chinese": true, "nordic": true, "multi": true, "dual": true,
	}
)

type ValidationError struct {
	Field string `json:"field"`
	Msg   string `json:"detail"`
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Msg)
}

type ProfilePatch struct {
	Name               *string   `json:"name"`
	Description        *string   `json:"description"`
	PreferredRes       *string   `json:"preferred_resolution"`
	AllowedRes         *[]string `json:"allowed_resolutions"`
	PreferredSources   *[]string `json:"preferred_sources"`
	PreferredProtocol  *string   `json:"preferred_protocol"`
	PreferHDR          *bool     `json:"prefer_hdr"`
	PreferAtmos        *bool     `json:"prefer_atmos"`
	PreferCompactCodec *bool     `json:"prefer_compact_codec"`
	AvoidHDX265        *bool     `json:"avoid_hd_x265"`
	MaxSizeGB          *float64  `json:"max_size_gb"`
	WantedLanguages    *[]string `json:"wanted_languages"`
	HardRejectFlags    *[]string `json:"hard_reject_flags"`
}

type Usage struct {
	Slots           int  `json:"slots"`
	TVSeries        int  `json:"tv_series"`
	SportsEvents    int  `json:"sports_events"`
	CleanupRules    int  `json:"cleanup_rules"`
	OverrideRules   int  `json:"override_rules"`
	RequestsDefault bool `json:"requests_default"`
	// CleanupRulesPaused counts live cleanup rules on the default profile that a forced delete set back to dry-run.
	CleanupRulesPaused int `json:"cleanup_rules_paused,omitempty"`
}

func (u Usage) InUse() bool {
	return u.Slots > 0 || u.TVSeries > 0 || u.SportsEvents > 0 || u.CleanupRules > 0 || u.OverrideRules > 0 || u.RequestsDefault
}

type Store struct {
	db *db.Manager
}

func NewStore(dbm *db.Manager) *Store {
	return &Store{db: dbm}
}

func isBuiltinID(id string) bool {
	low := strings.ToLower(strings.TrimSpace(id))
	for _, b := range BuiltinProfiles() {
		if strings.ToLower(b.ID) == low {
			return true
		}
	}
	return false
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Validate normalizes and validates a custom IntentProfile before persistence.
func Validate(p IntentProfile) (IntentProfile, error) {
	p.ID = strings.TrimSpace(p.ID)
	if !profileSlugRe.MatchString(p.ID) || strings.Contains(p.ID, "--") || strings.HasSuffix(p.ID, "-") {
		return IntentProfile{}, &ValidationError{
			Field: "id",
			Msg:   "id must be 2-41 lowercase letters, digits, or single hyphens (no leading/trailing hyphen)",
		}
	}
	if isBuiltinID(p.ID) {
		return IntentProfile{}, ErrBuiltinProfile
	}

	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 80 || hasControlChars(p.Name) {
		return IntentProfile{}, &ValidationError{
			Field: "name",
			Msg:   "name must be 1-80 printable characters",
		}
	}

	p.Description = strings.TrimSpace(p.Description)
	if utf8.RuneCountInString(p.Description) > 280 || hasControlChars(p.Description) {
		return IntentProfile{}, &ValidationError{
			Field: "description",
			Msg:   "description must be at most 280 printable characters",
		}
	}

	// AllowedRes: optional subset of {2160p, 1080p, 720p, 480p}, deduped in canonical order.
	// An empty list means "accept any resolution" so ranking preferences never lock out releases.
	resSeen := map[string]bool{}
	for _, r := range p.AllowedRes {
		norm := strings.ToLower(strings.TrimSpace(r))
		if !validResSet[norm] {
			return IntentProfile{}, &ValidationError{Field: "allowed_resolutions", Msg: fmt.Sprintf("invalid resolution %q", r)}
		}
		resSeen[norm] = true
	}
	allowedRes := make([]string, 0, len(resSeen))
	for _, r := range canonicalResOrder {
		if resSeen[r] {
			allowedRes = append(allowedRes, r)
		}
	}
	p.AllowedRes = allowedRes

	p.PreferredRes = strings.ToLower(strings.TrimSpace(p.PreferredRes))
	if p.PreferredRes != "" {
		if !validResSet[p.PreferredRes] {
			return IntentProfile{}, &ValidationError{Field: "preferred_resolution", Msg: fmt.Sprintf("invalid preferred resolution %q", p.PreferredRes)}
		}
		if len(resSeen) > 0 && !resSeen[p.PreferredRes] {
			return IntentProfile{}, &ValidationError{Field: "preferred_resolution", Msg: "preferred resolution must be included in allowed_resolutions"}
		}
	}

	// PreferredSources: <= 5 unique values from {remux, bluray, web-dl, webrip, hdtv}.
	srcSeen := map[string]bool{}
	prefSrc := make([]string, 0, len(p.PreferredSources))
	for _, s := range p.PreferredSources {
		norm := strings.ToLower(strings.TrimSpace(s))
		if !validSourceSet[norm] {
			return IntentProfile{}, &ValidationError{Field: "preferred_sources", Msg: fmt.Sprintf("invalid source %q", s)}
		}
		if !srcSeen[norm] {
			srcSeen[norm] = true
			prefSrc = append(prefSrc, norm)
		}
	}
	if len(prefSrc) > 5 {
		return IntentProfile{}, &ValidationError{Field: "preferred_sources", Msg: "at most 5 preferred sources allowed"}
	}
	p.PreferredSources = prefSrc

	// PreferredProtocol: "" | "any" | "usenet" | "torrent"
	pp := strings.ToLower(strings.TrimSpace(p.PreferredProtocol))
	switch pp {
	case "", "any":
		p.PreferredProtocol = ""
	case "usenet", "newznab":
		p.PreferredProtocol = "usenet"
	case "torrent", "torznab":
		p.PreferredProtocol = "torrent"
	default:
		return IntentProfile{}, &ValidationError{Field: "preferred_protocol", Msg: "preferred_protocol must be any, usenet, or torrent"}
	}

	// MaxSizeGB: 0 (unlimited) or 0.5..500, finite.
	if math.IsNaN(p.MaxSizeGB) || math.IsInf(p.MaxSizeGB, 0) || (p.MaxSizeGB != 0 && (p.MaxSizeGB < 0.5 || p.MaxSizeGB > 500)) {
		return IntentProfile{}, &ValidationError{Field: "max_size_gb", Msg: "max_size_gb must be 0 (unlimited) or between 0.5 and 500"}
	}

	// WantedLanguages: optional subset of validLanguageSet (<= 10).
	if len(p.WantedLanguages) > 0 {
		langSeen := map[string]bool{}
		cleanLangs := make([]string, 0, len(p.WantedLanguages))
		for _, l := range p.WantedLanguages {
			norm := strings.ToLower(strings.TrimSpace(l))
			if !validLanguageSet[norm] {
				return IntentProfile{}, &ValidationError{Field: "wanted_languages", Msg: fmt.Sprintf("invalid language %q", l)}
			}
			if !langSeen[norm] {
				langSeen[norm] = true
				cleanLangs = append(cleanLangs, norm)
			}
		}
		if len(cleanLangs) > 10 {
			return IntentProfile{}, &ValidationError{Field: "wanted_languages", Msg: "at most 10 wanted languages allowed"}
		}
		p.WantedLanguages = cleanLangs
	}

	// HardRejectFlags: subset of validRejectFlags; "sample" is always locked on.
	flagSeen := map[string]bool{}
	flags := make([]string, 0, len(p.HardRejectFlags)+1)
	for _, f := range p.HardRejectFlags {
		norm := strings.ToLower(strings.TrimSpace(f))
		if !validRejectFlags[norm] {
			return IntentProfile{}, &ValidationError{Field: "hard_reject_flags", Msg: fmt.Sprintf("invalid hard-reject flag %q", f)}
		}
		if !flagSeen[norm] {
			flagSeen[norm] = true
			flags = append(flags, norm)
		}
	}
	if !flagSeen["sample"] {
		flags = append(flags, "sample")
	}
	if !flagSeen["screener"] && len(p.HardRejectFlags) == 0 {
		flags = append(flags, "screener")
	}
	if p.PreferCompactCodec {
		p.AvoidHDX265 = false
	}
	p.HardRejectFlags = flags
	p.Builtin = false
	return p, nil
}

// ListAll returns built-in profiles first, followed by custom profiles sorted alphabetically by name.
func (s *Store) ListAll(ctx context.Context) ([]IntentProfile, error) {
	builtins := BuiltinProfiles()
	if s == nil || s.db == nil {
		return builtins, nil
	}
	rows, err := s.db.Main.QueryContext(ctx, "SELECT key, value_json FROM settings WHERE namespace = ?", ProfilesNamespace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	customs := []IntentProfile{}
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		if isBuiltinID(key) {
			continue
		}
		var p IntentProfile
		if json.Unmarshal([]byte(raw), &p) == nil && p.ID != "" {
			p.Builtin = false
			customs = append(customs, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(customs, func(i, j int) bool {
		return strings.ToLower(customs[i].Name) < strings.ToLower(customs[j].Name)
	})
	return append(builtins, customs...), nil
}

// Get resolves a profile by ID (built-ins always take precedence).
func (s *Store) Get(ctx context.Context, id string) (IntentProfile, bool, error) {
	id = strings.TrimSpace(id)
	if b, ok := FindProfile(id); ok {
		return b, true, nil
	}
	if s == nil || s.db == nil || id == "" {
		return IntentProfile{}, false, nil
	}
	var raw string
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		ProfilesNamespace, id,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return IntentProfile{}, false, nil
	}
	if err != nil {
		return IntentProfile{}, false, err
	}
	var p IntentProfile
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return IntentProfile{}, false, fmt.Errorf("decode profile %q: %w", id, err)
	}
	p.Builtin = false
	return p, true, nil
}

func (s *Store) Create(ctx context.Context, in IntentProfile) (IntentProfile, error) {
	clean, err := Validate(in)
	if err != nil {
		return IntentProfile{}, err
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return IntentProfile{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM settings WHERE namespace = ?", ProfilesNamespace).Scan(&count); err != nil {
			return err
		}
		if count >= maxCustomProfiles {
			return &ValidationError{Field: "id", Msg: fmt.Sprintf("maximum of %d custom profiles reached", maxCustomProfiles)}
		}
		res, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) ON CONFLICT(namespace, key) DO NOTHING",
			ProfilesNamespace, clean.ID, string(raw), now,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrProfileExists
		}
		return nil
	})
	if err != nil {
		return IntentProfile{}, err
	}
	return clean, nil
}

func (s *Store) Update(ctx context.Context, id string, patch ProfilePatch) (IntentProfile, error) {
	id = strings.TrimSpace(id)
	if isBuiltinID(id) {
		return IntentProfile{}, ErrBuiltinProfile
	}
	var updated IntentProfile
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var rawCur string
		err := tx.QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
			ProfilesNamespace, id,
		).Scan(&rawCur)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProfileNotFound
		}
		if err != nil {
			return err
		}
		var cur IntentProfile
		if err := json.Unmarshal([]byte(rawCur), &cur); err != nil {
			return ErrProfileNotFound
		}
		cur.Builtin = false
		if patch.Name != nil {
			cur.Name = *patch.Name
		}
		if patch.Description != nil {
			cur.Description = *patch.Description
		}
		if patch.PreferredRes != nil {
			cur.PreferredRes = *patch.PreferredRes
		}
		if patch.AllowedRes != nil {
			cur.AllowedRes = *patch.AllowedRes
		}
		if patch.PreferredSources != nil {
			cur.PreferredSources = *patch.PreferredSources
		}
		if patch.PreferredProtocol != nil {
			cur.PreferredProtocol = *patch.PreferredProtocol
		}
		if patch.PreferHDR != nil {
			cur.PreferHDR = *patch.PreferHDR
		}
		if patch.PreferAtmos != nil {
			cur.PreferAtmos = *patch.PreferAtmos
		}
		if patch.PreferCompactCodec != nil {
			cur.PreferCompactCodec = *patch.PreferCompactCodec
		}
		if patch.AvoidHDX265 != nil {
			cur.AvoidHDX265 = *patch.AvoidHDX265
		}
		if patch.MaxSizeGB != nil {
			cur.MaxSizeGB = *patch.MaxSizeGB
		}
		if patch.WantedLanguages != nil {
			cur.WantedLanguages = *patch.WantedLanguages
		}
		if patch.HardRejectFlags != nil {
			cur.HardRejectFlags = *patch.HardRejectFlags
		}
		clean, err := Validate(cur)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(clean)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE settings SET value_json = ?, updated_at = ? WHERE namespace = ? AND key = ?",
			string(raw), now, ProfilesNamespace, id,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrProfileNotFound
		}
		updated = clean
		return nil
	})
	if err != nil {
		return IntentProfile{}, err
	}
	return updated, nil
}

type queryRowScanner interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func usageQuery(ctx context.Context, q queryRowScanner, id string) (Usage, error) {
	var u Usage
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM slots WHERE profile = ?", id).Scan(&u.Slots); err != nil {
		return Usage{}, err
	}
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'tv' AND profile = ?", id).Scan(&u.TVSeries); err != nil {
		return Usage{}, err
	}
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM sports_events WHERE profile_id = ?", id).Scan(&u.SportsEvents); err != nil {
		return Usage{}, err
	}
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM cleanup_rules WHERE ',' || replace(match_profiles_csv, ' ', '') || ',' LIKE '%,' || ? || ',%'",
		id,
	).Scan(&u.CleanupRules); err != nil {
		return Usage{}, err
	}
	var reqProfRaw string
	if err := q.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'requests' AND key = 'default_movie_profile'",
	).Scan(&reqProfRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Usage{}, err
	} else if err == nil {
		var p string
		if json.Unmarshal([]byte(reqProfRaw), &p) == nil && p == id {
			u.RequestsDefault = true
		}
	}
	var overridesRaw string
	if err := q.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'requests' AND key = 'override_rules'",
	).Scan(&overridesRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Usage{}, err
	} else if err == nil {
		var rules []struct {
			ProfileID string `json:"profile_id"`
		}
		if json.Unmarshal([]byte(overridesRaw), &rules) == nil {
			for _, rule := range rules {
				if strings.TrimSpace(rule.ProfileID) == id {
					u.OverrideRules++
				}
			}
		}
	}
	return u, nil
}

func stripProfileFromCSV(csv, id string) (string, bool) {
	parts := strings.Split(csv, ",")
	kept := make([]string, 0, len(parts))
	changed := false
	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if strings.EqualFold(tok, id) {
			changed = true
			continue
		}
		kept = append(kept, tok)
	}
	return strings.Join(kept, ","), changed
}

func (s *Store) Usage(ctx context.Context, id string) (Usage, error) {
	return usageQuery(ctx, s.db.Main, strings.TrimSpace(id))
}

func (s *Store) Delete(ctx context.Context, id string, force bool) (Usage, error) {
	id = strings.TrimSpace(id)
	if isBuiltinID(id) {
		return Usage{}, ErrBuiltinProfile
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	defaultJSON, _ := json.Marshal(DefaultProfileID)
	oldJSON, _ := json.Marshal(id)
	var u Usage
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM settings WHERE namespace = ? AND key = ?", ProfilesNamespace, id).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrProfileNotFound
		}
		var err error
		u, err = usageQuery(ctx, tx, id)
		if err != nil {
			return err
		}
		if u.InUse() && !force {
			return ErrProfileInUse
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE namespace = ? AND key = ?", ProfilesNamespace, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrProfileNotFound
		}
		if force {
			if u.Slots > 0 || u.TVSeries > 0 {
				// The items below move to the default profile. A live rule that lists it never covered them,
				// so it goes back to dry-run until the owner has reviewed it.
				res, err := tx.ExecContext(ctx,
					"UPDATE cleanup_rules SET dry_run = 1, updated_at = ? WHERE dry_run = 0 AND ',' || lower(replace(match_profiles_csv, ' ', '')) || ',' LIKE '%,' || ? || ',%'",
					now, DefaultProfileID,
				)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					u.CleanupRulesPaused = int(n)
				}
			}
			if _, err := tx.ExecContext(ctx, "UPDATE slots SET profile = ?, updated_at = ? WHERE profile = ?", DefaultProfileID, now, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE titles SET profile = ?, updated_at = ? WHERE media_type = 'tv' AND profile = ?", DefaultProfileID, now, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE sports_events SET profile_id = ? WHERE profile_id = ?", DefaultProfileID, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE settings SET value_json = ?, updated_at = ? WHERE namespace = 'requests' AND key = 'default_movie_profile' AND value_json = ?",
				string(defaultJSON), now, string(oldJSON),
			); err != nil {
				return err
			}
			// Remove the deleted profile slug from cleanup rules so a future profile with the same ID isn't targeted unexpectedly.
			rows, err := tx.QueryContext(ctx,
				"SELECT id, match_profiles_csv FROM cleanup_rules WHERE ',' || replace(match_profiles_csv, ' ', '') || ',' LIKE '%,' || ? || ',%'",
				id,
			)
			if err != nil {
				return err
			}
			type cleanupUpdate struct {
				id  int64
				csv string
			}
			var updates []cleanupUpdate
			for rows.Next() {
				var rid int64
				var csv string
				if err := rows.Scan(&rid, &csv); err != nil {
					_ = rows.Close()
					return err
				}
				if cleaned, changed := stripProfileFromCSV(csv, id); changed {
					updates = append(updates, cleanupUpdate{id: rid, csv: cleaned})
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			_ = rows.Close()
			for _, cu := range updates {
				stmt := "UPDATE cleanup_rules SET match_profiles_csv = ?, updated_at = ? WHERE id = ?"
				if cu.csv == "" {
					// An empty list matches every profile, so the rule is paused instead of widened.
					stmt = "UPDATE cleanup_rules SET match_profiles_csv = ?, enabled = 0, dry_run = 1, updated_at = ? WHERE id = ?"
				}
				if _, err := tx.ExecContext(ctx, stmt, cu.csv, now, cu.id); err != nil {
					return err
				}
			}
			// Clear deleted profile references from request override rules so future rule saves remain valid.
			var overridesRaw string
			if err := tx.QueryRowContext(ctx,
				"SELECT value_json FROM settings WHERE namespace = 'requests' AND key = 'override_rules'",
			).Scan(&overridesRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			} else if err == nil {
				var rules []map[string]any
				if json.Unmarshal([]byte(overridesRaw), &rules) == nil {
					changed := false
					for _, rule := range rules {
						if pid, ok := rule["profile_id"].(string); ok && strings.TrimSpace(pid) == id {
							delete(rule, "profile_id")
							changed = true
						}
					}
					if changed {
						if updatedOverrides, merr := json.Marshal(rules); merr == nil {
							if _, err := tx.ExecContext(ctx,
								"UPDATE settings SET value_json = ?, updated_at = ? WHERE namespace = 'requests' AND key = 'override_rules'",
								string(updatedOverrides), now,
							); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		return nil
	})
	return u, err
}

// ResolveChecked resolves id across built-in and custom profiles, distinguishing a missing profile
// from a database error so automated callers do not silently fall back to permissive profiles.
func ResolveChecked(ctx context.Context, dbm *db.Manager, id string) (IntentProfile, bool, error) {
	if p, ok := FindProfile(id); ok {
		return p, true, nil
	}
	if dbm == nil {
		return IntentProfile{}, false, nil
	}
	return NewStore(dbm).Get(ctx, id)
}

// ResolveOrStrict resolves id across built-in and custom profiles, falling back to fallbackID (or DefaultProfileID)
// only when the profile genuinely does not exist. Database errors are returned to the caller.
func ResolveOrStrict(ctx context.Context, dbm *db.Manager, id, fallbackID string) (IntentProfile, error) {
	p, ok, err := ResolveChecked(ctx, dbm, id)
	if err != nil {
		return IntentProfile{}, err
	}
	if ok {
		return p, nil
	}
	if fb, ok := FindProfile(fallbackID); ok {
		return fb, nil
	}
	fb, _ := FindProfile(DefaultProfileID)
	return fb, nil
}

// Resolve looks up a profile by ID across both built-in and custom SQLite-stored profiles.
func Resolve(ctx context.Context, dbm *db.Manager, id string) (IntentProfile, bool) {
	if p, ok := FindProfile(id); ok {
		return p, true
	}
	if dbm == nil {
		return IntentProfile{}, false
	}
	p, ok, err := NewStore(dbm).Get(ctx, id)
	if err != nil || !ok {
		return IntentProfile{}, false
	}
	return p, true
}

// ResolveOr resolves id across built-in and custom profiles, falling back to fallbackID (or DefaultProfileID).
func ResolveOr(ctx context.Context, dbm *db.Manager, id, fallbackID string) IntentProfile {
	if p, ok := Resolve(ctx, dbm, id); ok {
		return p
	}
	if p, ok := FindProfile(fallbackID); ok {
		return p
	}
	p, _ := FindProfile(DefaultProfileID)
	return p
}
