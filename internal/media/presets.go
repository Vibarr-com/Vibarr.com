package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	customPresetsNamespace = "transcode_presets"
	customPresetsKey       = "custom"
	maxCustomPresets       = 20
)

var (
	ErrPresetNotFound  = errors.New("conversion profile not found")
	ErrPresetBuiltin   = errors.New("built-in conversion profiles cannot be modified or deleted")
	ErrPresetLimit     = errors.New("maximum of 20 custom conversion profiles reached")
	rePresetSlug       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)
	reNonSlugChars     = regexp.MustCompile(`[^a-z0-9]+`)
	allowedMaxHeights  = map[int]bool{0: true, 480: true, 720: true, 1080: true, 2160: true}
	allowedContainers  = map[string]bool{"mp4": true, "mkv": true, "same": true}
	allowedVideoCodecs = map[string]bool{"hevc": true, "av1": true, "h264": true, "copy": true}
	allowedSpeeds      = map[string]bool{"": true, "fast": true, "balanced": true, "slow": true}
	allowedAudioActs   = map[string]bool{
		"copy_or_aac":   true,
		"aac_stereo":    true,
		"aac_51":        true,
		"aac_non_aac":   true,
		"copy":          true,
		"keep_eng_only": true,
	}
	allowedSubModes   = map[string]bool{"": true, "keep_compatible": true, "english_only": true, "drop": true}
	allowedSizeGuards = map[string]bool{"": true, SizeGuardKeepSmaller: true, SizeGuardOff: true}
)

// ValidatePreset normalizes and validates an OptimizerPreset (builtin or custom).
func ValidatePreset(p OptimizerPreset) (OptimizerPreset, error) {
	p.ID = strings.ToLower(strings.TrimSpace(p.ID))
	p.Name = strings.TrimSpace(p.Name)
	p.Description = strings.TrimSpace(p.Description)
	p.Container = strings.ToLower(strings.TrimSpace(p.Container))
	p.VideoCodec = strings.ToLower(strings.TrimSpace(p.VideoCodec))
	p.SpeedPreset = strings.ToLower(strings.TrimSpace(p.SpeedPreset))
	p.AudioAction = strings.ToLower(strings.TrimSpace(p.AudioAction))
	p.SubtitleMode = strings.ToLower(strings.TrimSpace(p.SubtitleMode))
	p.SizeGuard = strings.ToLower(strings.TrimSpace(p.SizeGuard))

	if len(p.Name) < 2 || len(p.Name) > 64 {
		return p, errors.New("profile name must be between 2 and 64 characters")
	}
	if len(p.Description) > 220 {
		p.Description = p.Description[:220]
	}
	if p.Container == "" {
		p.Container = "mp4"
	}
	if !allowedContainers[p.Container] {
		return p, fmt.Errorf("unsupported container %q (use mp4, mkv, or same)", p.Container)
	}
	if p.VideoCodec == "" {
		p.VideoCodec = "hevc"
	}
	if !allowedVideoCodecs[p.VideoCodec] {
		return p, fmt.Errorf("unsupported video codec %q (use hevc, av1, h264, or copy)", p.VideoCodec)
	}
	if !allowedMaxHeights[p.MaxHeight] {
		return p, fmt.Errorf("unsupported max_height %d (use 0, 480, 720, 1080, or 2160)", p.MaxHeight)
	}
	if p.VideoCodec == "copy" {
		p.Quality = 0
		p.SpeedPreset = ""
		p.BitDepth = 0
		p.MaxHeight = 0
	} else {
		if p.Quality != 0 && (p.Quality < 16 || p.Quality > 38) {
			return p, errors.New("quality (CRF/CQ) must be 0 (auto) or between 16 and 38")
		}
		if !allowedSpeeds[p.SpeedPreset] {
			return p, fmt.Errorf("unsupported speed_preset %q (use fast, balanced, or slow)", p.SpeedPreset)
		}
		if p.SpeedPreset == "" {
			p.SpeedPreset = "balanced"
		}
		if p.BitDepth != 0 && p.BitDepth != 8 && p.BitDepth != 10 {
			return p, errors.New("bit_depth must be 0 (auto), 8, or 10")
		}
		if p.VideoCodec == "h264" {
			p.BitDepth = 8
		}
	}
	if p.AudioAction == "" {
		p.AudioAction = "copy_or_aac"
	}
	if !allowedAudioActs[p.AudioAction] {
		return p, fmt.Errorf("unsupported audio_action %q", p.AudioAction)
	}
	if p.AudioBitrateK != 0 && (p.AudioBitrateK < 96 || p.AudioBitrateK > 640) {
		return p, errors.New("audio_bitrate_k must be 0 (auto) or between 96 and 640 kbps")
	}
	if !allowedSubModes[p.SubtitleMode] {
		return p, fmt.Errorf("unsupported subtitle_mode %q (use keep_compatible, english_only, or drop)", p.SubtitleMode)
	}
	if p.SubtitleMode == "" {
		p.SubtitleMode = "keep_compatible"
	}
	if !allowedSizeGuards[p.SizeGuard] {
		return p, fmt.Errorf("unsupported size_guard %q (use keep_smaller or off)", p.SizeGuard)
	}
	if p.SizeGuard == "" {
		p.SizeGuard = defaultSizeGuard(p.VideoCodec)
	}
	return p, nil
}

func slugifyPresetID(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = reNonSlugChars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 38 {
		s = strings.TrimRight(s[:38], "-")
	}
	if s == "" {
		s = "profile"
	}
	return "custom-" + s
}

func isBuiltinPresetID(id string) bool {
	norm := strings.ToLower(strings.TrimSpace(id))
	if _, ok := aliasPreset[norm]; ok {
		return true
	}
	for _, p := range BuiltinOptimizerPresets() {
		if p.ID == norm {
			return true
		}
	}
	return false
}

// LoadCustomPresets loads owner-created conversion profiles from SQLite settings.
func LoadCustomPresets(ctx context.Context, dbm *db.Manager) []OptimizerPreset {
	if dbm == nil {
		return []OptimizerPreset{}
	}
	var raw string
	if err := dbm.Main.QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		customPresetsNamespace, customPresetsKey,
	).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return []OptimizerPreset{}
	}
	var list []OptimizerPreset
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return []OptimizerPreset{}
	}
	out := make([]OptimizerPreset, 0, len(list))
	for _, p := range list {
		p.Builtin = false
		if clean, err := ValidatePreset(p); err == nil && rePresetSlug.MatchString(clean.ID) && !isBuiltinPresetID(clean.ID) {
			out = append(out, clean)
		}
	}
	return out
}

// AllPresets returns built-in conversion presets followed by custom conversion profiles.
func AllPresets(ctx context.Context, dbm *db.Manager) []OptimizerPreset {
	builtins := BuiltinOptimizerPresets()
	customs := LoadCustomPresets(ctx, dbm)
	out := make([]OptimizerPreset, 0, len(builtins)+len(customs))
	out = append(out, builtins...)
	out = append(out, customs...)
	return out
}

// ResolvePreset looks up a built-in preset (including legacy aliases) or custom conversion profile.
func ResolvePreset(ctx context.Context, dbm *db.Manager, id string) (OptimizerPreset, bool) {
	if p, ok := FindPreset(id); ok {
		return p, true
	}
	want := strings.ToLower(strings.TrimSpace(id))
	if want == "" {
		return OptimizerPreset{}, false
	}
	for _, p := range LoadCustomPresets(ctx, dbm) {
		if p.ID == want {
			return p, true
		}
	}
	return OptimizerPreset{}, false
}

// SaveCustomPreset updates the custom conversion profile with the given ID, or creates a new one
// under an unused ID when none is given.
func SaveCustomPreset(ctx context.Context, dbm *db.Manager, in OptimizerPreset) (OptimizerPreset, error) {
	if dbm == nil {
		return OptimizerPreset{}, errors.New("database unavailable")
	}
	clean, err := ValidatePreset(in)
	if err != nil {
		return OptimizerPreset{}, err
	}
	create := clean.ID == ""
	if create {
		clean.ID = slugifyPresetID(clean.Name)
	}
	if isBuiltinPresetID(clean.ID) {
		return OptimizerPreset{}, ErrPresetBuiltin
	}
	if !rePresetSlug.MatchString(clean.ID) {
		return OptimizerPreset{}, errors.New("profile id must be lowercase letters, numbers, and hyphens (2–48 chars)")
	}
	clean.Builtin = false
	baseID := clean.ID

	err = updateCustomPresets(ctx, dbm, func(stored []json.RawMessage) ([]json.RawMessage, error) {
		if create {
			clean.ID = unusedPresetID(baseID, stored)
		}
		entry, err := json.Marshal(clean)
		if err != nil {
			return nil, err
		}
		usable := 0
		for i, raw := range stored {
			id, ok := storedPresetID(raw)
			if id == clean.ID {
				stored[i] = entry
				return stored, nil
			}
			if ok {
				usable++
			}
		}
		if usable >= maxCustomPresets {
			return nil, ErrPresetLimit
		}
		return append(stored, entry), nil
	})
	if err != nil {
		return OptimizerPreset{}, err
	}
	return clean, nil
}

// unusedPresetID returns base, or base with the first free number added when a stored profile has it.
func unusedPresetID(base string, stored []json.RawMessage) string {
	taken := make(map[string]bool, len(stored))
	for _, raw := range stored {
		id, _ := storedPresetID(raw)
		taken[id] = true
	}
	id := base
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

// DeleteCustomPreset removes a custom conversion profile and resets ConvertRules if it was active.
func DeleteCustomPreset(ctx context.Context, dbm *db.Manager, id string) error {
	if dbm == nil {
		return errors.New("database unavailable")
	}
	want := strings.ToLower(strings.TrimSpace(id))
	if isBuiltinPresetID(want) {
		return ErrPresetBuiltin
	}
	err := updateCustomPresets(ctx, dbm, func(stored []json.RawMessage) ([]json.RawMessage, error) {
		next := make([]json.RawMessage, 0, len(stored))
		for _, raw := range stored {
			if id, _ := storedPresetID(raw); id == want && want != "" {
				continue
			}
			next = append(next, raw)
		}
		if len(next) == len(stored) {
			return nil, ErrPresetNotFound
		}
		return next, nil
	})
	if err != nil {
		return err
	}
	// If the automated ConvertRules pointed at the deleted custom profile, safely revert to 1080p-hevc-direct.
	rule := LoadConvertRules(ctx, dbm)
	if rule.TargetPreset == want {
		rule.TargetPreset = "1080p-hevc-direct"
		_, _ = SaveConvertRules(ctx, dbm, rule)
	}
	return nil
}

// storedPresetID returns the id of one stored profile and whether the profile is still usable.
func storedPresetID(raw json.RawMessage) (string, bool) {
	var p OptimizerPreset
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", false
	}
	clean, err := ValidatePreset(p)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(p.ID)), false
	}
	return clean.ID, rePresetSlug.MatchString(clean.ID) && !isBuiltinPresetID(clean.ID)
}

// updateCustomPresets reads, changes and writes the stored profile list in one write transaction.
// Entries the current rules reject are carried through as stored instead of being dropped.
func updateCustomPresets(ctx context.Context, dbm *db.Manager, change func([]json.RawMessage) ([]json.RawMessage, error)) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var current string
		err := tx.QueryRowContext(
			ctx,
			"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
			customPresetsNamespace, customPresetsKey,
		).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var stored []json.RawMessage
		if strings.TrimSpace(current) != "" {
			if err := json.Unmarshal([]byte(current), &stored); err != nil {
				return fmt.Errorf("saved conversion profiles could not be read, nothing was changed: %w", err)
			}
		}
		next, err := change(stored)
		if err != nil {
			return err
		}
		if next == nil {
			next = []json.RawMessage{}
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, e := tx.ExecContext(
			ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			customPresetsNamespace, customPresetsKey, string(raw), now,
		)
		return e
	})
}
