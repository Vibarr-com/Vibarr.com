package ondemand

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/vibarr/vibarr/internal/nntp"
	"github.com/vibarr/vibarr/internal/torrent"
	"github.com/vibarr/vibarr/internal/unpack"
)

// HealthReport summarizes whether a release can be streamed on demand right now,
// verified BEFORE playback begins rather than guessing.
type HealthReport struct {
	Protocol        string `json:"protocol"` // usenet | torrent
	Status          string `json:"status"`   // healthy | degraded | dead | unstreamable
	Streamable      bool   `json:"streamable"`
	Summary         string `json:"summary"`
	FileName        string `json:"file_name,omitempty"`
	FileSize        int64  `json:"file_size,omitempty"`
	Container       string `json:"container,omitempty"` // mkv | mp4 | rar4-store | rar5-store | rar-compressed | encrypted
	SeedCount       int    `json:"seed_count,omitempty"`
	WebSeedCount    int    `json:"web_seed_count,omitempty"`
	CheckedSegments int    `json:"checked_segments,omitempty"`
	MissingSegments int    `json:"missing_segments,omitempty"`
}

// ProbeNZBHealth runs a fast pre-play Health Radar check on an NZB:
//  1. Samples Head + Mid + Tail segments via NNTP STAT (5s timeout each) to catch DMCA/dead-tail articles immediately.
//  2. Fetches ONLY segment #1 of the lead content file to verify whether it is a direct video or Store-mode (-m0) RAR4/5,
//     automatically flagging compressed or encrypted RARs as non-streamable.
func ProbeNZBHealth(ctx context.Context, nzbData []byte, fetcher ArticleFetcher) HealthReport {
	rep := HealthReport{Protocol: "usenet", Status: "dead"}
	if fetcher == nil {
		rep.Summary = "No Usenet server configured"
		return rep
	}
	doc, err := nntp.ParseNZB(nzbData)
	if err != nil {
		rep.Summary = "Invalid NZB: " + err.Error()
		return rep
	}
	var content []nntp.NZBFile
	for _, f := range doc.Files {
		if len(f.Segments) == 0 || isIgnoredNZBAuxiliary(f.Filename) {
			continue
		}
		content = append(content, f)
	}
	if len(content) == 0 {
		rep.Status = "unstreamable"
		rep.Summary = "NZB contains no playable media files"
		return rep
	}
	sort.SliceStable(content, func(i, j int) bool {
		ki, ni := rarNameOrderKey(content[i].Filename)
		kj, nj := rarNameOrderKey(content[j].Filename)
		if ki != kj {
			return ki < kj
		}
		if content[i].TotalBytes != content[j].TotalBytes {
			return content[i].TotalBytes > content[j].TotalBytes
		}
		return ni < nj
	})

	// Pick Head, Quarter, Mid, Three-Quarter, and Tail segments across content files for STAT verification.
	sampleIDs := make([]string, 0, 10)
	seen := map[string]bool{}
	addSample := func(mid string) {
		if mid != "" && !seen[mid] {
			seen[mid] = true
			sampleIDs = append(sampleIDs, mid)
		}
	}
	first := content[0]
	last := content[len(content)-1]
	addSample(first.Segments[0].MessageID)
	addSample(first.Segments[len(first.Segments)/2].MessageID)
	addSample(first.Segments[len(first.Segments)-1].MessageID)
	if len(content) == 1 && len(first.Segments) >= 8 {
		addSample(first.Segments[len(first.Segments)/4].MessageID)
		addSample(first.Segments[(3*len(first.Segments))/4].MessageID)
	}
	if len(content) > 1 {
		midVol := content[len(content)/2]
		addSample(midVol.Segments[0].MessageID)
		addSample(midVol.Segments[len(midVol.Segments)/2].MessageID)
		addSample(last.Segments[0].MessageID)
		addSample(last.Segments[len(last.Segments)-1].MessageID)
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	missing := 0
	probeErrs := 0
	for _, mid := range sampleIDs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			ok, serr := fetcher.Stat(ctx, id)
			if errors.Is(serr, nntp.ErrArticleNotFound) || (serr == nil && !ok) {
				mu.Lock()
				missing++
				mu.Unlock()
			} else if serr != nil {
				mu.Lock()
				probeErrs++
				mu.Unlock()
			}
		}(mid)
	}
	wg.Wait()

	rep.CheckedSegments = len(sampleIDs)
	rep.MissingSegments = missing
	if missing > 0 {
		rep.Status = "dead"
		rep.Streamable = false
		rep.Summary = fmt.Sprintf("Missing %d/%d sampled Usenet articles (likely DMCA/dead-tail)", missing, len(sampleIDs))
		return rep
	}
	if probeErrs > 0 {
		rep.Status = "degraded"
		rep.Streamable = playableAfterOutage(ctx)
		rep.Summary = fmt.Sprintf("Temporary Usenet connection error on %d/%d sampled articles; retry shortly", probeErrs, len(sampleIDs))
		return rep
	}

	// Fetch ONLY segment #1 of the lead file to verify container & RAR compression mode.
	raw, err := fetcher.FetchBody(ctx, first.Segments[0].MessageID)
	if err != nil {
		rep.Status = "dead"
		if !errors.Is(err, nntp.ErrArticleNotFound) && !errors.Is(err, nntp.ErrTooLarge) {
			rep.Status = "degraded"
			rep.Streamable = playableAfterOutage(ctx)
		}
		rep.Summary = "Could not read lead Usenet segment: " + err.Error()
		return rep
	}
	part, err := nntp.DecodeYEnc(raw)
	if err != nil {
		rep.Status = "dead"
		rep.Summary = "Lead Usenet segment failed yEnc decode"
		return rep
	}
	data := part.Data
	if ext := sniffVideoExt(data); ext != "" || isPlayableVideoExt(first.Filename) {
		rep.Status = "healthy"
		rep.Streamable = true
		rep.FileName = first.Filename
		if !isPlayableVideoExt(rep.FileName) {
			rep.FileName = "video" + ext
		}
		rep.FileSize = part.FileSize
		rep.Container = strings.TrimPrefix(strings.ToLower(path.Ext(rep.FileName)), ".")
		rep.Summary = fmt.Sprintf("Usenet %d/%d healthy · Direct %s ready", len(sampleIDs), len(sampleIDs), strings.ToUpper(rep.Container))
		return rep
	}

	// Inspect RAR4/RAR5 header directly from the decoded first segment bytes.
	rarMeta := unpack.ProbeRARStreamEntries(bytes.NewReader(data), int64(len(data)))
	if rarMeta.Version > 0 {
		if rarMeta.HeaderEncrypted {
			rep.Status = "unstreamable"
			rep.Container = "encrypted"
			rep.Summary = "Header-encrypted RAR archive (must download & unpack)"
			return rep
		}
		var best *unpack.RARStreamEntry
		for i := range rarMeta.Entries {
			e := &rarMeta.Entries[i]
			if isAuxiliaryRAREntry(e.Name) {
				continue
			}
			ePlayable := isPlayableVideoExt(e.Name)
			if best == nil {
				best = e
				continue
			}
			bestPlayable := isPlayableVideoExt(best.Name)
			if (ePlayable && !bestPlayable) || (ePlayable == bestPlayable && e.UnpackedSize > best.UnpackedSize) {
				best = e
			}
		}
		if best != nil {
			if best.Encrypted {
				rep.Status = "unstreamable"
				rep.Container = "encrypted"
				rep.Summary = "Encrypted RAR archive (must download & unpack)"
				return rep
			}
			if !best.StoreMode {
				rep.Status = "unstreamable"
				rep.Container = "rar-compressed"
				rep.Summary = fmt.Sprintf("Compressed RAR%d archive (cannot seek directly; queue full download)", rarMeta.Version)
				return rep
			}
			rep.Status = "healthy"
			rep.Streamable = true
			rep.FileName = best.Name
			rep.FileSize = best.UnpackedSize
			rep.Container = fmt.Sprintf("rar%d-store", rarMeta.Version)
			rep.Summary = fmt.Sprintf("Usenet %d/%d healthy · Store-mode RAR%d ready", len(sampleIDs), len(sampleIDs), rarMeta.Version)
			return rep
		}
	}

	rep.Status = "unstreamable"
	rep.Summary = "Unrecognized archive or non-video payload"
	return rep
}

func isAuxiliaryRAREntry(name string) bool {
	if isIgnoredNZBAuxiliary(name) {
		return true
	}
	switch strings.ToLower(path.Ext(strings.TrimSpace(strings.ReplaceAll(name, "\\", "/")))) {
	case ".srt", ".sub", ".idx", ".ass", ".ssa", ".vtt":
		return true
	}
	return false
}

// playableAfterOutage decides Streamable when the Usenet server could not answer. That says nothing
// about the release, and the flag is saved with the source, so false would hide the release from
// every later Play. Opening the stream reads the first article and reports a server that is still
// down. A caller that is out of time gets false, so it moves on; nothing is saved then.
func playableAfterOutage(ctx context.Context) bool {
	return ctx.Err() == nil
}

// ProbeTorrentHealth checks a parsed torrent's streamability (playable non-archive video file,
// web-seeds, and reported seeder count) without downloading any payload bytes.
func ProbeTorrentHealth(mi *torrent.MetaInfo, reportedSeeds int) HealthReport {
	rep := HealthReport{
		Protocol:     "torrent",
		SeedCount:    reportedSeeds,
		WebSeedCount: 0,
	}
	if mi == nil {
		rep.Status = "unknown"
		rep.Summary = "Magnet metadata pending"
		return rep
	}
	rep.WebSeedCount = len(mi.URLList)
	_, fe, ok := torrent.PrimaryVideoFile(mi)
	if !ok {
		rep.Status = "unstreamable"
		rep.Streamable = false
		rep.Summary = "Torrent has no direct playable video file (likely RAR/ISO pack)"
		return rep
	}
	name := mi.Name
	if len(fe.Path) > 0 {
		name = fe.Path[len(fe.Path)-1]
	}
	rep.FileName = name
	rep.FileSize = fe.Length
	rep.Container = strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	rep.Streamable = true
	switch {
	case reportedSeeds >= 3 || len(mi.URLList) > 0:
		rep.Status = "healthy"
		if len(mi.URLList) > 0 && reportedSeeds == 0 {
			rep.Summary = fmt.Sprintf("%d HTTP web-seed(s) · %s ready", len(mi.URLList), strings.ToUpper(rep.Container))
		} else {
			rep.Summary = fmt.Sprintf("%d seeds · %s ready", reportedSeeds, strings.ToUpper(rep.Container))
		}
	case reportedSeeds > 0:
		rep.Status = "degraded"
		rep.Summary = fmt.Sprintf("Low swarm (%d seed) · %s streamable", reportedSeeds, strings.ToUpper(rep.Container))
	default:
		rep.Status = "unknown"
		rep.Summary = fmt.Sprintf("Swarm unverified · %s streamable", strings.ToUpper(rep.Container))
	}
	return rep
}
