package logring

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A line identical to a recent one (same level, message and attributes) is written at most
// repeatBurst times per repeatWindow; the next one written after that carries the count it hid.
const (
	repeatWindow  = 10 * time.Minute
	repeatBurst   = 3
	repeatMaxKeys = 1024
)

// Lines that differ only in their numbers and ids (a counter, a port, a request id) share one
// shape; a shape is written at most shapeBurst times per shapeWindow.
const (
	shapeWindow = time.Minute
	shapeBurst  = 100
)

var repeatNow = time.Now

type repeatState struct {
	start      time.Time
	count      int
	suppressed int
}

type repeatFilter struct {
	mu     sync.Mutex
	seen   map[string]*repeatState
	window time.Duration
	burst  int
}

func newRepeatFilter() *repeatFilter {
	return &repeatFilter{seen: make(map[string]*repeatState), window: repeatWindow, burst: repeatBurst}
}

func newShapeFilter() *repeatFilter {
	return &repeatFilter{seen: make(map[string]*repeatState), window: shapeWindow, burst: shapeBurst}
}

// shapeKey replaces every word that holds a digit with one marker.
func shapeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	i := 0
	for i < len(key) {
		c := key[i]
		if !isWordByte(c) {
			b.WriteByte(c)
			i++
			continue
		}
		j, digit := i, false
		for j < len(key) && isWordByte(key[j]) {
			if key[j] >= '0' && key[j] <= '9' {
				digit = true
			}
			j++
		}
		if digit {
			b.WriteByte('#')
		} else {
			b.WriteString(key[i:j])
		}
		i = j
	}
	return b.String()
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

const maxRepeatKeyLen = 512

func repeatKey(level, msg string, attrs map[string]any) string {
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(level)
	b.WriteByte(0)
	if len(msg) > 256 {
		b.WriteString(msg[:256])
	} else {
		b.WriteString(msg)
	}
	for _, k := range keys {
		if b.Len() >= maxRepeatKeyLen {
			break
		}
		v := fmt.Sprintf("%v", attrs[k])
		if len(v) > 128 {
			v = v[:128]
		}
		fmt.Fprintf(&b, "\x00%s=%s", k, v)
	}
	s := b.String()
	if len(s) > maxRepeatKeyLen {
		return s[:maxRepeatKeyLen]
	}
	return s
}

// repeatHashKey hashes the full level, message, and sorted attribute key/values without truncation
// so distinct errors sharing a long prefix (such as deep library paths) never collide.
func repeatHashKey(level, msg string, attrs map[string]any) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(level))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(msg))
	if len(attrs) > 0 {
		keys := make([]string, 0, len(attrs))
		for k := range attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(k))
			_, _ = h.Write([]byte{'='})
			_, _ = h.Write([]byte(fmt.Sprintf("%v", attrs[k])))
		}
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

// allow reports whether the line should be written and how many identical lines were hidden
// since the last one written.
func (f *repeatFilter) allow(key string) (bool, int) {
	now := repeatNow()
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.seen[key]
	if st == nil || now.Sub(st.start) >= f.window {
		hidden := 0
		if st != nil {
			hidden = st.suppressed
		}
		if st == nil && len(f.seen) >= repeatMaxKeys {
			for k, v := range f.seen {
				if now.Sub(v.start) >= f.window || v.suppressed == 0 {
					delete(f.seen, k)
				}
			}
			if len(f.seen) >= repeatMaxKeys {
				f.seen = make(map[string]*repeatState)
			}
		}
		f.seen[key] = &repeatState{start: now, count: 1}
		return true, hidden
	}
	st.count++
	if st.count <= f.burst {
		return true, 0
	}
	st.suppressed++
	return false, 0
}

// addSuppressed carries previously hidden counts forward when a downstream filter drops the line.
func (f *repeatFilter) addSuppressed(key string, delta int) {
	if delta <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if st := f.seen[key]; st != nil {
		st.suppressed += delta
	}
}
