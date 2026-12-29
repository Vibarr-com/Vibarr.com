package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/player"
)

const (
	watchPageDefaultLimit = 120
	watchPageMaxLimit     = 500
	watchPageMaxQueryLen  = 120
)

// watchPage is one page request for the Watch catalogue. The zero value means "not paged":
// the whole catalogue in one answer, as older clients expect.
type watchPage struct {
	paged  bool
	query  string // lower-cased
	title  int64  // only this library title, when > 0
	sort   string // title | year
	desc   bool
	offset int
	limit  int
}

// parseWatchPage reads limit, offset, q, title_id, sort (title|year) and order (asc|desc). Paging
// is on only when limit is present; limit and offset count titles, never single files.
func parseWatchPage(r *http.Request) watchPage {
	qv := r.URL.Query()
	raw := strings.TrimSpace(qv.Get("limit"))
	if raw == "" {
		return watchPage{}
	}
	p := watchPage{paged: true, sort: "title", limit: watchPageDefaultLimit}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		p.limit = min(n, watchPageMaxLimit)
	}
	if n, err := strconv.Atoi(strings.TrimSpace(qv.Get("offset"))); err == nil && n > 0 {
		p.offset = n
	}
	if strings.EqualFold(strings.TrimSpace(qv.Get("sort")), "year") {
		p.sort = "year"
		p.desc = true
	}
	switch strings.ToLower(strings.TrimSpace(qv.Get("order"))) {
	case "asc":
		p.desc = false
	case "desc":
		p.desc = true
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(qv.Get("title_id")), 10, 64); err == nil && n > 0 {
		p.title = n
	}
	q := []rune(strings.ToLower(strings.TrimSpace(qv.Get("q"))))
	if len(q) > watchPageMaxQueryLen {
		q = q[:watchPageMaxQueryLen]
	}
	p.query = string(q)
	return p
}

func isASCIIText(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func likeContains(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func watchFileGroupKey(f player.MediaFile) string {
	mt := "movie"
	if f.MediaType == "tv" {
		mt = "tv"
	}
	if f.TitleID > 0 {
		return mt + "#" + strconv.FormatInt(f.TitleID, 10)
	}
	name := strings.ToLower(f.Title)
	if name == "" {
		name = strings.ToLower(f.Name)
	}
	if mt == "tv" {
		return "tv:" + name
	}
	return "movie:" + name + ":" + strconv.Itoa(f.Year)
}

// pageWatchFiles groups files by title, keeps the titles matching the search, sorts them and
// returns the files of one page of titles plus the number of matching titles. A title is never
// split across pages, so a series always arrives with all its episodes.
func pageWatchFiles(files []player.MediaFile, p watchPage) ([]player.MediaFile, int) {
	type group struct {
		title string
		year  int
		hit   bool
		files []player.MediaFile
	}
	byKey := map[string]*group{}
	groups := []*group{}
	for _, f := range files {
		key := watchFileGroupKey(f)
		g := byKey[key]
		if g == nil {
			title := f.Title
			if title == "" {
				title = f.Name
			}
			g = &group{title: strings.ToLower(title), year: f.Year}
			byKey[key] = g
			groups = append(groups, g)
		}
		if g.year == 0 {
			g.year = f.Year
		}
		if p.title > 0 && f.TitleID != p.title {
			// not the title asked for
		} else if p.query == "" || strings.Contains(g.title, p.query) ||
			strings.Contains(strings.ToLower(f.EpisodeName), p.query) ||
			strings.Contains(strings.ToLower(f.RelPath), p.query) {
			g.hit = true
		}
		g.files = append(g.files, f)
	}
	kept := groups[:0]
	for _, g := range groups {
		if g.hit {
			kept = append(kept, g)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if p.desc {
			a, b = b, a
		}
		if p.sort == "year" && a.year != b.year {
			return a.year < b.year
		}
		return a.title < b.title
	})
	total := len(kept)
	out := []player.MediaFile{}
	for i := p.offset; i < total && i < p.offset+p.limit; i++ {
		g := kept[i]
		sort.SliceStable(g.files, func(x, y int) bool {
			if g.files[x].Season != g.files[y].Season {
				return g.files[x].Season < g.files[y].Season
			}
			if g.files[x].Episode != g.files[y].Episode {
				return g.files[x].Episode < g.files[y].Episode
			}
			return g.files[x].RelPath < g.files[y].RelPath
		})
		out = append(out, g.files...)
	}
	return out, total
}
