package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Page sizes for list endpoints. A request that names a limit gets at most maxPageSize rows per call;
// lists that are returned whole are read from the database and written out listChunkSize rows at a time,
// so memory stays flat however large the library is.
const (
	defaultPageSize = 100
	maxPageSize     = 1000
	listChunkSize   = 500
)

// pageRequest is the limit/offset window a client asked for.
type pageRequest struct {
	Limit  int
	Offset int
}

// parsePageRequest reads ?limit=&offset=. paged is false when the client sent neither, which keeps the
// endpoint's original response shape.
func parsePageRequest(q url.Values) (page pageRequest, paged bool, ok bool) {
	rawLimit, rawOffset := strings.TrimSpace(q.Get("limit")), strings.TrimSpace(q.Get("offset"))
	if rawLimit == "" && rawOffset == "" {
		return pageRequest{}, false, true
	}
	page.Limit = defaultPageSize
	if rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 {
			return pageRequest{}, true, false
		}
		page.Limit = min(n, maxPageSize)
	}
	if rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			return pageRequest{}, true, false
		}
		page.Offset = n
	}
	return page, true, true
}

// pagedList is the envelope returned when a client pages through a list.
type pagedList struct {
	Items  any `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func writePagedList(w http.ResponseWriter, items any, total int, page pageRequest) {
	writeJSON(w, http.StatusOK, pagedList{Items: items, Total: total, Limit: page.Limit, Offset: page.Offset})
}

// jsonArrayWriter writes a JSON array one element at a time, so a long list never exists as a single
// encoded buffer in memory.
type jsonArrayWriter struct {
	w       http.ResponseWriter
	buf     *bufio.Writer
	enc     *json.Encoder
	started bool
	count   int
}

func newJSONArrayWriter(w http.ResponseWriter) *jsonArrayWriter {
	buf := bufio.NewWriterSize(w, 32<<10)
	return &jsonArrayWriter{w: w, buf: buf, enc: json.NewEncoder(buf)}
}

func (a *jsonArrayWriter) start() {
	if a.started {
		return
	}
	a.started = true
	a.w.Header().Set("Content-Type", "application/json")
	a.w.WriteHeader(http.StatusOK)
	_ = a.buf.WriteByte('[')
}

// Started reports whether any part of the response has been written.
func (a *jsonArrayWriter) Started() bool { return a.started }

// Add appends one element.
func (a *jsonArrayWriter) Add(v any) {
	a.start()
	if a.count > 0 {
		_ = a.buf.WriteByte(',')
	}
	a.count++
	_ = a.enc.Encode(v)
}

// Close ends the array and flushes it to the client.
func (a *jsonArrayWriter) Close() {
	a.start()
	_, _ = a.buf.WriteString("]\n")
	_ = a.buf.Flush()
}

// Abort drops the connection after part of the array was sent, so the client sees a failed transfer
// instead of a list that silently stops early.
func (a *jsonArrayWriter) Abort() {
	_ = a.buf.Flush()
	panic(http.ErrAbortHandler)
}

// listSource reads one kind of library row newest first in keyset pages: fetch returns up to limit
// rows with an id below beforeID (0 = from the newest), page returns an offset window, count the total.
type listSource[T any] struct {
	fetch func(beforeID int64, limit int) ([]T, error)
	page  func(limit, offset int) ([]T, error)
	count func() (int, error)
	id    func(T) int64
}

// serveTitleList answers a library list request. Without limit/offset it returns the whole list as a
// JSON array, read and written listChunkSize rows at a time. With them it returns one page in a
// {items,total,limit,offset} envelope. visible is nil for accounts that may see every title.
func serveTitleList[T any](w http.ResponseWriter, r *http.Request, chunk int, visible map[int64]bool, src listSource[T], failure string) {
	page, paged, ok := parsePageRequest(r.URL.Query())
	if !ok {
		writeError(w, http.StatusBadRequest, "limit must be a positive number and offset must not be negative")
		return
	}
	if paged && visible == nil {
		items, err := src.page(page.Limit, page.Offset)
		if err != nil {
			writeError(w, http.StatusInternalServerError, failure)
			return
		}
		total, err := src.count()
		if err != nil {
			writeError(w, http.StatusInternalServerError, failure)
			return
		}
		writePagedList(w, items, total, page)
		return
	}

	out := newJSONArrayWriter(w)
	window := []T{}
	total := 0
	var beforeID int64
	for {
		rows, err := src.fetch(beforeID, chunk)
		if err != nil {
			if !out.Started() {
				writeError(w, http.StatusInternalServerError, failure)
				return
			}
			out.Abort()
		}
		for _, row := range rows {
			if visible != nil && !visible[src.id(row)] {
				continue
			}
			switch {
			case !paged:
				out.Add(row)
			case total >= page.Offset && len(window) < page.Limit:
				window = append(window, row)
			}
			total++
		}
		if len(rows) < chunk {
			break
		}
		beforeID = src.id(rows[len(rows)-1])
	}
	if paged {
		writePagedList(w, window, total, page)
		return
	}
	out.Close()
}

// queryFlag reports whether a boolean query parameter is switched on.
func queryFlag(q url.Values, name string) bool {
	v := q.Get(name)
	return v == "1" || v == "true"
}
