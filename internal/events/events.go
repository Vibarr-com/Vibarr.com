package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type Event struct {
	ID     int64             `json:"id"`
	Type   string            `json:"type"`
	Level  string            `json:"level"`
	V      int               `json:"v"`
	TS     string            `json:"ts"`
	Entity map[string]string `json:"entity,omitempty"`
	Data   map[string]any    `json:"data"`
}

// LevelFor maps an event type to its severity level ("info", "warn", or "error").
func LevelFor(eventType string) string {
	t := strings.ToLower(strings.TrimSpace(eventType))
	if strings.Contains(t, "failed") || strings.HasSuffix(t, ".error") || strings.Contains(t, "_error") {
		return "error"
	}
	if strings.Contains(t, "brake") || strings.Contains(t, "cancelled") || strings.Contains(t, "strike") ||
		strings.Contains(t, "denied") || strings.Contains(t, "blocked") || strings.Contains(t, "bypassed") ||
		strings.Contains(t, "partial") {
		return "warn"
	}
	return "info"
}

type Bus struct {
	db           *db.Manager
	pubMu        sync.Mutex // serializes insert + fan-out so subscribers receive monotonic event IDs
	mu           sync.RWMutex
	subs         map[chan Event]struct{}
	beforeFanout func(id int64) // optional test hook between DB insert and fan-out
}

func NewBus(dbm *db.Manager) *Bus {
	return &Bus{
		db:   dbm,
		subs: make(map[chan Event]struct{}),
	}
}

// collapsedEventTypes are raised again on every automatic retry. A repeat identical to the newest
// event of the same item replaces it, so an outage leaves one row per item instead of one per retry.
var collapsedEventTypes = map[string]bool{
	"download.provider_paused": true,
}

func (b *Bus) Publish(ctx context.Context, eventType string, data map[string]any, entityKind, entityID string) (Event, error) {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return Event{}, err
	}
	ts := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	level := LevelFor(eventType)

	b.pubMu.Lock()
	defer b.pubMu.Unlock()

	var id int64
	err = b.db.WriteActivity(ctx, func(tx *sql.Tx) error {
		if collapsedEventTypes[eventType] && entityKind != "" && entityID != "" {
			var prevID int64
			var prevType, prevData string
			if tx.QueryRowContext(ctx,
				"SELECT id, type, data_json FROM events WHERE entity_kind = ? AND entity_id = ? ORDER BY id DESC LIMIT 1",
				entityKind, entityID,
			).Scan(&prevID, &prevType, &prevData) == nil && prevType == eventType && prevData == string(raw) {
				if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE id = ?", prevID); err != nil {
					return err
				}
			}
		}
		res, err := tx.ExecContext(
			ctx,
			"INSERT INTO events (type, level, v, ts, entity_kind, entity_id, data_json) VALUES (?, ?, 1, ?, ?, ?, ?)",
			eventType, level, ts, nullStr(entityKind), nullStr(entityID), string(raw),
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return Event{}, err
	}

	ev := Event{ID: id, Type: eventType, Level: level, V: 1, TS: ts, Data: data}
	if entityKind != "" && entityID != "" {
		ev.Entity = map[string]string{"kind": entityKind, "id": entityID}
	}
	if b.beforeFanout != nil {
		b.beforeFanout(id)
	}

	b.mu.RLock()
	var overflowed []chan Event
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
			overflowed = append(overflowed, ch)
		}
	}
	b.mu.RUnlock()
	// Close lagging subscribers so SSE clients reconnect with Last-Event-ID and replay missed events.
	if len(overflowed) > 0 {
		b.mu.Lock()
		for _, ch := range overflowed {
			if _, ok := b.subs[ch]; ok {
				delete(b.subs, ch)
				close(ch)
			}
		}
		b.mu.Unlock()
	}

	return ev, nil
}

// PublishEphemeral fans out a live SSE event (ID=0) without writing to activity.db (used for high-frequency transcode progress).
func (b *Bus) PublishEphemeral(eventType string, data map[string]any, entityKind, entityID string) {
	if data == nil {
		data = map[string]any{}
	}
	ev := Event{
		ID:    0,
		Type:  eventType,
		Level: LevelFor(eventType),
		V:     1,
		TS:    time.Now().UTC().Format(time.RFC3339Nano),
		Data:  data,
	}
	if entityKind != "" && entityID != "" {
		ev.Entity = map[string]string{"kind": entityKind, "id": entityID}
	}
	b.mu.RLock()
	for ch := range b.subs {
		// Reserve the upper half of each subscriber buffer for persisted events.
		if len(ch) >= cap(ch)/2 {
			continue
		}
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.RUnlock()
}

func (b *Bus) ListRecent(ctx context.Context, sinceID int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := b.db.Activity.QueryContext(
		ctx,
		"SELECT id, type, COALESCE(level, 'info'), v, ts, entity_kind, entity_id, data_json FROM events WHERE id > ? ORDER BY id ASC LIMIT ?",
		sinceID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		var ev Event
		var kind, eid sql.NullString
		var dataJSON string
		if err := rows.Scan(&ev.ID, &ev.Type, &ev.Level, &ev.V, &ev.TS, &kind, &eid, &dataJSON); err != nil {
			return nil, err
		}
		if kind.Valid && eid.Valid {
			ev.Entity = map[string]string{"kind": kind.String, "id": eid.String}
		}
		_ = json.Unmarshal([]byte(dataJSON), &ev.Data)
		if ev.Data == nil {
			ev.Data = map[string]any{}
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ListLatest returns the newest limit events ordered oldest-to-newest.
func (b *Bus) ListLatest(ctx context.Context, limit int) ([]Event, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := b.db.Activity.QueryContext(
		ctx,
		"SELECT id, type, COALESCE(level, 'info'), v, ts, entity_kind, entity_id, data_json FROM events ORDER BY id DESC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		var ev Event
		var kind, eid sql.NullString
		var dataJSON string
		if err := rows.Scan(&ev.ID, &ev.Type, &ev.Level, &ev.V, &ev.TS, &kind, &eid, &dataJSON); err != nil {
			return nil, err
		}
		if kind.Valid && eid.Valid {
			ev.Entity = map[string]string{"kind": kind.String, "id": eid.String}
		}
		_ = json.Unmarshal([]byte(dataJSON), &ev.Data)
		if ev.Data == nil {
			ev.Data = map[string]any{}
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (b *Bus) Subscribe() (chan Event, func()) {
	ch := make(chan Event, 128)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()

	cancel := func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
	return ch, cancel
}

// SubscriberCount reports live subscriptions (used by health checks and leak tests).
func (b *Bus) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}
