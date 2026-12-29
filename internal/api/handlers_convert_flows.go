package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
)

const (
	maxFlowsBodyBytes    = 128 << 10
	maxEvaluateBodyBytes = 32 << 10
)

// markerDetectSlot lets one marker scan run at a time; scans decode video and are owner-started.
var markerDetectSlot = make(chan struct{}, 1)

var (
	reEpisodeName  = regexp.MustCompile(`(?i)(^|[^a-z0-9])s\d{1,2}e\d{1,3}([^0-9]|$)`)
	reSampleLang   = regexp.MustCompile(`^[a-z]{2,3}$`)
	reSampleCodec  = regexp.MustCompile(`^[a-z0-9_]{2,16}$`)
	sampleHDRValue = map[string]string{"": "", "sdr": "", "hdr10": "HDR10", "hlg": "HLG", "dv": "DV"}
)

// libraryVideo is a library file a request named, resolved inside its library folder.
type libraryVideo struct {
	rel     string
	abs     string
	rootKey string
	scope   library.RootID
	size    int64
}

func cleanLibraryVideoRel(raw string) (string, int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 || strings.ContainsAny(raw, "\x00\r\n") {
		return "", http.StatusBadRequest, errors.New("path is required")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/") {
		if seg == ".." {
			return "", http.StatusBadRequest, errors.New("path traversal is forbidden")
		}
	}
	rel := normalizeRelPath(raw)
	base := filepath.Base(rel)
	if !player.IsVideoExt(filepath.Ext(base)) || player.IsWorkFile(base) ||
		strings.Contains(base, ".vibarr.tmp.") || strings.HasSuffix(base, ".vibarr.bak") {
		return "", http.StatusBadRequest, errors.New("unsupported video file")
	}
	return rel, http.StatusOK, nil
}

// pickLibraryVideoRoot finds the library folder for rel without touching the file. rootKey is the
// folder id markers are stored under; scope is empty for the main folder.
func (s *Server) pickLibraryVideoRoot(r *http.Request, rel, requested string) (dir, rootKey string, scope library.RootID, status int, err error) {
	requested = strings.TrimSpace(requested)
	root, err := s.library.PickRoot(r.Context(), requested, rel)
	if err != nil {
		switch {
		case errors.Is(err, library.ErrInvalidRelPath) && requested == "":
			return s.configuredMediaDir(r), s.mainRootKey(r.Context()), "", http.StatusOK, nil
		case errors.Is(err, library.ErrRootRequired):
			return "", "", "", http.StatusBadRequest, err
		case errors.Is(err, library.ErrRootNotFound), errors.Is(err, library.ErrInvalidRelPath):
			return "", "", "", http.StatusNotFound, errors.New("media file not found")
		default:
			slog.Warn("library folder lookup failed", "err", err)
			return "", "", "", http.StatusInternalServerError, errors.New("library folder lookup failed")
		}
	}
	if root.IsMain {
		return s.configuredMediaDir(r), string(root.ID), "", http.StatusOK, nil
	}
	return root.Path, string(root.ID), root.ID, http.StatusOK, nil
}

func (s *Server) mainRootKey(ctx context.Context) string {
	if root, err := s.library.MainRoot(ctx); err == nil {
		return string(root.ID)
	}
	return ""
}

func openLibraryVideo(dir, rel string) (string, int64, int, error) {
	if strings.TrimSpace(dir) == "" {
		return "", 0, http.StatusNotFound, errors.New("media file not found")
	}
	abs, err := player.SafeResolve(dir, rel)
	if err != nil {
		return "", 0, http.StatusForbidden, errors.New("path is outside the library folder")
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", 0, http.StatusNotFound, errors.New("media file not found")
	}
	return abs, fi.Size(), http.StatusOK, nil
}

func (s *Server) resolveLibraryVideo(r *http.Request, rawRel, requestedRoot string) (libraryVideo, int, error) {
	rel, status, err := cleanLibraryVideoRel(rawRel)
	if err != nil {
		return libraryVideo{}, status, err
	}
	dir, key, scope, status, err := s.pickLibraryVideoRoot(r, rel, requestedRoot)
	if err != nil {
		return libraryVideo{}, status, err
	}
	abs, size, status, err := openLibraryVideo(dir, rel)
	if err != nil {
		return libraryVideo{}, status, err
	}
	return libraryVideo{rel: rel, abs: abs, rootKey: key, scope: scope, size: size}, http.StatusOK, nil
}

// catalogMediaKind reports whether the library catalog lists rel as a TV episode or a movie.
func (s *Server) catalogMediaKind(ctx context.Context, scope library.RootID, rel string) string {
	checks := []struct{ kind, query string }{
		{"episode", "SELECT EXISTS(SELECT 1 FROM episodes x WHERE x.file_path = ? AND "},
		{"movie", "SELECT EXISTS(SELECT 1 FROM slots x INNER JOIN titles t ON t.id = x.title_id WHERE t.media_type = 'movie' AND x.file_path = ? AND "},
	}
	for _, c := range checks {
		cond, extra := kidRootCond("x", scope)
		var hit int
		if err := s.db.ReadMain().QueryRowContext(ctx, c.query+cond+")", append([]any{rel}, extra...)...).Scan(&hit); err == nil && hit > 0 {
			return c.kind
		}
	}
	if reEpisodeName.MatchString(filepath.Base(rel)) {
		return "episode"
	}
	return ""
}

func (s *Server) handleGetConvertFlows(w http.ResponseWriter, r *http.Request) {
	saved := media.LoadFlowSettings(r.Context(), s.db)
	writeJSON(w, http.StatusOK, map[string]any{
		"builtin":        media.BuiltinConvertFlows(),
		"flows":          saved.Flows,
		"active_flow_id": saved.ActiveFlowID,
		"catalog":        media.FlowCatalog(),
	})
}

func (s *Server) handlePutConvertFlows(w http.ResponseWriter, r *http.Request) {
	var in media.FlowSettings
	if !decodeStrict(w, r, maxFlowsBodyBytes, &in) {
		return
	}
	saved, err := media.SaveFlowSettings(r.Context(), s.db, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "convert_flows", "active_flow_id": saved.ActiveFlowID}, "settings", "convert_flows")
	writeJSON(w, http.StatusOK, map[string]any{
		"builtin":        media.BuiltinConvertFlows(),
		"flows":          saved.Flows,
		"active_flow_id": saved.ActiveFlowID,
	})
}

type flowSample struct {
	VideoCodec        string   `json:"video_codec"`
	Height            int      `json:"height"`
	SizeGB            float64  `json:"size_gb"`
	HDR               string   `json:"hdr"`
	AudioStreams      int      `json:"audio_streams"`
	AudioLanguages    []string `json:"audio_languages"`
	SubtitleLanguages []string `json:"subtitle_languages"`
	Container         string   `json:"container"`
	MediaKind         string   `json:"media_kind"`
}

func cleanSampleLangs(in []string) ([]string, error) {
	if len(in) > 64 {
		return nil, errors.New("too many sample languages")
	}
	out := make([]string, 0, len(in))
	for _, l := range in {
		l = strings.ToLower(strings.TrimSpace(l))
		if !reSampleLang.MatchString(l) {
			return nil, errors.New("sample languages must be 2 or 3 letter codes")
		}
		out = append(out, l)
	}
	return out, nil
}

func cleanMediaKind(k string) (string, error) {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case "", "movie", "episode":
		return k, nil
	}
	return "", errors.New("media_kind must be movie or episode")
}

// sampleInspect turns a hand-entered sample into the stream facts a flow reads.
func sampleInspect(in flowSample) (media.FlowFileInfo, *media.InspectResult, error) {
	codec := strings.ToLower(strings.TrimSpace(in.VideoCodec))
	if codec != "" && !reSampleCodec.MatchString(codec) {
		return media.FlowFileInfo{}, nil, errors.New("invalid sample video_codec")
	}
	if in.Height < 0 || in.Height > 8640 {
		return media.FlowFileInfo{}, nil, errors.New("sample height must be between 0 and 8640")
	}
	if in.SizeGB < 0 || in.SizeGB > 1000 || in.SizeGB != in.SizeGB {
		return media.FlowFileInfo{}, nil, errors.New("sample size_gb must be between 0 and 1000")
	}
	hdr, ok := sampleHDRValue[strings.ToLower(strings.TrimSpace(in.HDR))]
	if !ok {
		return media.FlowFileInfo{}, nil, errors.New("sample hdr must be sdr, hdr10, hlg or dv")
	}
	if in.AudioStreams < 0 || in.AudioStreams > 64 {
		return media.FlowFileInfo{}, nil, errors.New("sample audio_streams must be between 0 and 64")
	}
	audioLangs, err := cleanSampleLangs(in.AudioLanguages)
	if err != nil {
		return media.FlowFileInfo{}, nil, err
	}
	subLangs, err := cleanSampleLangs(in.SubtitleLanguages)
	if err != nil {
		return media.FlowFileInfo{}, nil, err
	}
	container := strings.ToLower(strings.TrimSpace(in.Container))
	switch container {
	case "", "mkv", "mp4", "mov", "avi", "webm", "ts", "m2ts", "wmv", "mpg":
	default:
		return media.FlowFileInfo{}, nil, errors.New("unsupported sample container")
	}
	kind, err := cleanMediaKind(in.MediaKind)
	if err != nil {
		return media.FlowFileInfo{}, nil, err
	}
	count := in.AudioStreams
	if len(audioLangs) > count {
		count = len(audioLangs)
	}
	insp := &media.InspectResult{Video: []media.VideoStream{}, Audio: []media.AudioStream{}, Subtitles: []media.SubtitleStream{}}
	if codec != "" {
		insp.Video = append(insp.Video, media.VideoStream{Codec: codec, Height: in.Height, HDR: hdr})
	}
	for i := 0; i < count; i++ {
		lang := "und"
		if i < len(audioLangs) {
			lang = audioLangs[i]
		}
		insp.Audio = append(insp.Audio, media.AudioStream{Index: i + 1, Language: lang})
	}
	for i, l := range subLangs {
		insp.Subtitles = append(insp.Subtitles, media.SubtitleStream{Index: count + 1 + i, Language: l})
	}
	file := media.FlowFileInfo{SizeBytes: int64(in.SizeGB * (1 << 30)), MediaKind: kind, Container: container}
	insp.SizeBytes = file.SizeBytes
	return file, insp, nil
}

func (s *Server) handleEvaluateConvertFlow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FlowID    string             `json:"flow_id"`
		Flow      *media.ConvertFlow `json:"flow"`
		RelPath   string             `json:"rel_path"`
		RootID    string             `json:"root_id"`
		MediaKind string             `json:"media_kind"`
		Sample    *flowSample        `json:"sample"`
	}
	if !decodeStrict(w, r, maxEvaluateBodyBytes, &in) {
		return
	}
	lookup := media.DBPresetLookup(r.Context(), s.db)
	var flow media.ConvertFlow
	switch {
	case in.Flow != nil && strings.TrimSpace(in.FlowID) != "":
		writeError(w, http.StatusBadRequest, "send either flow_id or flow, not both")
		return
	case in.Flow != nil:
		clean, err := media.ValidateFlow(*in.Flow, lookup)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		flow = clean
	default:
		id := strings.TrimSpace(in.FlowID)
		if id == "" {
			id = media.LoadFlowSettings(r.Context(), s.db).ActiveFlowID
		}
		found, ok := media.FindConvertFlow(r.Context(), s.db, id)
		if !ok {
			writeError(w, http.StatusNotFound, "convert flow not found")
			return
		}
		flow = found
	}

	hasFile := strings.TrimSpace(in.RelPath) != ""
	if hasFile == (in.Sample != nil) {
		writeError(w, http.StatusBadRequest, "send either rel_path or sample")
		return
	}
	if in.Sample != nil {
		file, insp, err := sampleInspect(*in.Sample)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"source":     "sample",
			"evaluation": media.EvaluateFlowWith(flow, file, insp, lookup),
		})
		return
	}
	kind, err := cleanMediaKind(in.MediaKind)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	vid, status, err := s.resolveLibraryVideo(r, in.RelPath, in.RootID)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if kind == "" {
		kind = s.catalogMediaKind(r.Context(), vid.scope, vid.rel)
	}
	file := media.FlowFileInfo{RelPath: vid.rel, SizeBytes: vid.size, MediaKind: kind}
	var inspPtr *media.InspectResult
	inspectErr := ""
	if insp, ierr := media.InspectFile(r.Context(), vid.abs, vid.rel); ierr == nil {
		inspPtr = &insp
	} else {
		inspectErr = "the file's streams could not be read, so stream conditions do not match"
	}
	resp := map[string]any{
		"source":     "file",
		"rel_path":   vid.rel,
		"root_id":    vid.rootKey,
		"media_kind": kind,
		"evaluation": media.EvaluateFlowWith(flow, file, inspPtr, lookup),
	}
	if inspectErr != "" {
		resp["warning"] = inspectErr
	}
	writeJSON(w, http.StatusOK, resp)
}

func markersResponse(m media.SkipMarkers, detected bool) map[string]any {
	source := m.Source
	if source == "" {
		source = media.MarkerSourceNone
	}
	return map[string]any{
		"root_id":    m.RootID,
		"rel_path":   m.RelPath,
		"intro":      m.Intro,
		"credits":    m.Credits,
		"source":     source,
		"detected":   detected,
		"updated_at": m.UpdatedAt,
	}
}

func (s *Server) handlePlayerMarkers(w http.ResponseWriter, r *http.Request) {
	rel, status, err := cleanLibraryVideoRel(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	dir, key, scope, status, err := s.pickLibraryVideoRoot(r, rel, r.URL.Query().Get("root_id"))
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	if _, _, status, err := openLibraryVideo(dir, rel); err != nil {
		writeError(w, status, err.Error())
		return
	}
	m, found, err := media.LoadSkipMarkers(r.Context(), s.db, key, rel)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read markers")
		return
	}
	writeJSON(w, http.StatusOK, markersResponse(m, found))
}

func (s *Server) handleDetectMarkers(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RelPath string `json:"rel_path"`
		RootID  string `json:"root_id"`
	}
	if !decodeStrict(w, r, 8<<10, &in) {
		return
	}
	vid, status, err := s.resolveLibraryVideo(r, in.RelPath, in.RootID)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	select {
	case markerDetectSlot <- struct{}{}:
		defer func() { <-markerDetectSlot }()
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "another marker scan is running; try again shortly")
		return
	}
	found, err := media.DetectSkipMarkers(r.Context(), vid.abs)
	if err != nil {
		writeError(w, http.StatusBadRequest, strings.ReplaceAll(err.Error(), vid.abs, vid.rel))
		return
	}
	found.RootID, found.RelPath = vid.rootKey, vid.rel
	saved, err := media.SaveSkipMarkers(r.Context(), s.db, found)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not save markers")
		return
	}
	writeJSON(w, http.StatusOK, markersResponse(saved, true))
}
