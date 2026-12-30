package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

// SafeName sanitizes a single path segment for macOS, Linux, and Windows filesystems,
// stripping control chars, invalid UTF-8 bytes, zero-width marks, and Unicode BiDi override runes.
func SafeName(raw string) string {
	s := strings.Map(func(r rune) rune {
		if r == utf8.RuneError || r < 0x20 || (r >= 0x7f && r <= 0x9f) ||
			(r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) || r == 0xfeff {
			return -1
		}
		return r
	}, raw)
	s = unsafeNameReplacer.Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	// Strip BOTH leading and trailing dots/spaces so titles like ".hack//SIGN" or "...And Justice for All"
	// never produce invisible Unix dotfiles/dotdirs skipped by media scanners, and Windows stays valid.
	s = strings.Trim(s, ". ")
	if s == "" || s == "." || s == ".." {
		return "Untitled"
	}
	stem := s
	if dot := strings.IndexByte(stem, '.'); dot > 0 {
		stem = stem[:dot]
	}
	if windowsReservedNames[strings.ToUpper(strings.TrimRight(stem, " "))] {
		s = "_" + s
	}
	// Truncate to 120 bytes on a valid UTF-8 rune boundary.
	if len(s) > 120 {
		var b strings.Builder
		for _, r := range s {
			if b.Len()+utf8.RuneLen(r) > 120 {
				break
			}
			b.WriteRune(r)
		}
		s = strings.TrimRight(b.String(), ". ")
	}
	if s == "" || s == "." || s == ".." {
		return "Untitled"
	}
	return s
}

// safeNameBytes is the longest name SafeName returns, and the longest file name before its
// extension. titlePartBytes is the longest title inside a folder or file name: the same cut in both,
// with room left for the year, the episode number and a short version label.
const (
	safeNameBytes  = 120
	titlePartBytes = 92
)

// titlePart shortens an already-safe title to titlePartBytes on a character boundary.
func titlePart(title string) string {
	if len(title) <= titlePartBytes {
		return title
	}
	cut := titlePartBytes
	for cut > 0 && !utf8.RuneStart(title[cut]) {
		cut--
	}
	return strings.TrimRight(title[:cut], ". ")
}

// labelSuffix returns the " - [label]" part of a file name in about room bytes. A label that has
// to be shortened ends in a short hash of the whole label, so two long labels stay apart.
func labelSuffix(raw string, room int) string {
	label := SafeName(raw)
	if budget := max(room-len(" - []"), 16); len(label) > budget || len(raw) > safeNameBytes {
		h := fnv.New32a()
		_, _ = h.Write([]byte(raw))
		cut := min(budget-9, len(label))
		for cut > 0 && cut < len(label) && !utf8.RuneStart(label[cut]) {
			cut--
		}
		label = fmt.Sprintf("%s~%08x", strings.TrimRight(label[:cut], ". "), h.Sum32())
	}
	return " - [" + label + "]"
}

// BuildTarget returns a clean canonical relative slash-separated library path for Movie, Episode, or Generic imports.
func BuildTarget(t Target) (string, error) {
	ext := strings.ToLower(strings.TrimSpace(t.Ext))
	if !player.IsVideoExt(ext) {
		return "", fmt.Errorf("unsupported video extension %q", ext)
	}
	switch t.Kind {
	case "movie":
		folder := titlePart(SafeName(t.Title))
		if t.Year > 0 {
			folder += fmt.Sprintf(" (%d)", t.Year)
		}
		file := folder
		if lbl := strings.TrimSpace(t.SlotLabel); lbl != "" {
			file += labelSuffix(lbl, safeNameBytes-len(folder))
		}
		return fmt.Sprintf("Movies/%s/%s%s", folder, file, ext), nil

	case "episode":
		title := titlePart(SafeName(t.Title))
		se := t.Season
		if se < 0 {
			se = 0
		}
		ep := t.Episode
		if ep < 0 {
			ep = 0
		}
		epSuffix := fmt.Sprintf(" - S%02dE%02d", se, ep)
		if t.EpisodeEnd > ep && t.EpisodeEnd-ep <= 6 {
			epSuffix = fmt.Sprintf(" - S%02dE%02d-E%02d", se, ep, t.EpisodeEnd)
		}
		return fmt.Sprintf("TV/%s/Season %02d/%s%s%s", title, se, title, epSuffix, ext), nil

	default:
		name := SafeName(strings.TrimSuffix(t.ReleaseName, filepath.Ext(t.ReleaseName)))
		return fmt.Sprintf("Movies/%s/%s%s", name, name, ext), nil
	}
}

// buildMeasuredQualityJSON extracts normalized quality metadata matching scanner.Import's
// slots.measured_quality schema, merging release title and video filename so obfuscated
// Usenet filenames still record accurate resolution, source, codec, and HDR tags.
func buildMeasuredQualityJSON(releaseTitle, videoBase string, sizeBytes int64) string {
	sizeGB := float64(sizeBytes) / (1024 * 1024 * 1024)
	pr := decision.Parse(releaseTitle, sizeGB)
	fp := decision.Parse(videoBase, sizeGB)
	if pr.Resolution == "" || pr.Resolution == "unknown" {
		pr.Resolution = fp.Resolution
	}
	if pr.Source == "" || pr.Source == "unknown" {
		pr.Source = fp.Source
	}
	if pr.Codec == "" || pr.Codec == "unknown" {
		pr.Codec = fp.Codec
	}
	if len(pr.HDR) == 0 && len(fp.HDR) > 0 {
		pr.HDR = fp.HDR
	}
	if len(pr.Audio) == 0 && len(fp.Audio) > 0 {
		pr.Audio = fp.Audio
	}
	b, _ := json.Marshal(struct {
		Resolution string   `json:"resolution"`
		Source     string   `json:"source"`
		Codec      string   `json:"codec"`
		HDR        []string `json:"hdr,omitempty"`
		Audio      []string `json:"audio,omitempty"`
	}{
		Resolution: pr.Resolution,
		Source:     pr.Source,
		Codec:      pr.Codec,
		HDR:        pr.HDR,
		Audio:      pr.Audio,
	})
	return string(b)
}

// buildMeasuredQualityWithProbe enriches parsed release metadata with real ffprobe measurements
// (measured resolution, actual video codec, HDR/Dolby Vision profile, audio channels, and playback
// verdict) with a tight timeout, falling back cleanly to buildMeasuredQualityJSON if ffprobe fails.
func buildMeasuredQualityWithProbe(ctx context.Context, absPath, relPath, releaseTitle, videoBase string, sizeBytes int64) string {
	baseJSON := buildMeasuredQualityJSON(releaseTitle, videoBase, sizeBytes)
	if strings.TrimSpace(absPath) == "" {
		return baseJSON
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	insp, err := media.InspectFile(probeCtx, absPath, relPath)
	if err != nil || !insp.Probe.VerifiedOK {
		return baseJSON
	}
	var doc map[string]any
	if json.Unmarshal([]byte(baseJSON), &doc) != nil || doc == nil {
		return baseJSON
	}
	if insp.Probe.MeasuredResolution != "" {
		doc["resolution"] = insp.Probe.MeasuredResolution
	}
	if len(insp.Video) > 0 {
		v := insp.Video[0]
		if v.Codec != "" {
			doc["codec"] = strings.ToLower(v.Codec)
		}
		if v.HDR != "" {
			hdrs := []string{v.HDR}
			if v.HDR == "DV" && v.DVProfile > 0 {
				doc["dv_profile"] = v.DVProfile
			}
			doc["hdr"] = hdrs
		}
		if v.BitDepth > 0 {
			doc["bit_depth"] = v.BitDepth
		}
	}
	if len(insp.Audio) > 0 {
		a := insp.Audio[0]
		if a.Codec != "" {
			doc["audio_codec"] = strings.ToLower(a.Codec)
		}
		if a.Channels > 0 {
			doc["audio_channels"] = a.Channels
		}
	}
	if insp.Verdict != "" {
		doc["verdict"] = insp.Verdict
	}
	doc["probed"] = true
	b, merr := json.Marshal(doc)
	if merr != nil {
		return baseJSON
	}
	return string(b)
}

// stagingRelForParse computes the staging-relative slash path for a video so parent release folder
// context (e.g. "Severance.S01.1080p.WEB-DL/01.mkv" or obfuscated hash inside release dir) is preserved.
func stagingRelForParse(stagingDir, videoPath, fallbackRel string) string {
	if stagingDir != "" && videoPath != "" {
		if rel, err := filepath.Rel(stagingDir, videoPath); err == nil && rel != "" && rel != "." &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return fallbackRel
}

var otherVideoExts = map[string]bool{
	".wmv": true, ".mpg": true, ".mpeg": true, ".ts": true, ".m2ts": true, ".mts": true,
	".flv": true, ".divx": true, ".vob": true, ".asf": true, ".ogv": true, ".3gp": true, ".rmvb": true,
}

// isOtherVideoExt reports a video file type that Vibarr recognises but does not import.
func isOtherVideoExt(ext string) bool {
	return otherVideoExts[strings.ToLower(strings.TrimSpace(ext))]
}

// unsupportedFormatReason says in plain words what a refused video file type is and what to do with it.
func unsupportedFormatReason(ext string) string {
	const fix = "the built-in player does not open this file type; convert it to MKV or MP4 and import that"
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".wmv", ".asf":
		return "Windows Media video: " + fix
	case ".flv":
		return "Flash video: " + fix
	case ".mpg", ".mpeg":
		return "MPEG program stream: " + fix
	case ".ts", ".m2ts", ".mts":
		return "MPEG transport stream from a broadcast or Blu-ray: " + fix
	case ".vob":
		return "DVD disc file, one piece of a title that is split over several files: join the pieces into one MKV or MP4 and import that"
	case ".divx":
		return "DivX video: " + fix
	case ".ogv":
		return "Ogg video: " + fix
	case ".3gp":
		return "3GP phone video: " + fix
	case ".rmvb":
		return "RealMedia video: " + fix
	}
	if isOtherVideoExt(ext) {
		return fix
	}
	return ""
}

// homeInTitleFolder moves a freshly built target into the folder that already holds the title's
// files in this library folder, so a library that was scanned in keeps each title in one place.
// A folder that also holds other titles' files is never taken over, and a title whose default folder
// is in use by another title with the same name gets a folder of its own.
func (s *Service) homeInTitleFolder(ctx context.Context, mediaDir string, titleID int64, relTarget string, isEpisode bool, season int) string {
	if titleID <= 0 || mediaDir == "" || relTarget == "" {
		return relTarget
	}
	query := "SELECT file_path, 0 FROM slots WHERE title_id = ? AND file_path <> '' ORDER BY id"
	if isEpisode {
		query = "SELECT file_path, season_number FROM episodes WHERE title_id = ? AND file_path <> '' ORDER BY season_number, episode_number"
	}
	rows, err := s.db.Main.QueryContext(ctx, query, titleID)
	if err != nil {
		return relTarget
	}
	type fileRow struct {
		rel    string
		season int
	}
	var files []fileRow
	for rows.Next() {
		var r fileRow
		if rows.Scan(&r.rel, &r.season) == nil {
			files = append(files, r)
		}
	}
	rerr := rows.Err()
	_ = rows.Close()
	if rerr != nil {
		return relTarget
	}
	defaultDir := defaultTitleDir(relTarget)
	inDefaultDir := false
	titleDir, seasonDir := "", ""
	for _, f := range files {
		clean := path.Clean(filepath.ToSlash(strings.TrimSpace(f.rel)))
		abs, err := player.SafeResolve(mediaDir, clean)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		dir := path.Dir(clean)
		td := dir
		if isEpisode && scanner.IsSeasonDirName(path.Base(dir)) {
			td = path.Dir(dir)
		}
		if td == "." || td == "/" || td == "" {
			continue
		}
		if strings.EqualFold(td, defaultDir) {
			inDefaultDir = true
		}
		if titleDir == "" {
			titleDir = td
		}
		if td != titleDir {
			continue
		}
		if isEpisode && seasonDir == "" && f.season == season {
			seasonDir = dir
		}
	}
	if titleDir == "" || s.folderHoldsOtherTitles(ctx, titleID, titleDir) {
		if inDefaultDir && !s.pathBelongsToOtherTitle(ctx, titleID, relTarget) {
			return relTarget
		}
		return s.apartFromSameName(ctx, titleID, relTarget, isEpisode)
	}
	file := path.Base(relTarget)
	if !isEpisode {
		return titleDir + "/" + file
	}
	if seasonDir == "" {
		seasonDir = titleDir + "/" + path.Base(path.Dir(relTarget))
	}
	return seasonDir + "/" + file
}

// defaultTitleDir returns the title folder of a target made by BuildTarget, such as "TV/Show Name".
func defaultTitleDir(relTarget string) string {
	parts := strings.SplitN(relTarget, "/", 3)
	if len(parts) != 3 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// apartFromSameName keeps titles with the same name out of each other's folder. When the default
// folder already holds another title's files, a show gets its year in the folder name; if that is
// not enough, or for a film, the TMDB id is added.
func (s *Service) apartFromSameName(ctx context.Context, titleID int64, relTarget string, isEpisode bool) string {
	dir := defaultTitleDir(relTarget)
	if dir == "" || !s.folderHoldsOtherTitles(ctx, titleID, dir) {
		return relTarget
	}
	var year int
	var tmdbID int64
	if err := s.db.Main.QueryRowContext(ctx, "SELECT year, COALESCE(tmdb_id, 0) FROM titles WHERE id = ?", titleID).Scan(&year, &tmdbID); err != nil {
		return relTarget
	}
	rest := strings.TrimPrefix(relTarget, dir)
	if yearPart := fmt.Sprintf(" (%d)", year); isEpisode && year > 0 && !strings.HasSuffix(dir, yearPart) {
		dir += yearPart
		if !s.folderHoldsOtherTitles(ctx, titleID, dir) {
			return dir + rest
		}
	}
	if tmdbID > 0 {
		return fmt.Sprintf("%s [tmdbid-%d]%s", dir, tmdbID, rest)
	}
	return fmt.Sprintf("%s [id-%d]%s", dir, titleID, rest)
}

// pathBelongsToOtherTitle reports whether rel is recorded as the file of another title.
func (s *Service) pathBelongsToOtherTitle(ctx context.Context, titleID int64, rel string) bool {
	var n int
	err := s.db.Main.QueryRowContext(ctx, `SELECT
		  (SELECT COUNT(*) FROM slots WHERE title_id <> ?1 AND file_path = ?2 COLLATE NOCASE)
		+ (SELECT COUNT(*) FROM episodes WHERE title_id <> ?1 AND file_path = ?2 COLLATE NOCASE)`,
		titleID, rel).Scan(&n)
	return err != nil || n > 0
}

// folderHoldsOtherTitles reports whether any file of another title is recorded below dir.
func (s *Service) folderHoldsOtherTitles(ctx context.Context, titleID int64, dir string) bool {
	prefix := dir + "/"
	var n int
	err := s.db.Main.QueryRowContext(ctx, `SELECT
		  (SELECT COUNT(*) FROM slots WHERE title_id <> ?1 AND substr(file_path, 1, length(?2)) = ?2 COLLATE NOCASE)
		+ (SELECT COUNT(*) FROM episodes WHERE title_id <> ?1 AND substr(file_path, 1, length(?2)) = ?2 COLLATE NOCASE)
		+ (SELECT COUNT(*) FROM channel_items WHERE title_id <> ?1 AND substr(file_path, 1, length(?2)) = ?2 COLLATE NOCASE)`,
		titleID, prefix).Scan(&n)
	return err != nil || n > 0
}
