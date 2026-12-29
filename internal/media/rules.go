package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// ConvertRules represents Vibarr's simple, zero-node-graph library quality gate policy.
type ConvertRules struct {
	Enabled           bool    `json:"enabled"`
	TargetPreset      string  `json:"target_preset"`       // 1080p-hevc-direct | 1080p-av1-compact | 1080p-h264-compat | audio-aac-remux
	MinSizeGB         float64 `json:"min_size_gb"`         // 0 = all files, else only convert files >= MinSizeGB
	SkipAlreadyTarget bool    `json:"skip_already_target"` // skip files already encoded in target codec
	ProtectHDR        bool    `json:"protect_hdr"`         // skip HDR10/DV sources when targeting 8-bit H.264
	ReplaceOriginal   bool    `json:"replace_original"`    // false = safe side-by-side output by default
}

// ConvertCandidate describes one library file evaluated against ConvertRules.
type ConvertCandidate struct {
	RelPath    string  `json:"rel_path"`
	Name       string  `json:"name"`
	SizeGB     float64 `json:"size_gb"`
	VideoCodec string  `json:"video_codec,omitempty"`
	Resolution string  `json:"resolution,omitempty"`
	HDR        string  `json:"hdr,omitempty"`
	Matches    bool    `json:"matches"`
	Reason     string  `json:"reason"`
}

const (
	convertRulesNamespace = "transcode_rules"
	convertRulesKey       = "policy"
)

func DefaultConvertRules() ConvertRules {
	return ConvertRules{
		Enabled:           false,
		TargetPreset:      "1080p-hevc-direct",
		MinSizeGB:         4,
		SkipAlreadyTarget: true,
		ProtectHDR:        true,
		ReplaceOriginal:   false,
	}
}

func LoadConvertRules(ctx context.Context, dbm *db.Manager) ConvertRules {
	cfg := DefaultConvertRules()
	if dbm == nil {
		return cfg
	}
	var raw string
	if err := dbm.Main.QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		convertRulesNamespace, convertRulesKey,
	).Scan(&raw); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	if _, ok := ResolvePreset(ctx, dbm, cfg.TargetPreset); !ok {
		cfg.TargetPreset = "1080p-hevc-direct"
	}
	if cfg.MinSizeGB < 0 {
		cfg.MinSizeGB = 0
	}
	return cfg
}

func SaveConvertRules(ctx context.Context, dbm *db.Manager, in ConvertRules) (ConvertRules, error) {
	if dbm == nil {
		return ConvertRules{}, fmt.Errorf("database unavailable")
	}
	resolved, ok := ResolvePreset(ctx, dbm, in.TargetPreset)
	if !ok {
		return ConvertRules{}, fmt.Errorf("unsupported target_preset %q", in.TargetPreset)
	}
	in.TargetPreset = resolved.ID
	if in.MinSizeGB < 0 {
		in.MinSizeGB = 0
	}
	if in.MinSizeGB > 500 {
		in.MinSizeGB = 500
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return ConvertRules{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(
			ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			convertRulesNamespace, convertRulesKey, string(raw), now,
		)
		return e
	})
	return in, err
}

// AlreadyInTargetCodec says why a video needs no conversion with preset, or returns "" when it does.
func AlreadyInTargetCodec(preset OptimizerPreset, codec string) string {
	codec = strings.ToLower(strings.TrimSpace(codec))
	switch {
	case preset.VideoCodec == "hevc" && (codec == "hevc" || codec == "h265"):
		return "Already encoded in HEVC / x265"
	case preset.VideoCodec == "av1" && codec == "av1":
		return "Already encoded in AV1"
	case preset.VideoCodec == "h264" && (codec == "h264" || codec == "avc"):
		return "Already encoded in H.264"
	}
	return ""
}

// EvaluateFileAgainstRule decides cleanly whether an inspected file matches the user's quality gate.
func EvaluateFileAgainstRule(rule ConvertRules, relPath, name string, sizeBytes int64, insp *InspectResult) ConvertCandidate {
	preset, _ := FindPreset(rule.TargetPreset)
	return EvaluateFileAgainstRuleWithPreset(rule, preset, relPath, name, sizeBytes, insp)
}

// EvaluateFileAgainstRuleWithPreset evaluates a file against ConvertRules using an explicit resolved preset (builtin or custom).
func EvaluateFileAgainstRuleWithPreset(rule ConvertRules, preset OptimizerPreset, relPath, name string, sizeBytes int64, insp *InspectResult) ConvertCandidate {
	sizeGB := float64(sizeBytes) / (1024 * 1024 * 1024)
	cand := ConvertCandidate{
		RelPath: relPath,
		Name:    name,
		SizeGB:  sizeGB,
	}
	if rule.MinSizeGB > 0 && sizeGB < rule.MinSizeGB {
		cand.Matches = false
		cand.Reason = fmt.Sprintf("Under %.1f GB size gate (%.2f GB)", rule.MinSizeGB, sizeGB)
		return cand
	}
	if insp == nil || len(insp.Video) == 0 {
		cand.Matches = true
		cand.Reason = fmt.Sprintf("Meets size gate (%.2f GB)", sizeGB)
		return cand
	}
	v := insp.Video[0]
	codec := strings.ToLower(strings.TrimSpace(v.Codec))
	cand.VideoCodec = codec
	cand.Resolution = fmt.Sprintf("%dx%d", v.Width, v.Height)
	cand.HDR = v.HDR

	if preset.ID == "" {
		preset, _ = FindPreset(rule.TargetPreset)
	}
	if rule.ProtectHDR && (preset.VideoCodec == "h264" || (preset.VideoCodec != "copy" && preset.BitDepth == 8)) && v.HDR != "" {
		cand.Matches = false
		cand.Reason = fmt.Sprintf("Protected HDR (%s) — 8-bit preset is SDR only", v.HDR)
		return cand
	}
	if (preset.VideoCodec == "hevc" || preset.VideoCodec == "av1") && v.HDR == "DV" && v.DVProfile == 5 {
		cand.Matches = false
		cand.Reason = "Skipped Dolby Vision Profile 5 (no HDR10 base layer)"
		return cand
	}
	if rule.SkipAlreadyTarget {
		if why := AlreadyInTargetCodec(preset, codec); why != "" {
			cand.Matches = false
			cand.Reason = why
			return cand
		}
	}
	cand.Matches = true
	cand.Reason = fmt.Sprintf("Eligible (%s · %s · %.2f GB) → %s", strings.ToUpper(codec), cand.Resolution, sizeGB, preset.Name)
	return cand
}
