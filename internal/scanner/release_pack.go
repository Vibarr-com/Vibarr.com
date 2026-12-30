package scanner

import "strings"

// ParseRelease reads a release name, which unlike a file name has no extension and may hold slashes.
func ParseRelease(releaseTitle string) Parsed {
	safe := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(releaseTitle)
	return ParseFilename(safe+".mkv", 0)
}

// HoldsSeveralEpisodes reports whether a release name stands for a season or a whole show rather
// than for one episode.
func HoldsSeveralEpisodes(releaseTitle string) bool {
	p := ParseRelease(releaseTitle)
	return p.IsSeasonPack || (p.Episode <= 0 && p.Absolute <= 0 && p.AirDate == "")
}
