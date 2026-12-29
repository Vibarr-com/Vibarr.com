package logring

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultCapacity = 2000

// MaxMsgBytes / MaxAttrStringBytes cap a single entry so a pathological log call (e.g. a dumped HTTP body)
// can never inflate the 2000-entry ring, the disk file, or remote sink payloads without bound.
const (
	MaxMsgBytes        = 8 << 10
	MaxAttrStringBytes = 2 << 10
	MaxEntryAttrBytes  = 32 << 10
	maxAttrsPerEntry   = 64
)

func capString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return truncateUTF8(s, max) + "…[truncated]"
}

// capAttrs bounds attribute count, every string value and the size of all attributes together.
// Short values are kept first so an oversized one cannot push out the error text beside it.
func capAttrs(attrs map[string]any) map[string]any {
	if len(attrs) == 0 {
		return attrs
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		bi, bj := isBulkyAttr(attrs[keys[i]]), isBulkyAttr(attrs[keys[j]])
		if bi != bj {
			return !bi
		}
		return keys[i] < keys[j]
	})
	budget := MaxEntryAttrBytes
	out := make(map[string]any, min(len(attrs), maxAttrsPerEntry))
	for _, k := range keys {
		if len(out) >= maxAttrsPerEntry || budget <= 0 {
			out["_attrs_truncated"] = true
			break
		}
		name := capString(k, 128)
		budget -= len(name)
		out[name] = capAttrValue(attrs[k], 0, &budget)
	}
	if budget <= 0 {
		out["_attrs_truncated"] = true
	}
	return out
}

func isBulkyAttr(v any) bool {
	switch t := v.(type) {
	case string:
		return len(t) > 256
	case map[string]any, map[string]string, []any, []string:
		return true
	}
	return false
}

func capBudgetString(s string, budget *int) string {
	s = capString(s, MaxAttrStringBytes)
	if len(s) > *budget {
		s = truncateUTF8(s, max(*budget, 0)) + "…[truncated]"
	}
	*budget -= len(s)
	return s
}

func capAttrValue(v any, depth int, budget *int) any {
	switch t := v.(type) {
	case string:
		return capBudgetString(t, budget)
	case map[string]any:
		if depth > 2 {
			return "[truncated]"
		}
		m := make(map[string]any, min(len(t), maxAttrsPerEntry))
		for k, vv := range t {
			if len(m) >= maxAttrsPerEntry || *budget <= 0 {
				break
			}
			*budget -= len(k)
			m[k] = capAttrValue(vv, depth+1, budget)
		}
		return m
	case map[string]string:
		m := make(map[string]string, min(len(t), maxAttrsPerEntry))
		for k, vv := range t {
			if len(m) >= maxAttrsPerEntry || *budget <= 0 {
				break
			}
			*budget -= len(k)
			m[k] = capBudgetString(vv, budget)
		}
		return m
	case []any:
		if depth > 2 {
			return "[truncated]"
		}
		s := make([]any, 0, min(len(t), maxAttrsPerEntry))
		for _, vv := range t {
			if len(s) >= maxAttrsPerEntry || *budget <= 0 {
				break
			}
			s = append(s, capAttrValue(vv, depth+1, budget))
		}
		return s
	case []string:
		s := make([]string, 0, min(len(t), maxAttrsPerEntry))
		for _, vv := range t {
			if len(s) >= maxAttrsPerEntry || *budget <= 0 {
				break
			}
			s = append(s, capBudgetString(vv, budget))
		}
		return s
	default:
		*budget -= 8
		return v
	}
}

// Entry is a single structured log line captured in memory for the live System Logs console.
type Entry struct {
	Seq    int64          `json:"seq"`
	TS     string         `json:"ts"`
	Level  string         `json:"level"` // debug | info | warn | error
	Source string         `json:"source,omitempty"`
	Msg    string         `json:"msg"`
	Attrs  map[string]any `json:"attrs,omitempty"`
}

// Ring is a bounded, thread-safe in-memory log buffer with non-blocking SSE fan-out.
type Ring struct {
	mu       sync.RWMutex
	cap      int
	buf      []Entry
	head     int // index of oldest entry when full
	count    int
	nextSeq  int64
	subs     map[chan Entry]struct{}
	mirror   func(Entry)
	minLevel slog.LevelVar
}

// SetMinLevel updates the minimum slog level admitted by Handlers backed by this Ring.
func (r *Ring) SetMinLevel(level string) {
	if r == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		r.minLevel.Set(slog.LevelDebug)
	case "warn", "warning":
		r.minLevel.Set(slog.LevelWarn)
	case "error":
		r.minLevel.Set(slog.LevelError)
	default:
		r.minLevel.Set(slog.LevelInfo)
	}
}

// MinLevel returns the current minimum slog level configured on this Ring.
func (r *Ring) MinLevel() slog.Level {
	if r == nil {
		return slog.LevelInfo
	}
	return r.minLevel.Level()
}

var (
	globalMu   sync.RWMutex
	globalRing = New(DefaultCapacity)
)

// Default returns the process-wide Ring used by the live System Logs console.
func Default() *Ring {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return globalRing
}

func New(capacity int) *Ring {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Ring{
		cap:  capacity,
		buf:  make([]Entry, capacity),
		subs: make(map[chan Entry]struct{}),
	}
}

func (r *Ring) SetMirror(fn func(Entry)) {
	r.mu.Lock()
	r.mirror = fn
	r.mu.Unlock()
}

func (r *Ring) Clear() {
	r.mu.Lock()
	r.head = 0
	r.count = 0
	r.mu.Unlock()
}

func (r *Ring) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.count
}

func (r *Ring) Capacity() int {
	return r.cap
}

func (r *Ring) Append(level, source, msg string, attrs map[string]any) Entry {
	r.mu.Lock()
	r.nextSeq++
	e := Entry{
		Seq:    r.nextSeq,
		TS:     time.Now().UTC().Format(time.RFC3339Nano),
		Level:  strings.ToLower(strings.TrimSpace(level)),
		Source: capString(source, 128),
		Msg:    capString(ScrubString(msg), MaxMsgBytes),
		Attrs:  capAttrs(attrs),
	}
	if e.Level == "" {
		e.Level = "info"
	}
	if r.count < r.cap {
		idx := (r.head + r.count) % r.cap
		r.buf[idx] = e
		r.count++
	} else {
		r.buf[r.head] = e
		r.head = (r.head + 1) % r.cap
	}
	subs := make([]chan Entry, 0, len(r.subs))
	for ch := range r.subs {
		subs = append(subs, ch)
	}
	mirror := r.mirror
	r.mu.Unlock()

	if mirror != nil {
		mirror(e)
	}
	for _, ch := range subs {
		select {
		case ch <- e:
		default:
			// Slow subscriber never blocks logger callers.
		}
	}
	return e
}

func levelRank(lvl string) int {
	switch strings.ToLower(strings.TrimSpace(lvl)) {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn", "warning":
		return 2
	case "error":
		return 3
	default:
		return -1
	}
}

// List returns matching entries ordered oldest -> newest (capped at limit, returning the newest limit matches).
func (r *Ring) List(minLevel, query string, afterSeq int64, limit int) []Entry {
	if limit <= 0 || limit > r.cap {
		limit = 200
	}
	minRank := levelRank(minLevel)
	q := strings.ToLower(strings.TrimSpace(query))

	r.mu.RLock()
	matched := make([]Entry, 0, r.count)
	for i := 0; i < r.count; i++ {
		e := r.buf[(r.head+i)%r.cap]
		if afterSeq > 0 && e.Seq <= afterSeq {
			continue
		}
		if minRank >= 0 && levelRank(e.Level) < minRank {
			continue
		}
		if q != "" && !matchesQuery(e, q) {
			continue
		}
		matched = append(matched, e)
	}
	r.mu.RUnlock()

	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched
}

func matchesQuery(e Entry, q string) bool {
	if strings.Contains(strings.ToLower(e.Msg), q) || strings.Contains(strings.ToLower(e.Source), q) {
		return true
	}
	for k, v := range e.Attrs {
		if strings.Contains(strings.ToLower(k), q) || strings.Contains(strings.ToLower(fmt.Sprint(v)), q) {
			return true
		}
	}
	return false
}

// Subscribe returns a buffered channel receiving live log entries plus an unsubscribe func.
func (r *Ring) Subscribe() (chan Entry, func()) {
	ch := make(chan Entry, 128)
	r.mu.Lock()
	r.subs[ch] = struct{}{}
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		delete(r.subs, ch)
		r.mu.Unlock()
	}
}

// Handler wraps an underlying slog.Handler and mirrors every handled record into a Ring.
type Handler struct {
	next   slog.Handler
	ring   *Ring
	attrs  []slog.Attr
	groups []string
	repeat *repeatFilter
	shape  *repeatFilter
}

func NewSlogHandler(next slog.Handler, ring *Ring) *Handler {
	if ring == nil {
		ring = Default()
	}
	return &Handler{next: next, ring: ring, repeat: newRepeatFilter(), shape: newShapeFilter()}
}

func (h *Handler) Enabled(ctx context.Context, lvl slog.Level) bool {
	if h.ring != nil && lvl >= h.ring.MinLevel() {
		return true
	}
	if h.next != nil {
		return h.next.Enabled(ctx, lvl)
	}
	return lvl >= slog.LevelInfo
}

func (h *Handler) Handle(ctx context.Context, rec slog.Record) error {
	attrs := map[string]any{}
	prefix := ""
	if len(h.groups) > 0 {
		prefix = strings.Join(h.groups, ".") + "."
	}
	for _, a := range h.attrs {
		attrs[prefix+a.Key] = ScrubAttr(a.Key, a.Value.Any())
	}
	rec.Attrs(func(a slog.Attr) bool {
		attrs[prefix+a.Key] = ScrubAttr(a.Key, a.Value.Any())
		return true
	})
	if len(attrs) == 0 {
		attrs = nil
	}
	lvl := "info"
	switch {
	case rec.Level >= slog.LevelError:
		lvl = "error"
	case rec.Level >= slog.LevelWarn:
		lvl = "warn"
	case rec.Level < slog.LevelInfo:
		lvl = "debug"
	}
	var hidden int
	if h.repeat != nil {
		exactKey := repeatHashKey(lvl, rec.Message, attrs)
		ok, n := h.repeat.allow(exactKey)
		if !ok {
			return nil
		}
		hidden = n
		if h.shape != nil {
			sk := shapeKey(repeatKey(lvl, rec.Message, attrs))
			if ok, n = h.shape.allow(sk); !ok {
				if hidden > 0 {
					h.shape.addSuppressed(sk, hidden)
				}
				return nil
			}
			hidden += n
		}
		if hidden > 0 {
			if attrs == nil {
				attrs = map[string]any{}
			}
			attrs["repeated_times_hidden"] = hidden
		}
	}
	h.ring.Append(lvl, "vibarr", rec.Message, attrs)
	if h.next != nil && h.next.Enabled(ctx, rec.Level) {
		out := slog.NewRecord(rec.Time, rec.Level, ScrubString(rec.Message), rec.PC)
		rec.Attrs(func(a slog.Attr) bool {
			out.AddAttrs(scrubSlogAttr(a))
			return true
		})
		if hidden > 0 {
			out.AddAttrs(slog.Int("repeated_times_hidden", hidden))
		}
		return h.next.Handle(ctx, out)
	}
	return nil
}

func scrubSlogAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup && !isSensitiveAttrKey(a.Key) {
		group := v.Group()
		cp := make([]slog.Attr, len(group))
		for i, g := range group {
			cp[i] = scrubSlogAttr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(cp...)}
	}
	return slog.Any(a.Key, ScrubAttr(a.Key, v.Any()))
}

func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := make([]slog.Attr, len(h.attrs), len(h.attrs)+len(attrs))
	copy(cp, h.attrs)
	cp = append(cp, attrs...)
	var next slog.Handler
	if h.next != nil {
		scrubbed := make([]slog.Attr, len(attrs))
		for i, a := range attrs {
			scrubbed[i] = scrubSlogAttr(a)
		}
		next = h.next.WithAttrs(scrubbed)
	}
	return &Handler{next: next, ring: h.ring, attrs: cp, groups: h.groups, repeat: h.repeat, shape: h.shape}
}

func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	cp := make([]string, len(h.groups), len(h.groups)+1)
	copy(cp, h.groups)
	cp = append(cp, name)
	var next slog.Handler
	if h.next != nil {
		next = h.next.WithGroup(name)
	}
	return &Handler{next: next, ring: h.ring, attrs: h.attrs, groups: cp, repeat: h.repeat, shape: h.shape}
}
