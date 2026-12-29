package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/sports"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (s *Server) handleMediaProbe(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var body struct {
		RelPath            string  `json:"rel_path"`
		Path               string  `json:"path"`
		ExpectedMinMinutes float64 `json:"expected_min_minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	target := body.RelPath
	if target == "" {
		target = body.Path
	}
	rel, abs, _, status, err := s.resolveMediaSource(r, target)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	res, err := media.ProbeFile(r.Context(), abs, body.ExpectedMinMinutes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res.Path = rel // never echo resolved host absolute path
	writeJSON(w, http.StatusOK, res)
}

// requireMainFolder refuses a conversion request for a file of another library folder. Conversions run in the
// main folder, where the same path can be a different file. An empty root means the main folder.
func (s *Server) requireMainFolder(ctx context.Context, root string) (int, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return http.StatusOK, nil
	}
	mainRoot, err := s.library.MainRoot(ctx)
	if err != nil {
		return http.StatusInternalServerError, errors.New("library folder lookup failed")
	}
	if root != string(mainRoot.ID) {
		return http.StatusBadRequest, errors.New("only files in the main library folder can be converted")
	}
	return http.StatusOK, nil
}

// changedSinceInspect refuses picked tracks when the file is no longer the one whose tracks were shown.
const changedSinceInspect = "The file changed since it was inspected. Inspect it again and pick the tracks to keep."

func (s *Server) handleMediaInspect(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var body struct {
		RelPath string `json:"rel_path"`
		RootID  string `json:"root_id"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if status, err := s.requireMainFolder(r.Context(), body.RootID); err != nil {
		writeError(w, status, err.Error())
		return
	}
	rel, abs, _, status, err := s.resolveMediaSource(r, body.RelPath)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	res, err := media.InspectFile(r.Context(), abs, rel)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMediaLibraryBrowse(w http.ResponseWriter, r *http.Request) {
	cleanFolder, err := cleanRelativeLibraryFolder(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	recursive := r.URL.Query().Get("recursive") == "1" || strings.EqualFold(r.URL.Query().Get("recursive"), "true")

	type folderEntry struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	type breadcrumb struct {
		Label string `json:"label"`
		Path  string `json:"path"`
	}

	crumbs := []breadcrumb{{Label: "Library Root", Path: ""}}
	if cleanFolder != "" {
		acc := ""
		for _, seg := range strings.Split(cleanFolder, "/") {
			if acc == "" {
				acc = seg
			} else {
				acc += "/" + seg
			}
			crumbs = append(crumbs, breadcrumb{Label: seg, Path: acc})
		}
	}
	parent := ""
	if idx := strings.LastIndex(cleanFolder, "/"); idx > 0 {
		parent = cleanFolder[:idx]
	}

	mediaDir := s.configuredMediaDir(r)
	if mediaDir == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"media_dir":   "",
			"path":        cleanFolder,
			"parent":      parent,
			"breadcrumbs": crumbs,
			"folders":     []folderEntry{},
			"files":       []player.MediaFile{},
		})
		return
	}

	targetDir := mediaDir
	if cleanFolder != "" {
		resolved, rerr := player.SafeResolve(mediaDir, cleanFolder)
		if rerr != nil {
			writeError(w, http.StatusBadRequest, "invalid folder path")
			return
		}
		st, serr := os.Stat(resolved)
		if serr != nil || !st.IsDir() {
			writeError(w, http.StatusBadRequest, "folder not found in media library")
			return
		}
		targetDir = resolved
	} else {
		if resolved, rerr := filepath.EvalSymlinks(mediaDir); rerr == nil {
			targetDir = resolved
		}
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if cleanFolder == "" && errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, map[string]any{
				"media_dir":   mediaDir,
				"path":        "",
				"parent":      "",
				"breadcrumbs": crumbs,
				"folders":     []folderEntry{},
				"files":       []player.MediaFile{},
			})
			return
		}
		writeError(w, http.StatusBadRequest, "unable to read folder")
		return
	}
	folders := make([]folderEntry, 0)
	directFiles := make([]player.MediaFile, 0)
	for _, de := range entries {
		name := de.Name()
		if strings.HasPrefix(name, ".") || player.IsWorkFile(name) {
			continue
		}
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if st, serr := os.Stat(filepath.Join(targetDir, name)); serr == nil && st.IsDir() {
				isDir = true
			}
		}
		rel := name
		if cleanFolder != "" {
			rel = cleanFolder + "/" + name
		}
		if isDir {
			if player.IsSkippedDir(name) {
				continue
			}
			// Skip symlinks pointing outside mediaDir so the browser stays strictly confined.
			if _, serr := player.SafeResolve(mediaDir, rel); serr != nil {
				continue
			}
			folders = append(folders, folderEntry{Name: name, Path: rel})
			continue
		}
		if !recursive {
			ext := strings.ToLower(filepath.Ext(name))
			if !player.IsVideoExt(ext) {
				continue
			}
			fi, _ := de.Info()
			var sz int64
			if fi != nil {
				sz = fi.Size()
			}
			isSample := strings.Contains(strings.ToLower(name), "[test sample]")
			directFiles = append(directFiles, player.MediaFile{
				Name:      name,
				RelPath:   rel,
				SizeBytes: sz,
				Ext:       strings.TrimPrefix(ext, "."),
				IsSample:  isSample,
				Variant:   inferFileVariant(name, isSample, "Original"),
			})
		}
	}
	sort.Slice(folders, func(i, j int) bool {
		return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name)
	})

	files := directFiles
	if recursive {
		scanned, serr := player.ScanLibrary(targetDir, 250)
		if serr == nil {
			files = make([]player.MediaFile, 0, len(scanned))
			for _, f := range scanned {
				if cleanFolder != "" {
					f.RelPath = cleanFolder + "/" + f.RelPath
				}
				if strings.Contains(strings.ToLower(f.Name), "[test sample]") {
					f.IsSample = true
				}
				f.Variant = inferFileVariant(f.Name, f.IsSample, "Original")
				files = append(files, f)
			}
		}
	} else {
		sort.Slice(files, func(i, j int) bool {
			return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"media_dir":   mediaDir,
		"path":        cleanFolder,
		"parent":      parent,
		"breadcrumbs": crumbs,
		"folders":     folders,
		"files":       files,
	})
}

func (s *Server) handleTranscodeDryRun(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var body struct {
		RelPath           string                 `json:"rel_path"`
		RootID            string                 `json:"root_id"`
		Path              string                 `json:"path"`
		PresetID          string                 `json:"preset_id"`
		Preset            *media.OptimizerPreset `json:"preset,omitempty"`
		HW                string                 `json:"hw"`
		AudioStreams      []int                  `json:"audio_streams"`
		SubtitleStreams   []int                  `json:"subtitle_streams"`
		SampleStartSec    float64                `json:"sample_start_s"`
		SampleDurationSec float64                `json:"sample_duration_s"`
		ExpectedSizeBytes int64                  `json:"expected_size_bytes"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	target := body.RelPath
	if target == "" {
		target = body.Path
	}
	if status, err := s.requireMainFolder(r.Context(), body.RootID); err != nil {
		writeError(w, status, err.Error())
		return
	}
	rel, abs, fi, status, err := s.resolveMediaSource(r, target)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if body.ExpectedSizeBytes > 0 && body.ExpectedSizeBytes != fi.Size() {
		writeError(w, http.StatusConflict, changedSinceInspect)
		return
	}
	var preset media.OptimizerPreset
	if body.Preset != nil {
		p := *body.Preset
		if strings.TrimSpace(p.ID) == "" {
			p.ID = "custom-draft"
		}
		if strings.TrimSpace(p.Name) == "" {
			p.Name = "Custom Draft"
		}
		clean, verr := media.ValidatePreset(p)
		if verr != nil {
			writeError(w, http.StatusBadRequest, verr.Error())
			return
		}
		preset = clean
	} else {
		p, ok := media.ResolvePreset(r.Context(), s.db, body.PresetID)
		if !ok {
			writeError(w, http.StatusBadRequest, "unsupported preset_id")
			return
		}
		preset = p
	}
	hwReq := media.HWFamily(strings.ToLower(strings.TrimSpace(body.HW)))
	if hwReq == "" {
		hwReq = media.HWAuto
	}
	switch hwReq {
	case media.HWAuto, media.HWSoftware, media.HWVideoToolbox, media.HWNVENC, media.HWQSV, media.HWVAAPI:
	default:
		writeError(w, http.StatusBadRequest, "unsupported hw family")
		return
	}

	caps := media.DetectHardware(r.Context())
	hwSel, err := media.SelectEncoder(caps, hwReq, preset.VideoCodec)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !caps.FFprobeAvailable {
		writeError(w, http.StatusBadRequest, "ffprobe is not installed; cannot dry-run inspect this file")
		return
	}
	srcInspect, ierr := media.InspectFile(r.Context(), abs, rel)
	if ierr != nil {
		writeError(w, http.StatusBadRequest, ierr.Error())
		return
	}
	tmpProbeOut := filepath.Join(filepath.Dir(abs), ".dryrun.vibarr.tmp.mp4")
	args, plan, perr := media.BuildFFmpegArgs(preset, hwSel, abs, tmpProbeOut, media.TranscodeOptions{
		Source:            srcInspect,
		AudioIndexes:      body.AudioStreams,
		SubtitleIndexes:   body.SubtitleStreams,
		SampleStartSec:    body.SampleStartSec,
		SampleDurationSec: body.SampleDurationSec,
	})
	if perr != nil {
		writeError(w, http.StatusBadRequest, perr.Error())
		return
	}
	replaceConflict := ""
	if body.SampleDurationSec <= 0 {
		if cerr := media.ReplaceConflict(abs, plan.OutExt); cerr != nil {
			replaceConflict = cerr.Error()
			plan.Warnings = append(plan.Warnings, "Replacing the original is not possible right now: "+replaceConflict)
		}
	}
	// Redact host absolute paths from the previewed FFmpeg summary so dry-run stays container/host path safe.
	safeArgs := make([]string, 0, len(args))
	for _, a := range args {
		if a == "file:"+abs {
			safeArgs = append(safeArgs, "file:<input>")
		} else if a == "file:"+tmpProbeOut {
			safeArgs = append(safeArgs, "file:<output"+plan.OutExt+">")
		} else {
			safeArgs = append(safeArgs, a)
		}
	}
	estPct := estimateSavingsPct(preset, srcInspect)
	estBytes := int64(float64(fi.Size()) * (1.0 - float64(estPct)/100.0))
	writeJSON(w, http.StatusOK, map[string]any{
		"rel_path":              rel,
		"size_before_bytes":     fi.Size(),
		"estimated_size_bytes":  estBytes,
		"estimated_savings_pct": estPct,
		"preset":                preset,
		"hw_selected":           hwSel.Family,
		"plan":                  plan,
		"replace_conflict":      replaceConflict,
		"ffmpeg_preview":        "ffmpeg " + strings.Join(safeArgs, " "),
		"source":                srcInspect,
	})
}

func (s *Server) handleTranscodeCreate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var body struct {
		RelPath           string  `json:"rel_path"`
		RootID            string  `json:"root_id"`
		Path              string  `json:"path"`
		PresetID          string  `json:"preset_id"`
		FlowID            string  `json:"flow_id"`
		HW                string  `json:"hw"`
		AudioStreams      []int   `json:"audio_streams"`
		SubtitleStreams   []int   `json:"subtitle_streams"`
		SampleStartSec    float64 `json:"sample_start_s"`
		SampleDurationSec float64 `json:"sample_duration_s"`
		ReplaceOriginal   bool    `json:"replace_original"`
		ExpectedSizeBytes int64   `json:"expected_size_bytes"`
		SkipDone          bool    `json:"skip_done"`           // leave out files this profile already converted
		SkipAlreadyTarget bool    `json:"skip_already_target"` // leave out files already in the profile's video codec
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload (unknown fields are rejected)")
		return
	}
	target := body.RelPath
	if target == "" {
		target = body.Path
	}
	if status, err := s.requireMainFolder(r.Context(), body.RootID); err != nil {
		writeError(w, status, err.Error())
		return
	}
	rel, abs, fi, status, err := s.resolveMediaSource(r, target)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if body.ExpectedSizeBytes > 0 && body.ExpectedSizeBytes != fi.Size() {
		writeError(w, http.StatusConflict, changedSinceInspect)
		return
	}
	caps := media.DetectHardware(r.Context())
	var preInspect *media.InspectResult
	if caps.FFprobeAvailable {
		if insp, ierr := media.InspectFile(r.Context(), abs, rel); ierr == nil {
			preInspect = &insp
		}
	}

	// If a convert flow is requested (or no preset_id is given and an active flow is configured),
	// evaluate the flow to derive preset, output mode, stream tidying, or skip decision.
	flowID := strings.TrimSpace(body.FlowID)
	if flowID == "" && strings.TrimSpace(body.PresetID) == "" {
		flowID = media.LoadFlowSettings(r.Context(), s.db).ActiveFlowID
	}
	if flowID != "" {
		flow, ok := media.FindConvertFlow(r.Context(), s.db, flowID)
		if !ok {
			writeError(w, http.StatusNotFound, "convert flow not found")
			return
		}
		fileInfo := media.FlowFileInfo{
			RelPath:   rel,
			SizeBytes: fi.Size(),
			MediaKind: s.catalogMediaKind(r.Context(), "", rel),
		}
		ev := media.EvaluateFlowWith(flow, fileInfo, preInspect, media.DBPresetLookup(r.Context(), s.db))
		if ev.Skipped {
			writeJSON(w, http.StatusOK, map[string]any{
				"skipped":    true,
				"reason":     ev.SkipReason,
				"flow_id":    flow.ID,
				"evaluation": ev,
			})
			return
		}
		derivedPreset := strings.TrimSpace(body.PresetID)
		wantMarkers := false
		for _, act := range ev.Actions {
			switch act.Action {
			case media.FlowActionTranscodePreset:
				if act.Params.Preset != "" {
					derivedPreset = act.Params.Preset
				}
			case media.FlowActionRemuxMP4HVC1:
				if derivedPreset == "" {
					derivedPreset = "audio-aac-remux"
				}
			case media.FlowActionReplaceOrSidecar:
				body.ReplaceOriginal = act.Params.Mode == "replace"
			case media.FlowActionTidyAudioSubs:
				if preInspect != nil && len(act.Params.Languages) > 0 {
					want := map[string]bool{}
					for _, l := range act.Params.Languages {
						want[strings.ToLower(strings.TrimSpace(l))] = true
					}
					if len(body.AudioStreams) == 0 {
						for _, a := range preInspect.Audio {
							if want[strings.ToLower(a.Language)] {
								body.AudioStreams = append(body.AudioStreams, a.Index)
							}
						}
						if len(body.AudioStreams) == 0 && len(preInspect.Audio) > 0 {
							body.AudioStreams = []int{preInspect.Audio[0].Index}
						}
					}
					if len(body.SubtitleStreams) == 0 {
						for _, sub := range preInspect.Subtitles {
							if want[strings.ToLower(sub.Language)] {
								body.SubtitleStreams = append(body.SubtitleStreams, sub.Index)
							}
						}
					}
				}
			case media.FlowActionDetectSkipMarkers:
				wantMarkers = true
			}
		}
		if wantMarkers && caps.FFprobeAvailable {
			if found, merr := media.DetectSkipMarkers(r.Context(), abs); merr == nil {
				found.RootID, found.RelPath = s.mainRootKey(r.Context()), rel
				_, _ = media.SaveSkipMarkers(r.Context(), s.db, found)
			}
		}
		if derivedPreset == "" {
			writeJSON(w, http.StatusOK, map[string]any{
				"skipped":      false,
				"flow_applied": true,
				"flow_id":      flow.ID,
				"evaluation":   ev,
			})
			return
		}
		body.PresetID = derivedPreset
	}

	preset, ok := media.ResolvePreset(r.Context(), s.db, body.PresetID)
	if !ok {
		writeError(w, http.StatusBadRequest, "unsupported preset_id")
		return
	}
	if body.SampleDurationSec < 0 {
		body.SampleDurationSec = 0
	}
	if body.SampleDurationSec > 0 {
		if body.SampleDurationSec < 5 {
			body.SampleDurationSec = 5
		}
		if body.SampleDurationSec > 60 {
			body.SampleDurationSec = 60
		}
		// Sample test encodes are strictly side-by-side and NEVER replace the original file.
		body.ReplaceOriginal = false
	}
	if body.SkipDone {
		// A converted copy is always written next to its original.
		besideSource := func(out string) bool {
			_, err := os.Lstat(filepath.Join(filepath.Dir(abs), filepath.Base(filepath.FromSlash(out))))
			return err == nil
		}
		done, err := s.transcoder.AlreadyConverted(r.Context(), rel, preset.ID, fi.Size(), body.ReplaceOriginal, besideSource)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if done {
			writeError(w, http.StatusConflict, "this file was already converted with the chosen profile")
			return
		}
	}
	hwReq := media.HWFamily(strings.ToLower(strings.TrimSpace(body.HW)))
	if hwReq == "" {
		hwReq = media.HWAuto
	}
	switch hwReq {
	case media.HWAuto, media.HWSoftware, media.HWVideoToolbox, media.HWNVENC, media.HWQSV, media.HWVAAPI:
	default:
		writeError(w, http.StatusBadRequest, "unsupported hw family")
		return
	}

	hwSel, err := media.SelectEncoder(caps, hwReq, preset.VideoCodec)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Inspect & dry-run BuildFFmpegArgs to fail fast on incompatible HDR/DV/stream selections
	var planWarnings []string
	if caps.FFprobeAvailable {
		var srcInspect media.InspectResult
		if preInspect != nil {
			srcInspect = *preInspect
		} else {
			var ierr error
			srcInspect, ierr = media.InspectFile(r.Context(), abs, rel)
			if ierr != nil {
				writeError(w, http.StatusBadRequest, ierr.Error())
				return
			}
		}
		if body.SkipAlreadyTarget && len(srcInspect.Video) > 0 {
			if why := media.AlreadyInTargetCodec(preset, srcInspect.Video[0].Codec); why != "" {
				writeError(w, http.StatusConflict, why)
				return
			}
		}
		tmpProbeOut := filepath.Join(filepath.Dir(abs), ".dryrun.vibarr.tmp.mp4")
		_, plan, perr := media.BuildFFmpegArgs(preset, hwSel, abs, tmpProbeOut, media.TranscodeOptions{
			Source:            srcInspect,
			AudioIndexes:      body.AudioStreams,
			SubtitleIndexes:   body.SubtitleStreams,
			SampleStartSec:    body.SampleStartSec,
			SampleDurationSec: body.SampleDurationSec,
		})
		if perr != nil {
			writeError(w, http.StatusBadRequest, perr.Error())
			return
		}
		if plan.NothingToDo {
			writeError(w, http.StatusConflict, "this file already matches the chosen profile, so there is nothing to convert")
			return
		}
		if body.ReplaceOriginal {
			if cerr := media.ReplaceConflict(abs, plan.OutExt); cerr != nil {
				writeError(w, http.StatusConflict, cerr.Error())
				return
			}
		}
		planWarnings = plan.Warnings
	}

	user, _ := auth.UserFromContext(r.Context())
	var uid int64
	if user != nil {
		uid = user.ID
	}
	row, err := s.transcoder.Create(r.Context(), rel, preset.ID, string(hwReq), media.StoredOptions{
		AudioStreams:      body.AudioStreams,
		SubtitleStreams:   body.SubtitleStreams,
		SampleStartSec:    body.SampleStartSec,
		SampleDurationSec: body.SampleDurationSec,
	}, body.ReplaceOriginal, fi.Size(), uid)
	if err != nil {
		if errors.Is(err, media.ErrDuplicateActiveTranscode) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	job, err := s.jobs.Enqueue(
		r.Context(),
		"media.transcode",
		map[string]any{"transcode_id": row.ID, "origin": "api.transcodes"},
		1,
		fmt.Sprintf("transcode:%d", row.ID),
	)
	if err != nil {
		_ = s.transcoder.MarkFailed(r.Context(), row.ID, "failed to enqueue worker job")
		writeError(w, http.StatusInternalServerError, "failed to enqueue transcode job")
		return
	}
	_ = s.transcoder.SetJobID(r.Context(), row.ID, job.ID)
	row.JobID = job.ID

	_, _ = s.events.Publish(r.Context(), "media.transcode_queued", map[string]any{
		"id": row.ID, "rel_path": row.RelPath, "preset_id": row.PresetID,
	}, "transcode", strconv.FormatInt(row.ID, 10))

	writeJSON(w, http.StatusCreated, map[string]any{
		"transcode": row,
		"warnings":  planWarnings,
	})
}

func (s *Server) handleTranscodeList(w http.ResponseWriter, r *http.Request) {
	limit := 25
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 100 {
		limit = l
	}
	list, err := s.transcoder.List(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleTranscodeGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid transcode id")
		return
	}
	row, err := s.transcoder.Load(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "transcode not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (s *Server) handleTranscodeCancel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid transcode id")
		return
	}
	row, err := s.transcoder.Load(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "transcode not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	switch row.State {
	case "queued":
		_, _ = s.transcoder.MarkCancelled(r.Context(), id)
		if s.worker != nil {
			s.worker.CancelTranscode(id)
		}
		if row.JobID > 0 {
			_ = s.jobs.Cancel(r.Context(), row.JobID)
		}
		_, _ = s.events.Publish(r.Context(), "media.transcode_cancelled", map[string]any{"id": id, "rel_path": row.RelPath}, "transcode", strconv.FormatInt(id, 10))
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": "cancelled"})
	case "running":
		if s.worker != nil && s.worker.CancelTranscode(id) {
			writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "cancelling": true})
			return
		}
		_, _ = s.transcoder.MarkCancelled(r.Context(), id)
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": "cancelled"})
	default:
		writeError(w, http.StatusConflict, "transcode is already in terminal state: "+row.State)
	}
}

// libraryScansPerUser limits how many library listings one account runs at once. Each listing walks
// the library folders on disk.
const libraryScansPerUser = 4

// libraryScanWait is how long a listing waits for one of its account's slots before it is refused.
var libraryScanWait = 10 * time.Second

var libraryScans = struct {
	mu      sync.Mutex
	running map[int64]int
}{running: map[int64]int{}}

func acquireLibraryScanSlot(ctx context.Context, userID int64) (release func(), ok bool) {
	deadline := time.NewTimer(libraryScanWait)
	defer deadline.Stop()
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for {
		libraryScans.mu.Lock()
		if libraryScans.running[userID] < libraryScansPerUser {
			libraryScans.running[userID]++
			libraryScans.mu.Unlock()
			return func() {
				libraryScans.mu.Lock()
				if libraryScans.running[userID]--; libraryScans.running[userID] <= 0 {
					delete(libraryScans.running, userID)
				}
				libraryScans.mu.Unlock()
			}, true
		}
		libraryScans.mu.Unlock()
		select {
		case <-retry.C:
		case <-deadline.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

// libraryScanReuse is how long searches and later pages keep using the last walk of a folder.
const libraryScanReuse = 30 * time.Second

var walkLibraryFolder = player.ScanLibraryAllowed

type libraryScanKey struct {
	srv *Server
	dir string
}

type libraryScan struct {
	mu      sync.Mutex
	started time.Time
	gen     int64
	files   []player.MediaFile
}

var libraryScanCache sync.Map // libraryScanKey -> *libraryScan

// scanWholeLibraryFolder lists every video in dir that allow accepts. With reuse it answers from a
// walk of the last libraryScanReuse unless the library changed since; without it, only from a walk
// that started after this call.
func (s *Server) scanWholeLibraryFolder(ctx context.Context, dir string, reuse bool, allow func(string) bool) ([]player.MediaFile, error) {
	asked := time.Now()
	key := libraryScanKey{srv: s, dir: dir}
	v, _ := libraryScanCache.LoadOrStore(key, &libraryScan{})
	scan := v.(*libraryScan)
	// The walk is shared and runs to its end, but nobody has to wait for it after leaving.
	for !scan.mu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	gen := s.loadWatchIndexGen(ctx)
	usable := scan.files != nil && scan.gen == gen &&
		(scan.started.After(asked) || (reuse && time.Since(scan.started) < libraryScanReuse))
	if !usable {
		started := time.Now()
		files, err := walkLibraryFolder(dir, -1, nil)
		if err != nil || len(files) == 0 {
			scan.files = nil
			scan.mu.Unlock()
			libraryScanCache.CompareAndDelete(key, v)
			return files, err
		}
		scan.started, scan.gen, scan.files = started, gen, files
		time.AfterFunc(libraryScanReuse, func() {
			scan.mu.Lock()
			defer scan.mu.Unlock()
			if scan.started.Equal(started) {
				scan.files = nil
				libraryScanCache.CompareAndDelete(key, v)
			}
		})
	}
	files := scan.files
	scan.mu.Unlock()

	out := make([]player.MediaFile, 0, len(files))
	for _, f := range files {
		if allow == nil || allow(f.RelPath) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *Server) handlePlayerLibrary(w http.ResponseWriter, r *http.Request) {
	root := s.configuredMediaDir(r)
	user, _ := auth.UserFromContext(r.Context())
	if user != nil {
		release, ok := acquireLibraryScanSlot(r.Context(), user.ID)
		if !ok {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, "Too many library requests from this account are still running; try again shortly.")
			return
		}
		defer release()
	}
	restricted := user == nil || (user.Role != "owner" && user.Role != "member")
	allowIn := func(scope library.RootID) func(string) bool {
		if !restricted {
			return nil
		}
		allowed := s.kidAllowedPathsIn(r.Context(), user, scope)
		return func(rel string) bool { return allowed[normalizeRelPath(rel)] }
	}
	// A paged request lists the whole folder and hands out one page of titles; the unpaged answer
	// keeps its 200-file cap per folder.
	page := parseWatchPage(r)
	scan := func(dir string, allow func(string) bool) ([]player.MediaFile, error) {
		if !page.paged {
			return walkLibraryFolder(dir, 200, allow)
		}
		return s.scanWholeLibraryFolder(r.Context(), dir, page.offset > 0 || page.query != "", allow)
	}
	files, err := scan(root, allowIn(""))
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		logInternalWatchError("player library scan", err)
		writeError(w, http.StatusInternalServerError, "Could not read the library. Try again.")
		return
	}
	labels := map[string]string{}
	if roots, lerr := s.library.ListRoots(r.Context()); lerr == nil {
		for _, lr := range roots {
			labels[string(lr.ID)] = lr.Label
			if lr.IsMain {
				for i := range files {
					files[i].RootID = string(lr.ID)
				}
				continue
			}
			more, serr := scan(lr.Path, allowIn(lr.ID))
			if serr != nil {
				continue
			}
			for i := range more {
				more[i].RootID = string(lr.ID)
			}
			files = append(files, more...)
		}
	}
	files = s.enrichPlayerFiles(r.Context(), user, files)
	filesTotal := len(files)
	if page.paged {
		files, filesTotal = pageWatchFiles(files, page)
	}
	onDemandCatalog, onDemandTotal, deliveryMode, canStreamOnDemand := s.loadOnDemandPlayerCatalogPage(r.Context(), user, page)
	visibleRoot := ""
	if hasOwnerPrivilege(user) {
		visibleRoot = root
	} else {
		labels = map[string]string{}
	}
	out := map[string]any{
		"media_dir":           visibleRoot,
		"root_labels":         labels,
		"files":               files,
		"ondemand_catalog":    onDemandCatalog,
		"delivery_mode":       deliveryMode,
		"can_stream_ondemand": canStreamOnDemand,
		"can_download":        user != nil && (hasOwnerPrivilege(user) || user.CanDownload),
	}
	if page.paged {
		out["offset"] = page.offset
		out["limit"] = page.limit
		out["files_titles_total"] = filesTotal
		out["ondemand_total"] = onDemandTotal
		out["has_more"] = page.offset+page.limit < max(filesTotal, onDemandTotal)
	}
	writeJSON(w, http.StatusOK, out)
}

// playbackPolicyRecheck is how often a running stream checks bedtime, the daily limit and lockdown.
var playbackPolicyRecheck = 15 * time.Second

// endWhenPolicyBlocks cuts the response off once CheckPlaybackPolicy no longer lets user watch. One
// response can carry a whole film, so the check made when it opens is not enough. Call the returned
// function before the handler returns.
func (s *Server) endWhenPolicyBlocks(w http.ResponseWriter, r *http.Request, user *auth.User) func() {
	if user == nil || user.Role == "owner" {
		return func() {}
	}
	every := playbackPolicyRecheck
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if blocked, _, _, _ := s.CheckPlaybackPolicy(r.Context(), user); blocked {
					_ = http.NewResponseController(w).SetWriteDeadline(time.Now())
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}

func (s *Server) handlePlayerStream(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if !player.IsVideoExt(filepath.Ext(strings.TrimSpace(rel))) {
		writeError(w, http.StatusBadRequest, "only supported video files can be streamed")
		return
	}
	if player.IsWorkFile(filepath.Base(normalizeRelPath(rel))) {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	rootDir, scope, status, err := s.playerRoot(r, rel)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	full, err := player.SafeResolve(rootDir, rel)
	if err != nil {
		logInternalWatchError("player media path", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	if user != nil {
		if stopped, stopMsg := s.directStreamStopReason(user.ID, string(scope), rel); stopped {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":   "stream stopped by server owner",
				"detail":  "stream stopped by server owner",
				"code":    "stream_terminated",
				"message": stopMsg,
			})
			return
		}
	}
	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "Too many concurrent media streams. Close another player tab and try again.")
		return
	}
	defer releaseSlot()
	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		// FIFOs/devices named *.mp4 would block ServeContent forever; only regular files are streamable.
		writeError(w, http.StatusNotFound, "invalid media file")
		return
	}
	streamCtx, releaseWatch := s.beginDirectWatchStream(w, r, user, string(scope), rel, "")
	defer releaseWatch()
	defer s.endStreamOnMaintenance(w)()
	defer s.endWhenPolicyBlocks(w, r, user)()
	// The viewer's own browser may keep the video (seeking, resume); a shared cache may not.
	w.Header().Set("Cache-Control", "private")
	if ct := player.VideoContentType(filepath.Ext(info.Name())); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), &ctxReadSeeker{ctx: streamCtx, rs: f})
}

func sanitizePlayerDownloadFilename(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "download"
	}
	return cleaned
}

type userDownloadKey struct {
	srv    *Server
	userID int64
}

var activePlayerDownloads struct {
	mu      sync.Mutex
	nextID  uint64
	cancels map[userDownloadKey]map[uint64]context.CancelFunc
}

func (s *Server) registerUserDownloadCancel(userID int64, cancel context.CancelFunc) func() {
	if s == nil || userID <= 0 || cancel == nil {
		return func() {}
	}
	key := userDownloadKey{srv: s, userID: userID}
	activePlayerDownloads.mu.Lock()
	if activePlayerDownloads.cancels == nil {
		activePlayerDownloads.cancels = make(map[userDownloadKey]map[uint64]context.CancelFunc)
	}
	activePlayerDownloads.nextID++
	id := activePlayerDownloads.nextID
	perUser := activePlayerDownloads.cancels[key]
	if perUser == nil {
		perUser = make(map[uint64]context.CancelFunc)
		activePlayerDownloads.cancels[key] = perUser
	}
	perUser[id] = cancel
	activePlayerDownloads.mu.Unlock()

	return func() {
		activePlayerDownloads.mu.Lock()
		if perUser := activePlayerDownloads.cancels[key]; perUser != nil {
			delete(perUser, id)
			if len(perUser) == 0 {
				delete(activePlayerDownloads.cancels, key)
			}
		}
		activePlayerDownloads.mu.Unlock()
	}
}

func (s *Server) cancelUserDownloads(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	key := userDownloadKey{srv: s, userID: userID}
	activePlayerDownloads.mu.Lock()
	perUser := activePlayerDownloads.cancels[key]
	delete(activePlayerDownloads.cancels, key)
	activePlayerDownloads.mu.Unlock()

	for _, cancel := range perUser {
		cancel()
	}
}

// handlePlayerDownload serves a library video as an attachment for owners or accounts with can_download enabled.
func (s *Server) handlePlayerDownload(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || (!hasOwnerPrivilege(user) && !user.CanDownload) {
		writeError(w, http.StatusForbidden, "media downloads are not enabled for this account")
		return
	}
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	rel := r.URL.Query().Get("path")
	if !player.IsVideoExt(filepath.Ext(strings.TrimSpace(rel))) {
		writeError(w, http.StatusBadRequest, "only supported video files can be downloaded")
		return
	}
	if player.IsWorkFile(filepath.Base(normalizeRelPath(rel))) {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	rootDir, scope, status, err := s.playerRoot(r, rel)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	full, err := player.SafeResolve(rootDir, rel)
	if err != nil {
		logInternalWatchError("player download path", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "Too many concurrent media streams. Close another player tab and try again.")
		return
	}
	defer releaseSlot()
	defer s.endStreamOnMaintenance(w)()
	defer s.endWhenPolicyBlocks(w, r, user)()
	dlCtx, dlCancel := context.WithCancel(r.Context())
	defer dlCancel()
	defer s.registerUserDownloadCancel(user.ID, dlCancel)()
	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "invalid media file")
		return
	}
	safeName := sanitizePlayerDownloadFilename(info.Name())
	disp := mime.FormatMediaType("attachment", map[string]string{"filename": safeName})
	if disp == "" {
		disp = `attachment; filename="download"`
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", disp)
	http.ServeContent(w, r, info.Name(), info.ModTime(), &ctxReadSeeker{ctx: dlCtx, rs: f})
}

func (s *Server) handlePlayerSubtitle(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(rel)))
	if ext != ".srt" && ext != ".vtt" {
		writeError(w, http.StatusBadRequest, "only .srt and .vtt subtitle files are supported")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	mediaDir, scope, status, err := s.playerRoot(r, rel)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) && !s.kidCanAccessSubtitleSiblingIn(r.Context(), user, scope, mediaDir, rel) {
		writeError(w, http.StatusForbidden, "subtitle not allowed for this profile")
		return
	}
	offsetMs, _ := strconv.ParseInt(r.URL.Query().Get("offset_ms"), 10, 64)
	full, err := player.SafeResolve(mediaDir, rel)
	if err != nil {
		logInternalWatchError("player subtitle path", err)
		writeError(w, http.StatusForbidden, "subtitle path not allowed")
		return
	}
	if s.subtitleSem != nil {
		select {
		case s.subtitleSem <- struct{}{}:
			defer func() { <-s.subtitleSem }()
		default:
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusTooManyRequests, "Too many subtitle requests in progress; try again shortly.")
			return
		}
	}
	const maxSubtitleFileBytes = 10 << 20 // 10 MiB hard cap prevents OOM on non-subtitle payloads
	sf, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "subtitle file not found")
		return
	}
	defer sf.Close()
	fi, err := sf.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "subtitle file not found")
		return
	}
	if fi.Size() > maxSubtitleFileBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "subtitle file exceeds 10 MiB limit")
		return
	}
	// Read through a hard limit on the already-open handle so a file growing after Stat cannot exceed the cap.
	raw, err := io.ReadAll(io.LimitReader(sf, maxSubtitleFileBytes+1))
	if err != nil {
		writeError(w, http.StatusNotFound, "subtitle file not found")
		return
	}
	if int64(len(raw)) > maxSubtitleFileBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "subtitle file exceeds 10 MiB limit")
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(player.RenderVTT(player.DecodeSubtitleText(raw), offsetMs)))
}

// trackProbeSlots limits how many videos are read at once to list their subtitle tracks. Each read is an
// ffprobe process that can run for up to 30 seconds.
var trackProbeSlots = make(chan struct{}, 3)

// trackProbeWait is how long a request waits for a slot. The player asks only once per video, so a short
// queue is better than an immediate refusal.
var trackProbeWait = 10 * time.Second

func acquireTrackProbeSlot(ctx context.Context) (release func(), ok bool) {
	timer := time.NewTimer(trackProbeWait)
	defer timer.Stop()
	select {
	case trackProbeSlots <- struct{}{}:
		return func() { <-trackProbeSlots }, true
	case <-timer.C:
	case <-ctx.Done():
	}
	return nil, false
}

func (s *Server) handlePlayerTracks(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if !player.IsVideoExt(filepath.Ext(strings.TrimSpace(rel))) || player.IsWorkFile(filepath.Base(normalizeRelPath(rel))) {
		writeError(w, http.StatusBadRequest, "unsupported video file")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	rootDir, scope, status, err := s.playerRoot(r, rel)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	full, err := player.SafeResolve(rootDir, rel)
	if err != nil {
		logInternalWatchError("player media path", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	release, ok := acquireTrackProbeSlot(r.Context())
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "Too many videos are being read right now; try again shortly.")
		return
	}
	defer release()
	tracks, err := media.ListEmbeddedTextSubtitles(r.Context(), full, normalizeRelPath(rel))
	if err != nil {
		// Degrade gracefully if ffprobe is unavailable or file has no text subtitle streams.
		writeJSON(w, http.StatusOK, map[string]any{"tracks": []media.TextSubtitleTrack{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tracks": tracks})
}

func (s *Server) handlePlayerEmbeddedSubtitle(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if !player.IsVideoExt(filepath.Ext(strings.TrimSpace(rel))) || player.IsWorkFile(filepath.Base(normalizeRelPath(rel))) {
		writeError(w, http.StatusBadRequest, "unsupported video file")
		return
	}
	streamIdx, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("stream")))
	if err != nil || streamIdx < 0 || streamIdx > 128 {
		writeError(w, http.StatusBadRequest, "invalid stream index")
		return
	}
	offsetMs, _ := strconv.ParseInt(r.URL.Query().Get("offset_ms"), 10, 64)
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	rootDir, scope, status, err := s.playerRoot(r, rel)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	if s.subtitleSem != nil {
		select {
		case s.subtitleSem <- struct{}{}:
			defer func() { <-s.subtitleSem }()
		default:
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusTooManyRequests, "Too many subtitle requests in progress; try again shortly.")
			return
		}
	}
	full, err := player.SafeResolve(rootDir, rel)
	if err != nil {
		logInternalWatchError("player media path", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	vtt, err := media.ExtractEmbeddedSubtitleVTT(r.Context(), full, normalizeRelPath(rel), streamIdx, offsetMs)
	if err != nil {
		if errors.Is(err, media.ErrSubtitleTrackNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, media.ErrSubtitleTrackImageBased) {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write(vtt)
}

func (s *Server) handleListSportsEvents(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	allowed := s.visibleTitleIDs(r.Context(), user)
	list, err := s.sports.List(r.Context(), allowed)
	if err != nil {
		logInternalWatchError("sports events list", err)
		writeError(w, http.StatusInternalServerError, "Could not load sports events. Try again.")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetSportsEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[id] {
		writeError(w, http.StatusForbidden, "event is not on your allowlist")
		return
	}
	ev, err := s.sports.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "event not found")
			return
		}
		logInternalWatchError("sports event get", err)
		writeError(w, http.StatusInternalServerError, "Could not load this event. Try again.")
		return
	}
	if !hasOwnerPrivilege(user) {
		ev.Candidates = nil
	}
	writeJSON(w, http.StatusOK, ev)
}

func (s *Server) handleCreateSportsEvent(w http.ResponseWriter, r *http.Request) {
	var in sports.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ev, err := s.sports.Create(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "event.added", map[string]any{"title": ev.Title, "league": ev.League}, "event", strconv.FormatInt(ev.ID, 10))
	writeJSON(w, http.StatusCreated, ev)
}

func (s *Server) handleUpdateSportsEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	var in sports.UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ev, err := s.sports.Update(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "event not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

func (s *Server) handleDeleteSportsEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	if err := s.sports.Delete(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "event not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateWatchIndex()
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleSearchSportsEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	out, err := s.sports.Search(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "event not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGrabSportsEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	var body struct {
		CandidateID int64 `json:"candidate_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.CandidateID <= 0 {
		writeError(w, http.StatusBadRequest, "candidate_id is required")
		return
	}
	dl, disp, err := s.sports.GrabCandidate(r.Context(), id, body.CandidateID)
	if err != nil {
		if writeTorrentKillSwitchError(w, err) {
			return
		}
		if errors.Is(err, sports.ErrCandidateStale) {
			writeJSON(w, http.StatusGone, map[string]string{"detail": err.Error(), "code": "candidate_expired"})
			return
		}
		if errors.Is(err, sports.ErrCandidateBlocklisted) || errors.Is(err, downloads.ErrReleaseBlocklisted) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": err.Error(), "code": "blocklisted"})
			return
		}
		if errors.Is(err, downloads.ErrDuplicateDownload) {
			var de *downloads.DuplicateError
			existingID := int64(0)
			if errors.As(err, &de) {
				existingID = de.ExistingID
			}
			writeJSON(w, http.StatusConflict, map[string]any{"detail": err.Error(), "code": "duplicate_download", "existing_id": existingID})
			return
		}
		if errors.Is(err, downloads.ErrInvalidLink) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": err.Error(), "code": "invalid_link"})
			return
		}
		if errors.Is(err, downloads.ErrClientPushFailed) {
			var pe *downloads.PushError
			var attempts []downloads.PushAttempt
			if errors.As(err, &pe) {
				attempts = pe.Attempts
			}
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"code":     "client_push_failed",
				"detail":   pushFailedDetail(err),
				"attempts": attempts,
			})
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "candidate not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "event.grabbed", map[string]any{
		"event_id":      id,
		"release_title": dl.ReleaseTitle,
		"client_name":   disp.ClientName,
		"external_id":   disp.ExternalID,
		"dispatched":    disp.Dispatched,
	}, "event", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusCreated, struct {
		downloads.DownloadItem
		Dispatch downloads.Dispatch `json:"dispatch"`
	}{DownloadItem: dl, Dispatch: disp})
}

func (s *Server) handleChannelsYTDLP(w http.ResponseWriter, r *http.Request) {
	mediaDir := s.configuredMediaDir(r)
	customBin := s.configuredSettingString(r, "ytdlp_path", "")
	info := creators.DetectBinary(r.Context(), customBin, mediaDir)
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	allowed := s.visibleTitleIDs(r.Context(), user)
	list, err := s.creators.List(r.Context(), allowed)
	if err != nil {
		logInternalWatchError("channels list", err)
		writeError(w, http.StatusInternalServerError, "Could not load channels. Try again.")
		return
	}
	if !hasOwnerPrivilege(user) {
		for i := range list {
			list[i].LastError = ""
		}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetChannel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid channel id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[id] {
		writeError(w, http.StatusForbidden, "channel is not on your allowlist")
		return
	}
	ch, err := s.creators.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "channel not found")
			return
		}
		logInternalWatchError("channel get", err)
		writeError(w, http.StatusInternalServerError, "Could not load this channel. Try again.")
		return
	}
	if !hasOwnerPrivilege(user) {
		ch.LastError = ""
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handleListChannelItems(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid channel id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[id] {
		writeError(w, http.StatusForbidden, "channel is not on your allowlist")
		return
	}
	items, err := s.creators.ListItems(r.Context(), id, 100)
	if err != nil {
		logInternalWatchError("channel items list", err)
		writeError(w, http.StatusInternalServerError, "Could not load this channel's videos. Try again.")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var in creators.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ch, err := s.creators.Create(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "channel.added", map[string]any{"title": ch.Title, "channel_key": ch.ChannelKey}, "channel", strconv.FormatInt(ch.ID, 10))
	writeJSON(w, http.StatusCreated, ch)
}

func (s *Server) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid channel id")
		return
	}
	var in creators.UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ch, err := s.creators.Update(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "channel not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid channel id")
		return
	}
	deleteFiles := r.URL.Query().Get("delete_files") == "1" || r.URL.Query().Get("delete_files") == "true"
	if err := s.creators.Delete(r.Context(), id, deleteFiles, s.configuredMediaDir(r)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "channel not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateWatchIndex()
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleSyncChannel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid channel id")
		return
	}
	if _, err := s.creators.Get(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "channel not found")
		return
	}
	job, err := s.jobs.Enqueue(
		r.Context(),
		"channel.sync",
		map[string]any{"title_id": id, "origin": "api.channels"},
		5,
		fmt.Sprintf("channel.sync:%d", id),
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleArchiveChannel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid channel id")
		return
	}
	if _, err := s.creators.Get(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "channel not found")
		return
	}
	job, err := s.jobs.Enqueue(
		r.Context(),
		"channel.archive",
		map[string]any{"title_id": id, "origin": "api.channels"},
		3,
		fmt.Sprintf("channel.archive:%d", id),
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "channel.archive_queued", map[string]any{"title_id": id, "job_id": job.ID}, "channel", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleContinueWatching(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok || user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	items, err := s.continueWatchingForUser(r.Context(), user)
	if err != nil {
		logInternalWatchError("continue watching", err)
		writeError(w, http.StatusInternalServerError, "Could not load Continue Watching. Try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// progressRoot picks the library folder a progress entry belongs to, the same way playback does:
// the requested folder, else the folder the catalog records for rel, else the main folder. scope is
// empty for the main folder, which is also how progress rows store it.
func (s *Server) progressRoot(r *http.Request, requested, rel string) (dir string, scope library.RootID, status int, err error) {
	requested = strings.TrimSpace(requested)
	root, err := s.library.PickRoot(r.Context(), requested, rel)
	if err != nil {
		switch {
		case errors.Is(err, library.ErrInvalidRelPath) && requested == "":
			return s.configuredMediaDir(r), "", http.StatusOK, nil
		case errors.Is(err, library.ErrRootRequired):
			return "", "", http.StatusBadRequest, err
		case errors.Is(err, library.ErrRootNotFound), errors.Is(err, library.ErrInvalidRelPath):
			return "", "", http.StatusNotFound, errors.New("media file not found")
		default:
			return "", "", http.StatusInternalServerError, errors.New("library folder lookup failed")
		}
	}
	if root.IsMain {
		return s.configuredMediaDir(r), "", http.StatusOK, nil
	}
	return root.Path, root.ID, http.StatusOK, nil
}

// progressItem is the library item behind a file in one folder, when the catalog knows it.
type progressItem struct {
	uid       string
	titleID   sql.NullInt64
	episodeID sql.NullInt64
	mediaType string
	tmdbID    int64
}

func (s *Server) lookupProgressItem(ctx context.Context, scope library.RootID, rel string) (progressItem, bool, error) {
	var it progressItem
	var id int64
	cond, extra := kidRootCond("x", scope)
	args := append([]any{rel}, extra...)
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT x.id, t.id, t.media_type, COALESCE(t.tmdb_id, 0) FROM slots x INNER JOIN titles t ON t.id = x.title_id WHERE x.file_path = ? AND "+cond+" LIMIT 1",
		args...,
	).Scan(&id, &it.titleID, &it.mediaType, &it.tmdbID)
	if err == nil {
		it.uid = fmt.Sprintf("slot:%d", id)
		return it, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return progressItem{}, false, err
	}
	err = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT x.id, t.id, t.media_type, COALESCE(t.tmdb_id, 0) FROM episodes x INNER JOIN titles t ON t.id = x.title_id WHERE x.file_path = ? AND "+cond+" LIMIT 1",
		args...,
	).Scan(&id, &it.titleID, &it.mediaType, &it.tmdbID)
	if err == nil {
		it.uid = fmt.Sprintf("episode:%d", id)
		it.episodeID = sql.NullInt64{Int64: id, Valid: true}
		return it, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return progressItem{}, false, err
	}
	err = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT x.id, t.id, t.media_type FROM channel_items x INNER JOIN titles t ON t.id = x.title_id WHERE x.file_path = ? AND "+cond+" LIMIT 1",
		args...,
	).Scan(&id, &it.titleID, &it.mediaType)
	if err == nil {
		it.uid = fmt.Sprintf("channel:%d", id)
		return it, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return progressItem{}, false, err
	}
	return progressItem{}, false, nil
}

// upsertWatchProgress writes playback progress for both browser and connected-device players.
// Catalog identity is treated as one coherent record: when a catalog match is established, all five
// identity columns are replaced atomically (clearing fields inapplicable to the new media kind such
// as episode_id when a path moves from TV to Movie); when lookup fails or finds no catalog match,
// any previously established enrichment on the existing row is preserved intact.
func (s *Server) upsertWatchProgress(ctx context.Context, userID int64, scope library.RootID, rel string, posS, durS float64, completed int) error {
	_, err := s.upsertWatchProgressAt(ctx, userID, scope, rel, posS, durS, completed, time.Time{})
	return err
}

// errProgressStale reports that a newer position than the one offered is already stored.
var errProgressStale = errors.New("a newer playback position is already saved")

// storedProgress is the row state upsertWatchProgressAt leaves (or finds, when stale).
type storedProgress struct {
	PositionS float64
	DurationS float64
	Completed bool
	UpdatedAt string
}

// How many saved positions one user keeps, newest first.
const (
	maxUnfinishedProgress = 500
	maxFinishedProgress   = 50000
)

// upsertWatchProgressAt is upsertWatchProgress for a position observed at clientAt. A non-zero
// clientAt (capped at now) becomes the row's updated_at, and an offer older than the stored row
// is refused with errProgressStale so a device replaying offline positions cannot rewind newer ones.
func (s *Server) upsertWatchProgressAt(ctx context.Context, userID int64, scope library.RootID, rel string, posS, durS float64, completed int, clientAt time.Time) (storedProgress, error) {
	nowT := time.Now().UTC()
	guard := !clientAt.IsZero()
	at := nowT
	if guard && clientAt.Before(nowT) {
		at = clientAt.UTC()
	}
	stored := storedProgress{PositionS: posS, DurationS: durS, Completed: completed != 0, UpdatedAt: at.Format(time.RFC3339Nano)}
	var item progressItem
	var found bool
	if _, isPeer := isPeerProgressKey(rel); !isPeer {
		var lerr error
		item, found, lerr = s.lookupProgressItem(ctx, scope, rel)
		if lerr != nil {
			found = false
		}
	}
	now := stored.UpdatedAt
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if guard {
			var prevAt string
			var prevPos, prevDur float64
			var prevDone int
			perr := tx.QueryRowContext(ctx,
				"SELECT position_s, duration_s, completed, updated_at FROM watch_progress WHERE user_id = ? AND root_id = ? AND rel_path = ?",
				userID, string(scope), rel,
			).Scan(&prevPos, &prevDur, &prevDone, &prevAt)
			if perr != nil && !errors.Is(perr, sql.ErrNoRows) {
				return perr
			}
			if perr == nil {
				if t, terr := time.Parse(time.RFC3339Nano, prevAt); terr == nil && t.After(at) {
					stored = storedProgress{PositionS: prevPos, DurationS: prevDur, Completed: prevDone != 0, UpdatedAt: prevAt}
					return errProgressStale
				}
			}
		}
		var query string
		if found {
			query = `
				INSERT INTO watch_progress (user_id, root_id, rel_path, media_uid, title_id, episode_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(user_id, root_id, rel_path) DO UPDATE SET
					media_uid = excluded.media_uid,
					title_id = excluded.title_id,
					episode_id = excluded.episode_id,
					media_type = excluded.media_type,
					tmdb_id = excluded.tmdb_id,
					position_s = excluded.position_s,
					duration_s = excluded.duration_s,
					completed = excluded.completed,
					updated_at = excluded.updated_at`
		} else {
			query = `
				INSERT INTO watch_progress (user_id, root_id, rel_path, media_uid, title_id, episode_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(user_id, root_id, rel_path) DO UPDATE SET
					position_s = excluded.position_s,
					duration_s = excluded.duration_s,
					completed = excluded.completed,
					updated_at = excluded.updated_at`
		}
		if _, err := tx.ExecContext(ctx, query,
			userID, string(scope), rel, item.uid, item.titleID, item.episodeID, item.mediaType, item.tmdbID, posS, durS, completed, now,
		); err != nil {
			return err
		}
		// Unfinished and finished rows have their own cap, so a long Continue Watching list never
		// costs the user their watched marks.
		keep := maxUnfinishedProgress
		if completed != 0 {
			keep = maxFinishedProgress
		}
		_, _ = tx.ExecContext(ctx,
			"DELETE FROM watch_progress WHERE id IN ("+
				"SELECT id FROM watch_progress WHERE user_id = ? AND completed = ? ORDER BY updated_at DESC LIMIT -1 OFFSET ?"+
				")",
			userID, completed, keep,
		)
		return nil
	})
	if err == nil && found && item.titleID.Valid && item.episodeID.Valid {
		s.maybeTriggerPilotPrefetchForUserID(ctx, userID, item.titleID.Int64, item.episodeID.Int64, posS, durS)
	}
	return stored, err
}

func (s *Server) handleGetProgress(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	rel := normalizeRelPath(r.URL.Query().Get("path"))
	if rel == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}
	var scope library.RootID
	if peerID, isPeer := isPeerProgressKey(rel); isPeer {
		if !hasOwnerPrivilege(user) {
			writeError(w, http.StatusForbidden, "Owner permission required")
			return
		}
		if _, err := s.exchange.GetPeer(r.Context(), peerID); err != nil {
			writeError(w, http.StatusNotFound, "connected server not found")
			return
		}
	} else {
		_, sc, status, err := s.progressRoot(r, r.URL.Query().Get("root_id"), rel)
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		scope = sc
		if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
			writeError(w, http.StatusForbidden, "not allowed")
			return
		}
	}
	empty := map[string]any{"rel_path": rel, "root_id": string(scope), "position_s": 0, "duration_s": 0, "completed": false}
	if user == nil || user.ID <= 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	var pos, dur float64
	var comp int
	var upd string
	err := s.db.Main.QueryRowContext(r.Context(),
		"SELECT position_s, duration_s, completed, updated_at FROM watch_progress WHERE user_id = ? AND root_id = ? AND rel_path = ?",
		user.ID, string(scope), rel,
	).Scan(&pos, &dur, &comp, &upd)
	if errors.Is(err, sql.ErrNoRows) {
		if item, ok, _ := s.lookupProgressItem(r.Context(), scope, rel); ok && item.uid != "" {
			err = s.db.ReadMain().QueryRowContext(r.Context(),
				"SELECT position_s, duration_s, completed, updated_at FROM watch_progress WHERE user_id = ? AND media_uid = ? ORDER BY updated_at DESC LIMIT 1",
				user.ID, item.uid,
			).Scan(&pos, &dur, &comp, &upd)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	if err != nil {
		logInternalWatchError("progress get", err)
		writeError(w, http.StatusInternalServerError, "Could not load the saved position. Try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rel_path":   rel,
		"root_id":    string(scope),
		"position_s": pos,
		"duration_s": dur,
		"completed":  comp != 0,
		"updated_at": upd,
	})
}

// progressStamp is the time and position of the last stored progress write for one file.
type progressStamp struct {
	at  time.Time
	pos float64
}

const progressSeekJumpS = 30

// shortLookS is how far into a title a viewer has to be before it counts as watching it.
const shortLookS = 30

func (s *Server) savedWatchProgress(ctx context.Context, userID int64, scope library.RootID, rel string) (storedProgress, bool) {
	var p storedProgress
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT position_s, duration_s, completed, updated_at FROM watch_progress WHERE user_id = ? AND root_id = ? AND rel_path = ?",
		userID, string(scope), rel,
	).Scan(&p.PositionS, &p.DurationS, &p.Completed, &p.UpdatedAt)
	return p, err == nil
}

func (s *Server) handlePutProgress(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Path       string  `json:"path"`
		RootID     string  `json:"root_id"`
		PositionS  float64 `json:"position_s"`
		DurationS  float64 `json:"duration_s"`
		PlayMode   string  `json:"play_mode"`
		ClientName string  `json:"client_name"`
		Paused     bool    `json:"paused"`
		// LiveChannel marks a program joined part-way on a Shuffle TV channel.
		LiveChannel bool `json:"live_channel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	rel := normalizeRelPath(body.Path)
	if rel == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}
	var scope library.RootID
	if peerID, isPeer := isPeerProgressKey(rel); isPeer {
		if !hasOwnerPrivilege(user) {
			writeError(w, http.StatusForbidden, "Owner permission required")
			return
		}
		if _, err := s.exchange.GetPeer(r.Context(), peerID); err != nil {
			writeError(w, http.StatusNotFound, "connected server not found")
			return
		}
	} else {
		if isPlayerSamplePath(rel) {
			writeError(w, http.StatusNotFound, "media file not found")
			return
		}
		rootDir, sc, status, err := s.progressRoot(r, body.RootID, rel)
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		scope = sc
		if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
			writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
			return
		}
		full, err := player.SafeResolve(rootDir, rel)
		if err != nil {
			writeError(w, http.StatusForbidden, "invalid media path")
			return
		}
		if fi, err := os.Stat(full); err != nil || !fi.Mode().IsRegular() {
			writeError(w, http.StatusNotFound, "media file not found")
			return
		}
	}
	if math.IsNaN(body.PositionS) || math.IsInf(body.PositionS, 0) ||
		math.IsNaN(body.DurationS) || math.IsInf(body.DurationS, 0) ||
		body.PositionS < 0 || body.PositionS > 86400 || body.DurationS < 0 || body.DurationS > 86400 ||
		(body.DurationS > 0 && body.PositionS > body.DurationS+5) {
		writeError(w, http.StatusBadRequest, "invalid position_s or duration_s")
		return
	}

	// Throttle rapid writes per (user, folder, path) except when crossing completion
	completed := 0
	if !body.LiveChannel && body.DurationS > 0 && (body.PositionS >= 0.92*body.DurationS || (body.DurationS > 300 && body.DurationS-body.PositionS <= 120)) {
		completed = 1
	}
	s.recordWatchProgress(r.Context(), r, user, string(scope), rel, body.PositionS, body.DurationS, completed != 0, body.Paused, body.PlayMode, body.ClientName)
	if body.LiveChannel {
		// Now Playing and the daily limit still count it; the viewer's own place in the title stays.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	tkey := fmt.Sprintf("%d:%s:%s", user.ID, scope, rel)
	s.progressMu.Lock()
	if completed == 0 {
		// A seek moves the position far, so it is saved even right after another save.
		if last, ok := s.progressThrottle[tkey]; ok && time.Since(last.at) < 5*time.Second && math.Abs(body.PositionS-last.pos) < progressSeekJumpS {
			s.progressMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	s.progressMu.Unlock()

	// A short look neither fills Continue Watching nor takes away a watched mark.
	if body.PositionS < shortLookS && completed == 0 {
		if saved, exists := s.savedWatchProgress(r.Context(), user.ID, scope, rel); !exists || saved.Completed {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	s.progressMu.Lock()
	s.progressThrottle[tkey] = progressStamp{at: time.Now(), pos: body.PositionS}
	if len(s.progressThrottle) > 10000 {
		cutoff := time.Now().Add(-5 * time.Minute)
		for k, ts := range s.progressThrottle {
			if ts.at.Before(cutoff) {
				delete(s.progressThrottle, k)
			}
		}
		if len(s.progressThrottle) > 10000 {
			// Still over cap: evict half
			n := 0
			for k := range s.progressThrottle {
				delete(s.progressThrottle, k)
				n++
				if n >= 5000 {
					break
				}
			}
		}
	}
	s.progressMu.Unlock()

	if err := s.upsertWatchProgress(r.Context(), user.ID, scope, rel, body.PositionS, body.DurationS, completed); err != nil {
		logInternalWatchError("progress save", err)
		writeError(w, http.StatusInternalServerError, "Could not save the position. Try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rel_path":   rel,
		"root_id":    string(scope),
		"position_s": body.PositionS,
		"duration_s": body.DurationS,
		"completed":  completed != 0,
	})
}

func (s *Server) handleDeleteProgress(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	rel := normalizeRelPath(r.URL.Query().Get("path"))
	if rel == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}
	var scope library.RootID
	if _, isPeer := isPeerProgressKey(rel); !isPeer {
		_, sc, status, err := s.progressRoot(r, r.URL.Query().Get("root_id"), rel)
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		scope = sc
	}
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "DELETE FROM watch_progress WHERE user_id = ? AND root_id = ? AND rel_path = ?", user.ID, string(scope), rel)
		return err
	}); err != nil {
		logInternalWatchError("progress delete", err)
		writeError(w, http.StatusInternalServerError, "Could not clear the saved position. Try again.")
		return
	}
	if user != nil {
		tkey := fmt.Sprintf("%d:%s:%s", user.ID, scope, rel)
		s.progressMu.Lock()
		delete(s.progressThrottle, tkey)
		s.progressMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
