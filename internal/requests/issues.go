package requests

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrIssueNotFound   = errors.New("media issue not found")
	ErrOpenIssueCapHit = errors.New("too many open media issues; wait for an owner to resolve existing reports")
)

const (
	MaxOpenIssuesPerAccount = 50
	MaxOpenSystemIssues     = 500
	maxIssueStreamModeLen   = 32
	maxIssueDiagnosticsLen  = 4096
)

type MediaIssue struct {
	ID              int64   `json:"id"`
	MediaType       string  `json:"media_type"`
	TitleID         int64   `json:"title_id"`
	EpisodeID       int64   `json:"episode_id"`
	RelPath         string  `json:"rel_path"`
	TitleName       string  `json:"title_name"`
	ReportedByID    int64   `json:"reported_by_id"`
	ReportedBy      string  `json:"reported_by"`
	Category        string  `json:"category"`
	Description     string  `json:"description"`
	Status          string  `json:"status"`
	ResolutionNote  string  `json:"resolution_note"`
	ResolvedBy      string  `json:"resolved_by"`
	Source          string  `json:"source"`
	StreamMode      string  `json:"stream_mode"`
	PositionSec     float64 `json:"position_sec"`
	DiagnosticsJSON string  `json:"diagnostics_json"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
}

type CreateIssueInput struct {
	MediaType       string  `json:"media_type"`
	TitleID         int64   `json:"title_id"`
	EpisodeID       int64   `json:"episode_id"`
	RelPath         string  `json:"rel_path"`
	TitleName       string  `json:"title_name"`
	Category        string  `json:"category"`
	Description     string  `json:"description"`
	Source          string  `json:"source"`
	StreamMode      string  `json:"stream_mode"`
	PositionSec     float64 `json:"position_sec"`
	DiagnosticsJSON string  `json:"diagnostics_json"`
}

type UpdateIssueInput struct {
	Status          *string `json:"status"`
	ResolutionNote  *string `json:"resolution_note"`
	DiagnosticsJSON *string `json:"diagnostics_json,omitempty"`
}

const issueSelectColumns = `id, media_type, title_id, episode_id, rel_path, title_name, reported_by_id, reported_by, category, description, status, resolution_note, resolved_by, source, stream_mode, position_sec, diagnostics_json, created_at, updated_at`

func normalizeIssueCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "wrong_media", "missing_audio", "bad_subtitles", "playback", "corrupt_file", "wrong_metadata", "other":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "playback"
	}
}

func normalizeIssueStatus(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "open", "in_progress", "resolved", "dismissed":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", errors.New("status must be open, in_progress, resolved, or dismissed")
	}
}

func normalizeIssueSource(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "user":
		return "user", nil
	case "system":
		return "system", nil
	default:
		return "", errors.New("source must be user or system")
	}
}

func normalizeIssueStreamMode(raw string) (string, error) {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if len(cleaned) > maxIssueStreamModeLen || utf8.RuneCountInString(cleaned) > maxIssueStreamModeLen {
		return "", errors.New("stream_mode must be 32 characters or fewer")
	}
	return cleaned, nil
}

func validateIssuePositionSec(pos float64) (float64, error) {
	if math.IsNaN(pos) || math.IsInf(pos, 0) || pos < 0 {
		return 0, errors.New("position_sec must be a finite non-negative number")
	}
	return pos, nil
}

func normalizeIssueDiagnosticsJSON(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", nil
	}
	if len(trimmed) > maxIssueDiagnosticsLen {
		return "", errors.New("diagnostics_json must be 4096 bytes or fewer")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", errors.New("diagnostics_json must be a valid JSON object")
	}
	canonical, err := json.Marshal(obj)
	if err != nil {
		return "", errors.New("diagnostics_json must be a valid JSON object")
	}
	if len(canonical) > maxIssueDiagnosticsLen {
		return "", errors.New("diagnostics_json must be 4096 bytes or fewer")
	}
	return string(canonical), nil
}

type validatedIssueFields struct {
	mediaType       string
	titleName       string
	relPath         string
	category        string
	description     string
	source          string
	streamMode      string
	positionSec     float64
	diagnosticsJSON string
}

func validateCreateIssueInput(in CreateIssueInput) (validatedIssueFields, error) {
	mt := strings.ToLower(strings.TrimSpace(in.MediaType))
	if mt != "tv" {
		mt = "movie"
	}
	titleName := strings.TrimSpace(in.TitleName)
	relPath := strings.TrimSpace(in.RelPath)
	if titleName == "" && relPath == "" {
		return validatedIssueFields{}, errors.New("title_name or rel_path is required")
	}
	if utf8.RuneCountInString(titleName) > 240 {
		return validatedIssueFields{}, errors.New("title_name is too long")
	}
	if utf8.RuneCountInString(relPath) > 1024 {
		return validatedIssueFields{}, errors.New("rel_path is too long")
	}
	desc := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(desc) > 1000 {
		return validatedIssueFields{}, errors.New("description must be 1000 characters or fewer")
	}
	src, err := normalizeIssueSource(in.Source)
	if err != nil {
		return validatedIssueFields{}, err
	}
	streamMode, err := normalizeIssueStreamMode(in.StreamMode)
	if err != nil {
		return validatedIssueFields{}, err
	}
	posSec, err := validateIssuePositionSec(in.PositionSec)
	if err != nil {
		return validatedIssueFields{}, err
	}
	diagJSON, err := normalizeIssueDiagnosticsJSON(in.DiagnosticsJSON)
	if err != nil {
		return validatedIssueFields{}, err
	}
	return validatedIssueFields{
		mediaType:       mt,
		titleName:       titleName,
		relPath:         relPath,
		category:        normalizeIssueCategory(in.Category),
		description:     desc,
		source:          src,
		streamMode:      streamMode,
		positionSec:     posSec,
		diagnosticsJSON: diagJSON,
	}, nil
}

// CreateIssue logs a user-reported media problem. Reporting an issue NEVER deletes or modifies media files.
func (s *Service) CreateIssue(ctx context.Context, userID int64, username string, in CreateIssueInput) (MediaIssue, error) {
	v, err := validateCreateIssueInput(in)
	if err != nil {
		return MediaIssue{}, err
	}
	if userID > 0 {
		v.source = "user"
	}
	now := time.Now().UTC().Format(time.RFC3339)

	var id int64
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if userID > 0 {
			var openCount int
			if err := tx.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM media_issues WHERE reported_by_id = ? AND status IN ('open', 'in_progress')",
				userID,
			).Scan(&openCount); err != nil {
				return err
			}
			if openCount >= MaxOpenIssuesPerAccount {
				return ErrOpenIssueCapHit
			}
		}
		return tx.QueryRowContext(ctx,
			`INSERT INTO media_issues (
				media_type, title_id, episode_id, rel_path, title_name,
				reported_by_id, reported_by, category, description, status,
				source, stream_mode, position_sec, diagnostics_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?) RETURNING id`,
			v.mediaType, in.TitleID, in.EpisodeID, v.relPath, v.titleName,
			userID, username, v.category, v.description,
			v.source, v.streamMode, v.positionSec, v.diagnosticsJSON, now, now,
		).Scan(&id)
	}); err != nil {
		return MediaIssue{}, err
	}
	return MediaIssue{
		ID:              id,
		MediaType:       v.mediaType,
		TitleID:         in.TitleID,
		EpisodeID:       in.EpisodeID,
		RelPath:         v.relPath,
		TitleName:       v.titleName,
		ReportedByID:    userID,
		ReportedBy:      username,
		Category:        v.category,
		Description:     v.description,
		Status:          "open",
		Source:          v.source,
		StreamMode:      v.streamMode,
		PositionSec:     v.positionSec,
		DiagnosticsJSON: v.diagnosticsJSON,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil
}

// UpsertSystemIssue records or refreshes an automatic health-scanner media defect without creating duplicate open rows.
func (s *Service) UpsertSystemIssue(ctx context.Context, in CreateIssueInput) (MediaIssue, bool, error) {
	in.Source = "system"
	v, err := validateCreateIssueInput(in)
	if err != nil {
		return MediaIssue{}, false, err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	var out MediaIssue
	var created bool
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var existing MediaIssue
		var qErr error
		if v.relPath != "" {
			qErr = scanSingleIssueRow(tx.QueryRowContext(ctx,
				`SELECT `+issueSelectColumns+` FROM media_issues
				 WHERE source = 'system' AND status IN ('open', 'in_progress')
				   AND rel_path = ? AND category = ?
				 ORDER BY id DESC LIMIT 1`,
				v.relPath, v.category,
			), &existing)
		} else {
			qErr = scanSingleIssueRow(tx.QueryRowContext(ctx,
				`SELECT `+issueSelectColumns+` FROM media_issues
				 WHERE source = 'system' AND status IN ('open', 'in_progress')
				   AND rel_path = '' AND media_type = ? AND title_id = ? AND episode_id = ? AND category = ?
				 ORDER BY id DESC LIMIT 1`,
				v.mediaType, in.TitleID, in.EpisodeID, v.category,
			), &existing)
		}
		if qErr == nil {
			if _, uErr := tx.ExecContext(ctx,
				"UPDATE media_issues SET updated_at = ?, diagnostics_json = ? WHERE id = ?",
				now, v.diagnosticsJSON, existing.ID,
			); uErr != nil {
				return uErr
			}
			existing.UpdatedAt = now
			existing.DiagnosticsJSON = v.diagnosticsJSON
			out = existing
			created = false
			return nil
		}
		if !errors.Is(qErr, sql.ErrNoRows) {
			return qErr
		}

		var openSystemCount int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM media_issues WHERE source = 'system' AND status IN ('open', 'in_progress')",
		).Scan(&openSystemCount); err != nil {
			return err
		}
		if openSystemCount >= MaxOpenSystemIssues {
			return ErrOpenIssueCapHit
		}

		var id int64
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO media_issues (
				media_type, title_id, episode_id, rel_path, title_name,
				reported_by_id, reported_by, category, description, status,
				source, stream_mode, position_sec, diagnostics_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, 0, 'system', ?, ?, 'open', 'system', ?, ?, ?, ?, ?) RETURNING id`,
			v.mediaType, in.TitleID, in.EpisodeID, v.relPath, v.titleName,
			v.category, v.description, v.streamMode, v.positionSec, v.diagnosticsJSON, now, now,
		).Scan(&id); err != nil {
			return err
		}
		out = MediaIssue{
			ID:              id,
			MediaType:       v.mediaType,
			TitleID:         in.TitleID,
			EpisodeID:       in.EpisodeID,
			RelPath:         v.relPath,
			TitleName:       v.titleName,
			ReportedByID:    0,
			ReportedBy:      "system",
			Category:        v.category,
			Description:     v.description,
			Status:          "open",
			Source:          "system",
			StreamMode:      v.streamMode,
			PositionSec:     v.positionSec,
			DiagnosticsJSON: v.diagnosticsJSON,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		created = true
		return nil
	})
	if err != nil {
		return MediaIssue{}, false, err
	}
	return out, created, nil
}

func (s *Service) GetIssue(ctx context.Context, id int64) (MediaIssue, error) {
	if id <= 0 {
		return MediaIssue{}, ErrIssueNotFound
	}
	var it MediaIssue
	err := scanSingleIssueRow(s.db.ReadMain().QueryRowContext(ctx,
		`SELECT `+issueSelectColumns+` FROM media_issues WHERE id = ?`, id,
	), &it)
	if errors.Is(err, sql.ErrNoRows) {
		return MediaIssue{}, ErrIssueNotFound
	}
	if err != nil {
		return MediaIssue{}, err
	}
	return it, nil
}

func (s *Service) ListIssues(ctx context.Context, statusFilter string, sourceFilter ...string) ([]MediaIssue, error) {
	q := `SELECT ` + issueSelectColumns + ` FROM media_issues`
	var clauses []string
	args := []any{}
	if sf := strings.ToLower(strings.TrimSpace(statusFilter)); sf != "" && sf != "all" {
		clauses = append(clauses, "status = ?")
		args = append(args, sf)
	}
	if len(sourceFilter) > 0 {
		if src := strings.ToLower(strings.TrimSpace(sourceFilter[0])); src == "user" || src == "system" {
			clauses = append(clauses, "source = ?")
			args = append(args, src)
		}
	}
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY id DESC LIMIT 200"
	return s.scanIssues(ctx, q, args...)
}

func (s *Service) ListIssuesForUser(ctx context.Context, userID int64) ([]MediaIssue, error) {
	if userID <= 0 {
		return []MediaIssue{}, nil
	}
	return s.scanIssues(ctx,
		`SELECT `+issueSelectColumns+` FROM media_issues WHERE reported_by_id = ? ORDER BY id DESC LIMIT 100`,
		userID,
	)
}

type issueRowScanner interface {
	Scan(dest ...any) error
}

func scanSingleIssueRow(sc issueRowScanner, it *MediaIssue) error {
	return sc.Scan(
		&it.ID, &it.MediaType, &it.TitleID, &it.EpisodeID, &it.RelPath, &it.TitleName,
		&it.ReportedByID, &it.ReportedBy, &it.Category, &it.Description, &it.Status,
		&it.ResolutionNote, &it.ResolvedBy, &it.Source, &it.StreamMode, &it.PositionSec,
		&it.DiagnosticsJSON, &it.CreatedAt, &it.UpdatedAt,
	)
}

func (s *Service) scanIssues(ctx context.Context, q string, args ...any) ([]MediaIssue, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MediaIssue{}
	for rows.Next() {
		var it MediaIssue
		if err := scanSingleIssueRow(rows, &it); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Service) UpdateIssue(ctx context.Context, id int64, resolver string, in UpdateIssueInput) (MediaIssue, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	var updated MediaIssue
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var cur MediaIssue
		err := scanSingleIssueRow(tx.QueryRowContext(ctx,
			`SELECT `+issueSelectColumns+` FROM media_issues WHERE id = ?`, id,
		), &cur)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrIssueNotFound
		}
		if err != nil {
			return err
		}
		if in.Status != nil {
			st, serr := normalizeIssueStatus(*in.Status)
			if serr != nil {
				return serr
			}
			cur.Status = st
			if st == "resolved" || st == "dismissed" {
				cur.ResolvedBy = resolver
			}
		}
		if in.ResolutionNote != nil {
			note := strings.TrimSpace(*in.ResolutionNote)
			if utf8.RuneCountInString(note) > 1000 {
				return errors.New("resolution_note must be 1000 characters or fewer")
			}
			cur.ResolutionNote = note
		}
		if in.DiagnosticsJSON != nil {
			diag, derr := normalizeIssueDiagnosticsJSON(*in.DiagnosticsJSON)
			if derr != nil {
				return derr
			}
			cur.DiagnosticsJSON = diag
		}
		cur.UpdatedAt = now
		if _, err := tx.ExecContext(ctx,
			"UPDATE media_issues SET status = ?, resolution_note = ?, resolved_by = ?, diagnostics_json = ?, updated_at = ? WHERE id = ?",
			cur.Status, cur.ResolutionNote, cur.ResolvedBy, cur.DiagnosticsJSON, cur.UpdatedAt, id,
		); err != nil {
			return err
		}
		updated = cur
		return nil
	})
	return updated, err
}

func (s *Service) DeleteIssue(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM media_issues WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrIssueNotFound
		}
		return nil
	})
}
