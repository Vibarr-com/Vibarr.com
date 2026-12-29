package activity

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

const (
	DefaultLimit  = 50
	MaxPageLimit  = 200
	MaxExportRows = 50000
	// exportPageRows is how many events an export reads per query before writing them out.
	exportPageRows = 1000
	pruneBatchSize = 5000
	eventTSFormat  = "2006-01-02T15:04:05.000000000Z"
)

type Query struct {
	Types      []string
	TypePrefix string
	EntityKind string
	EntityID   string
	Level      string // "" | "info" | "warn" | "error"
	Q          string
	From       time.Time
	To         time.Time
	BeforeID   int64
	Limit      int
}

type Page struct {
	Items        []events.Event `json:"items"`
	NextBeforeID int64          `json:"next_before_id"`
}

type TypeCount struct {
	Type  string `json:"type"`
	Level string `json:"level"`
	Count int    `json:"count"`
}

type Service struct {
	db *db.Manager
}

func NewService(dbm *db.Manager) *Service {
	return &Service{db: dbm}
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// containsPattern builds a GLOB pattern that finds s anywhere in a LOWER()ed column, ignoring case.
// SQLite's LOWER folds only A-Z, so every other letter is matched in each of its cases.
func containsPattern(s string) string {
	var b strings.Builder
	b.WriteByte('*')
	for _, r := range s {
		switch {
		case r == '*' || r == '?' || r == '[':
			b.WriteString("[" + string(r) + "]")
		case r < utf8.RuneSelf:
			b.WriteRune(unicode.ToLower(r))
		case unicode.SimpleFold(r) == r:
			b.WriteRune(r)
		default:
			b.WriteByte('[')
			b.WriteRune(r)
			for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
				b.WriteRune(f)
			}
			b.WriteByte(']')
		}
	}
	b.WriteByte('*')
	return b.String()
}

// jsonEscaped returns s as it is written inside a stored JSON string (& becomes \u0026, for example).
func jsonEscaped(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return s
	}
	return string(raw[1 : len(raw)-1])
}

// ValidateQuery validates query filter inputs before building SQL.
func ValidateQuery(q Query) error {
	if q.Level != "" {
		switch strings.ToLower(strings.TrimSpace(q.Level)) {
		case "info", "warn", "error":
		default:
			return errors.New("level must be one of info, warn, error")
		}
	}
	if !q.From.IsZero() && !q.To.IsZero() && q.From.After(q.To) {
		return errors.New("from must be before or equal to to")
	}
	return nil
}

func buildWhere(q Query) (string, []any) {
	var conds []string
	var args []any

	if q.BeforeID > 0 {
		conds = append(conds, "id < ?")
		args = append(args, q.BeforeID)
	}
	if len(q.Types) > 0 {
		var clean []string
		for _, t := range q.Types {
			if tr := strings.TrimSpace(t); tr != "" {
				clean = append(clean, tr)
			}
		}
		if len(clean) > 0 {
			placeholders := strings.Repeat("?,", len(clean))
			placeholders = placeholders[:len(placeholders)-1]
			conds = append(conds, "type IN ("+placeholders+")")
			for _, c := range clean {
				args = append(args, c)
			}
		}
	}
	if tp := strings.TrimSpace(q.TypePrefix); tp != "" {
		conds = append(conds, `type LIKE ? ESCAPE '\'`)
		args = append(args, escapeLike(tp)+"%")
	}
	if ek := strings.TrimSpace(q.EntityKind); ek != "" {
		conds = append(conds, "entity_kind = ?")
		args = append(args, ek)
	}
	if eid := strings.TrimSpace(q.EntityID); eid != "" {
		conds = append(conds, "entity_id = ?")
		args = append(args, eid)
	}
	if lvl := strings.ToLower(strings.TrimSpace(q.Level)); lvl != "" {
		conds = append(conds, "COALESCE(level, 'info') = ?")
		args = append(args, lvl)
	}
	if !q.From.IsZero() {
		conds = append(conds, "ts >= ?")
		args = append(args, q.From.UTC().Format(eventTSFormat))
	}
	if !q.To.IsZero() {
		conds = append(conds, "ts <= ?")
		args = append(args, q.To.UTC().Format(eventTSFormat))
	}
	if search := strings.TrimSpace(q.Q); search != "" {
		pat := containsPattern(search)
		conds = append(conds, `(LOWER(type) GLOB ? OR LOWER(COALESCE(entity_id, '')) GLOB ? OR LOWER(data_json) GLOB ? OR LOWER(data_json) GLOB ?)`)
		args = append(args, pat, pat, pat, containsPattern(jsonEscaped(search)))
	}

	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func scanEvent(scanner interface{ Scan(...any) error }) (events.Event, string, error) {
	var ev events.Event
	var kind, eid sql.NullString
	var dataJSON string
	if err := scanner.Scan(&ev.ID, &ev.Type, &ev.Level, &ev.V, &ev.TS, &kind, &eid, &dataJSON); err != nil {
		return events.Event{}, "", err
	}
	if kind.Valid && eid.Valid {
		ev.Entity = map[string]string{"kind": kind.String, "id": eid.String}
	}
	_ = json.Unmarshal([]byte(dataJSON), &ev.Data)
	if ev.Data == nil {
		ev.Data = map[string]any{}
	}
	return ev, dataJSON, nil
}

// Search performs keyset-paginated queries over activity.db events (newest first).
func (s *Service) Search(ctx context.Context, q Query) (Page, error) {
	if err := ValidateQuery(q); err != nil {
		return Page{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxPageLimit {
		limit = MaxPageLimit
	}

	whereSQL, args := buildWhere(q)
	args = append(args, limit+1)
	querySQL := fmt.Sprintf(
		"SELECT id, type, COALESCE(level, 'info'), v, ts, entity_kind, entity_id, data_json FROM events %s ORDER BY id DESC LIMIT ?",
		whereSQL,
	)

	rows, err := s.db.Activity.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()

	items := make([]events.Event, 0, limit)
	hasMore := false
	for rows.Next() {
		ev, _, err := scanEvent(rows)
		if err != nil {
			return Page{}, err
		}
		if len(items) == limit {
			hasMore = true
			break
		}
		items = append(items, ev)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}

	var nextBefore int64
	if hasMore && len(items) > 0 {
		nextBefore = items[len(items)-1].ID
	}
	return Page{Items: items, NextBeforeID: nextBefore}, nil
}

func (s *Service) Get(ctx context.Context, id int64) (events.Event, error) {
	row := s.db.Activity.QueryRowContext(
		ctx,
		"SELECT id, type, COALESCE(level, 'info'), v, ts, entity_kind, entity_id, data_json FROM events WHERE id = ?",
		id,
	)
	ev, _, err := scanEvent(row)
	return ev, err
}

func (s *Service) TypeCounts(ctx context.Context, since time.Time) ([]TypeCount, error) {
	var rows *sql.Rows
	var err error
	if !since.IsZero() {
		rows, err = s.db.Activity.QueryContext(
			ctx,
			"SELECT type, level, COUNT(*) FROM events WHERE ts >= ? GROUP BY type, level ORDER BY COUNT(*) DESC, type ASC",
			since.UTC().Format(eventTSFormat),
		)
	} else {
		rows, err = s.db.Activity.QueryContext(
			ctx,
			"SELECT type, level, COUNT(*) FROM events GROUP BY type, level ORDER BY COUNT(*) DESC, type ASC",
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TypeCount{}
	for rows.Next() {
		var tc TypeCount
		if err := rows.Scan(&tc.Type, &tc.Level, &tc.Count); err != nil {
			return nil, err
		}
		if strings.TrimSpace(tc.Level) == "" {
			tc.Level = "info"
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

// sanitizeCSVCell defends spreadsheet apps against CSV formula injection (= + - @ \t \r \n),
// including payloads prefixed with leading spaces.
func sanitizeCSVCell(s string) string {
	if len(s) == 0 {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + s
		}
	}
	return s
}

// HasMore reports whether more than limit matching events exist (used to flag truncated exports).
func (s *Service) HasMore(ctx context.Context, q Query, limit int) (bool, error) {
	if err := ValidateQuery(q); err != nil {
		return false, err
	}
	if limit <= 0 || limit > MaxExportRows {
		limit = MaxExportRows
	}
	whereSQL, args := buildWhere(q)
	querySQL := fmt.Sprintf("SELECT 1 FROM events %s ORDER BY id DESC LIMIT 1 OFFSET ?", whereSQL)
	var one int
	err := s.db.Activity.QueryRowContext(ctx, querySQL, append(append([]any{}, args...), limit)...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Export streams matching activity events as CSV or JSON array up to maxRows (capped at MaxExportRows).
func (s *Service) Export(ctx context.Context, q Query, w io.Writer, format string, maxRows int) (int, error) {
	if err := ValidateQuery(q); err != nil {
		return 0, err
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		format = "json"
	}
	if format != "csv" && format != "json" {
		return 0, errors.New("format must be csv or json")
	}
	if maxRows <= 0 || maxRows > MaxExportRows {
		maxRows = MaxExportRows
	}

	whereSQL, args := buildWhere(q)
	if whereSQL == "" {
		whereSQL = "WHERE id < ?"
	} else {
		whereSQL += " AND id < ?"
	}
	querySQL := fmt.Sprintf(
		"SELECT id, type, COALESCE(level, 'info'), v, ts, entity_kind, entity_id, data_json FROM events %s ORDER BY id DESC LIMIT ?",
		whereSQL,
	)
	// The rows are read in pages and the database connection is released before each page is written
	// out, so a client that reads slowly (or stops) never holds the single activity connection.
	type exportRow struct {
		ev      events.Event
		rawData string
	}
	nextPage := func(beforeID int64, limit int) ([]exportRow, error) {
		rows, err := s.db.Activity.QueryContext(ctx, querySQL, append(append([]any{}, args...), beforeID, limit)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		page := make([]exportRow, 0, limit)
		for rows.Next() {
			ev, rawData, err := scanEvent(rows)
			if err != nil {
				return nil, err
			}
			page = append(page, exportRow{ev: ev, rawData: rawData})
		}
		return page, rows.Err()
	}

	var cw *csv.Writer
	if format == "csv" {
		cw = csv.NewWriter(w)
		if err := cw.Write([]string{"id", "ts", "level", "type", "entity_kind", "entity_id", "data_json"}); err != nil {
			return 0, err
		}
	} else if _, err := io.WriteString(w, "[\n"); err != nil {
		return 0, err
	}

	written := 0
	beforeID := int64(math.MaxInt64)
	for written < maxRows {
		page, err := nextPage(beforeID, min(exportPageRows, maxRows-written))
		if err != nil {
			return written, err
		}
		if len(page) == 0 {
			break
		}
		beforeID = page[len(page)-1].ev.ID
		for _, row := range page {
			if cw != nil {
				ek, eid := "", ""
				if row.ev.Entity != nil {
					ek = row.ev.Entity["kind"]
					eid = row.ev.Entity["id"]
				}
				if err := cw.Write([]string{
					fmt.Sprintf("%d", row.ev.ID),
					sanitizeCSVCell(row.ev.TS),
					sanitizeCSVCell(row.ev.Level),
					sanitizeCSVCell(row.ev.Type),
					sanitizeCSVCell(ek),
					sanitizeCSVCell(eid),
					sanitizeCSVCell(row.rawData),
				}); err != nil {
					return written, err
				}
			} else {
				if written > 0 {
					if _, err := io.WriteString(w, ",\n"); err != nil {
						return written, err
					}
				}
				b, err := json.Marshal(row.ev)
				if err != nil {
					return written, err
				}
				if _, err := w.Write(b); err != nil {
					return written, err
				}
			}
			written++
		}
		if cw != nil {
			cw.Flush()
			if err := cw.Error(); err != nil {
				return written, err
			}
		}
	}
	if cw != nil {
		cw.Flush()
		return written, cw.Error()
	}
	if _, err := io.WriteString(w, "\n]\n"); err != nil {
		return written, err
	}
	return written, nil
}

// Prune deletes events older than before (when non-zero) and enforces maxRows (when > 0) in 5k batches.
func (s *Service) Prune(ctx context.Context, before time.Time, maxRows int) (int64, error) {
	var total int64

	if !before.IsZero() {
		cutoff := before.UTC().Format(eventTSFormat)
		for {
			var batch int64
			err := s.db.WriteActivity(ctx, func(tx *sql.Tx) error {
				res, err := tx.ExecContext(
					ctx,
					"DELETE FROM events WHERE id IN (SELECT id FROM events WHERE ts < ? ORDER BY id ASC LIMIT ?)",
					cutoff, pruneBatchSize,
				)
				if err != nil {
					return err
				}
				batch, _ = res.RowsAffected()
				return nil
			})
			if err != nil {
				return total, err
			}
			total += batch
			if batch < pruneBatchSize {
				break
			}
		}
	}

	if maxRows > 0 {
		for {
			var count int
			if err := s.db.Activity.QueryRowContext(ctx, "SELECT COUNT(*) FROM events").Scan(&count); err != nil {
				return total, err
			}
			excess := count - maxRows
			if excess <= 0 {
				break
			}
			del := excess
			if del > pruneBatchSize {
				del = pruneBatchSize
			}
			var batch int64
			err := s.db.WriteActivity(ctx, func(tx *sql.Tx) error {
				res, err := tx.ExecContext(
					ctx,
					"DELETE FROM events WHERE id IN (SELECT id FROM events ORDER BY id ASC LIMIT ?)",
					del,
				)
				if err != nil {
					return err
				}
				batch, _ = res.RowsAffected()
				return nil
			})
			if err != nil {
				return total, err
			}
			total += batch
			if batch == 0 {
				break
			}
		}
	}

	return total, nil
}
