package hunt

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/scanner"
)

// Downgrade names the file a manual grab would replace and the lower-quality release replacing it.
type Downgrade struct {
	Current   string `json:"current"`
	Candidate string `json:"candidate"`
}

// MovieGrabDowngrade reports whether the cached candidate is lower quality than the file already
// in the movie slot, judged by the profile the candidate was ranked with. nil means it is not.
func (s *Service) MovieGrabDowngrade(ctx context.Context, movieID, slotID int64, candidateID string) (*Downgrade, error) {
	return s.grabDowngrade(ctx, candidateID, `
		SELECT sl.measured_quality, sl.file_path, sl.file_size_bytes,
		       COALESCE((SELECT d.release_title FROM downloads d WHERE d.slot_id = sl.id AND d.state = 'imported' ORDER BY d.id DESC LIMIT 1), '')
		FROM slots sl
		WHERE sl.id = ? AND sl.title_id = ? AND sl.status = 'available' AND sl.file_path != ''`, slotID, movieID)
}

// EpisodeGrabDowngrade is MovieGrabDowngrade for one episode. A season pack is checked against
// every episode it covers, because importing it replaces their files too.
func (s *Service) EpisodeGrabDowngrade(ctx context.Context, titleID, epID int64, candidateID string) (*Downgrade, error) {
	if first, last, ok := s.packSeasons(candidateID); ok {
		return s.seasonsGrabDowngrade(ctx, titleID, first, last, candidateID)
	}
	return s.grabDowngrade(ctx, candidateID, `
		SELECT e.measured_quality, e.file_path, e.file_size_bytes,
		       COALESCE((SELECT d.release_title FROM downloads d WHERE d.episode_id = e.id AND d.state = 'imported' ORDER BY d.id DESC LIMIT 1), '')
		FROM episodes e
		WHERE e.id = ? AND e.title_id = ? AND e.status = 'available' AND e.file_path != ''`, epID, titleID)
}

// SeasonGrabDowngrade checks a season pack against every episode of the season that has a file.
func (s *Service) SeasonGrabDowngrade(ctx context.Context, titleID int64, seasonNumber int, candidateID string) (*Downgrade, error) {
	first, last := seasonNumber, seasonNumber
	if pf, pl, ok := s.packSeasons(candidateID); ok {
		first, last = min(first, pf), max(last, pl)
	}
	return s.seasonsGrabDowngrade(ctx, titleID, first, last, candidateID)
}

func (s *Service) seasonsGrabDowngrade(ctx context.Context, titleID int64, first, last int, candidateID string) (*Downgrade, error) {
	return s.grabDowngrade(ctx, candidateID, `
		SELECT e.measured_quality, e.file_path, e.file_size_bytes,
		       COALESCE((SELECT d.release_title FROM downloads d WHERE d.episode_id = e.id AND d.state = 'imported' ORDER BY d.id DESC LIMIT 1), '')
		FROM episodes e
		WHERE e.title_id = ? AND e.season_number BETWEEN ? AND ? AND e.status = 'available' AND e.file_path != ''
		ORDER BY e.season_number, e.episode_number`, titleID, first, last)
}

// packSeasons returns the seasons a cached season-pack candidate covers.
func (s *Service) packSeasons(candidateID string) (first, last int, ok bool) {
	cand, found := s.store.Get(strings.TrimSpace(candidateID))
	if !found {
		return 0, 0, false
	}
	safeTitle := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(cand.ReleaseTitle)
	p := scanner.ParseFilename(safeTitle+".mkv", 0)
	if !p.IsSeasonPack || p.Season <= 0 {
		return 0, 0, false
	}
	return p.Season, max(p.Season, p.SeasonEnd), true
}

type fileQuality struct {
	resolution, source string
}

func (q fileQuality) label() string {
	parts := make([]string, 0, 2)
	if resRank(q.resolution) > 0 {
		parts = append(parts, q.resolution)
	}
	if name := sourceDisplayNames[q.source]; name != "" {
		parts = append(parts, name)
	}
	return strings.Join(parts, " ")
}

var sourceDisplayNames = map[string]string{
	"br_disk": "BluRay disc", "remux": "Remux", "bluray": "BluRay", "web-dl": "WEB", "webrip": "WEBRip",
	"hdtv": "HDTV", "dvdrip": "DVD", "screener": "Screener", "cam": "Cam",
}

var sourceLadder = map[string]int{
	"cam": 1, "screener": 2, "dvdrip": 3, "hdtv": 4, "webrip": 5, "web-dl": 6, "bluray": 7, "remux": 8, "br_disk": 8,
}

func (s *Service) grabDowngrade(ctx context.Context, candidateID, query string, args ...any) (*Downgrade, error) {
	cand, ok := s.store.Get(strings.TrimSpace(candidateID))
	if !ok {
		return nil, nil
	}
	rows, err := s.db.Main.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var files []fileQuality
	for rows.Next() {
		var measured, filePath, lastRelease string
		var sizeBytes int64
		if err := rows.Scan(&measured, &filePath, &sizeBytes, &lastRelease); err != nil {
			_ = rows.Close()
			return nil, err
		}
		files = append(files, currentFileQuality(measured, filePath, lastRelease, sizeBytes))
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(files) == 0 {
		return nil, nil
	}
	prof, err := decision.ResolveOrStrict(ctx, s.db, cand.ProfileID, defaultProfileID)
	if err != nil {
		return nil, err
	}
	parsed := decision.Parse(cand.ReleaseTitle, cand.SizeGB)
	candQ := fileQuality{resolution: strings.ToLower(strings.TrimSpace(parsed.Resolution)), source: strings.ToLower(strings.TrimSpace(parsed.Source))}
	for _, cur := range files {
		if isQualityDowngrade(cur, candQ, prof) {
			candLabel := candQ.label()
			if candLabel == "" {
				candLabel = cand.ReleaseTitle
			}
			return &Downgrade{Current: cur.label(), Candidate: candLabel}, nil
		}
	}
	return nil, nil
}

func currentFileQuality(measuredJSON, filePath, lastRelease string, sizeBytes int64) fileQuality {
	var mq struct {
		Resolution string `json:"resolution"`
		Source     string `json:"source"`
	}
	_ = json.Unmarshal([]byte(measuredJSON), &mq)
	q := fileQuality{resolution: strings.ToLower(strings.TrimSpace(mq.Resolution)), source: strings.ToLower(strings.TrimSpace(mq.Source))}
	sizeGB := float64(sizeBytes) / (1 << 30)
	for _, name := range []string{filePath, lastRelease} {
		if name == "" || (resRank(q.resolution) > 0 && sourceLadder[q.source] > 0) {
			continue
		}
		parsed := decision.Parse(name, sizeGB)
		if resRank(q.resolution) == 0 {
			q.resolution = strings.ToLower(strings.TrimSpace(parsed.Resolution))
		}
		if sourceLadder[q.source] == 0 {
			q.source = strings.ToLower(strings.TrimSpace(parsed.Source))
		}
	}
	return q
}

// isQualityDowngrade: a lower resolution is always a downgrade; at the same resolution (or when the
// release names none) a lower source is, ordered by the profile's preferred sources when it lists both.
func isQualityDowngrade(cur, cand fileQuality, prof decision.IntentProfile) bool {
	curRes, candRes := resRank(cur.resolution), resRank(cand.resolution)
	if curRes == 0 {
		return false
	}
	if candRes > 0 && candRes != curRes {
		return candRes < curRes
	}
	curIdx, candIdx := sourceIndex(prof.PreferredSources, cur.source), sourceIndex(prof.PreferredSources, cand.source)
	if curIdx >= 0 && candIdx >= 0 {
		return candIdx > curIdx
	}
	curSrc, candSrc := sourceLadder[cur.source], sourceLadder[cand.source]
	if curSrc == 0 {
		return false
	}
	if candSrc == 0 {
		return candRes == 0
	}
	return candSrc < curSrc
}
