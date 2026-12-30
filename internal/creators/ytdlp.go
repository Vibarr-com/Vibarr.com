package creators

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

const (
	fixedOutputTemplate = "%(upload_date>%Y-%m-%d)s - %(title).120B [%(id)s].%(ext)s"
	maxStdoutBytes      = 32 << 20 // 32 MiB
	maxStderrBytes      = 4096     // 4 KiB ring buffer
)

var QualityFormats = map[string]string{
	"best":  "bv*+ba/b",
	"1080p": "bv*[height<=1080]+ba/b[height<=1080]",
	"720p":  "bv*[height<=720]+ba/b[height<=720]",
	"480p":  "bv*[height<=480]+ba/b[height<=480]",
	"audio": "ba/b",
}

var (
	handleRe   = regexp.MustCompile(`^@[\p{L}\p{M}\p{N}._·-]{1,30}$`)
	ucIDRe     = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
	legacyChRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	videoIDRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	slugKeepRe = regexp.MustCompile(`[^a-z0-9-]+`)
	dashRunRe  = regexp.MustCompile(`-+`)
)

var windowsReservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

type BinaryInfo struct {
	Available bool   `json:"available"`
	Path      string `json:"path"`
	Version   string `json:"version"`
	Error     string `json:"error,omitempty"`
}

type SyncedVideo struct {
	VideoID      string `json:"video_id"`
	Title        string `json:"title"`
	UploadDate   string `json:"upload_date"`
	DurationS    int    `json:"duration_s"`
	ThumbnailURL string `json:"thumbnail_url"`
}

type SyncResult struct {
	ChannelTitle string        `json:"channel_title"`
	AvatarURL    string        `json:"avatar_url"`
	Videos       []SyncedVideo `json:"videos"`
}

type ArchiveResult struct {
	ArchivedRelPaths []string `json:"archived_rel_paths"`
	VideoIDs         []string `json:"video_ids"`
	HitMaxCap        bool     `json:"hit_max_cap"`
	Warning          string   `json:"warning,omitempty"`
}

// ValidateChannelURL strictly validates a YouTube channel URL (or @handle / bare youtube.com shorthand)
// and rebuilds a canonical HTTPS URL. Raw client URLs are never passed directly to yt-dlp.
func ValidateChannelURL(raw string) (canonURL string, key string, err error) {
	raw = strings.Trim(raw, " \t")
	if len(raw) == 0 || len(raw) > 512 {
		return "", "", errors.New("channel URL must be between 1 and 512 bytes")
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f {
			return "", "", errors.New("channel URL must not contain whitespace or control characters")
		}
	}
	if strings.HasPrefix(raw, "-") {
		return "", "", errors.New("channel URL must not begin with '-'")
	}
	// Accept convenient shorthand: "@handle" or bare "youtube.com/..." without https://.
	switch {
	case strings.HasPrefix(raw, "@"):
		raw = "https://www.youtube.com/" + raw
	case strings.HasPrefix(strings.ToLower(raw), "youtube.com/") ||
		strings.HasPrefix(strings.ToLower(raw), "www.youtube.com/") ||
		strings.HasPrefix(strings.ToLower(raw), "m.youtube.com/"):
		raw = "https://" + raw
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", "", errors.New("channel URL must use https or http scheme")
	}
	if u.User != nil {
		return "", "", errors.New("channel URL must not contain userinfo")
	}
	if u.Port() != "" {
		return "", "", errors.New("channel URL must not specify a custom port")
	}
	if u.Fragment != "" {
		return "", "", errors.New("channel URL must not contain a fragment")
	}

	host := strings.ToLower(u.Hostname())
	switch host {
	case "youtube.com", "www.youtube.com", "m.youtube.com":
	default:
		return "", "", fmt.Errorf("unsupported host %q (only youtube.com channels are allowed)", host)
	}

	trimmed := strings.Trim(u.Path, "/")
	if trimmed == "" {
		return "", "", errors.New("channel path is required")
	}
	parts := strings.Split(trimmed, "/")

	switch {
	case strings.HasPrefix(parts[0], "@"):
		if !handleRe.MatchString(parts[0]) {
			return "", "", errors.New("invalid YouTube @handle")
		}
		if len(parts) > 2 || (len(parts) == 2 && !isAllowedTab(parts[1])) {
			return "", "", errors.New("unexpected path segments after @handle")
		}
		key = parts[0]
	case parts[0] == "channel" && len(parts) >= 2:
		if !ucIDRe.MatchString(parts[1]) {
			return "", "", errors.New("invalid YouTube channel UC ID")
		}
		if len(parts) > 3 || (len(parts) == 3 && !isAllowedTab(parts[2])) {
			return "", "", errors.New("unexpected path segments after channel ID")
		}
		key = "channel/" + parts[1]
	case (parts[0] == "c" || parts[0] == "user") && len(parts) >= 2:
		if !legacyChRe.MatchString(parts[1]) {
			return "", "", errors.New("invalid YouTube channel name")
		}
		if len(parts) > 3 || (len(parts) == 3 && !isAllowedTab(parts[2])) {
			return "", "", errors.New("unexpected path segments after channel name")
		}
		key = parts[0] + "/" + parts[1]
	default:
		return "", "", errors.New("URL must point to a YouTube channel (/@handle, /channel/UC..., /c/..., or /user/...)")
	}

	canonURL = "https://www.youtube.com" + (&url.URL{Path: "/" + key + "/videos"}).EscapedPath()
	return canonURL, key, nil
}

func isAllowedTab(tab string) bool {
	switch strings.ToLower(tab) {
	case "videos", "featured", "streams", "shorts", "playlists":
		return true
	default:
		return false
	}
}

// SanitizeSlug converts an arbitrary name or handle into a safe cross-platform ASCII folder slug.
func SanitizeSlug(input string, fallbackID int64) string {
	s := strings.ToLower(strings.TrimSpace(input))
	s = strings.TrimPrefix(s, "@")
	s = strings.TrimPrefix(s, "channel/")
	s = strings.TrimPrefix(s, "c/")
	s = strings.TrimPrefix(s, "user/")
	s = slugKeepRe.ReplaceAllString(s, "-")
	s = dashRunRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	if s == "" || s == "." || s == ".." {
		if fallbackID > 0 {
			s = fmt.Sprintf("channel-%d", fallbackID)
		} else {
			s = "channel"
		}
	}
	if windowsReservedNames[s] {
		s += "-ch"
	}
	return s
}

// IsRelContained checks whether target lies strictly inside (or equals) root using filepath.Rel.
// caseInsensitive allows testing Windows-style path comparison deterministically on every OS.
func IsRelContained(root, target string, caseInsensitive bool) bool {
	r, t := filepath.Clean(root), filepath.Clean(target)
	if caseInsensitive {
		r = strings.ToLower(r)
		t = strings.ToLower(t)
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	// Also reject cross-slash parent segments if running cross-platform tests
	if strings.HasPrefix(filepath.ToSlash(rel), "../") {
		return false
	}
	return true
}

// JailDir validates and resolves <mediaDir>/Creators/<slug>, refusing symlinked jails or escapes.
func JailDir(mediaDir, slug string) (string, error) {
	if strings.TrimSpace(mediaDir) == "" {
		return "", errors.New("media_dir is not configured")
	}
	cleanSlug := SanitizeSlug(slug, 0)
	if cleanSlug != slug || strings.ContainsAny(slug, `/\`) || slug == "." || slug == ".." {
		return "", errors.New("invalid channel folder slug")
	}
	absRoot, err := filepath.Abs(mediaDir)
	if err != nil {
		return "", err
	}
	realRoot := absRoot
	if eval, err := filepath.EvalSymlinks(absRoot); err == nil {
		realRoot = eval
	}
	creatorsBase := filepath.Join(realRoot, "Creators")
	if fi, err := os.Lstat(creatorsBase); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("Creators directory must not be a symlink")
		}
	}
	jail := filepath.Join(creatorsBase, slug)
	if !IsRelContained(creatorsBase, jail, runtime.GOOS == "windows") {
		return "", errors.New("channel folder escapes Creators jail")
	}
	if fi, err := os.Lstat(jail); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("channel jail directory must not be a symlink")
		}
		if evalJail, err := filepath.EvalSymlinks(jail); err == nil {
			if !IsRelContained(creatorsBase, evalJail, runtime.GOOS == "windows") {
				return "", errors.New("channel jail resolves outside Creators directory")
			}
			return evalJail, nil
		}
	}
	return jail, nil
}

// EnsureJailDir creates <mediaDir>/Creators/<slug> and <.tmp> after verifying no symlinks or escapes.
func EnsureJailDir(mediaDir, slug string) (string, error) {
	jail, err := JailDir(mediaDir, slug)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(jail, ".tmp"), 0o755); err != nil {
		return "", err
	}
	// Re-verify after creation
	return JailDir(mediaDir, slug)
}

// folderOwnerFile names the channel a folder was archived from, so videos kept after the channel
// is removed are only ever handed back to that same channel.
const folderOwnerFile = ".vibarr-channel"

func markFolderOwner(jail, key string) {
	p := filepath.Join(jail, folderOwnerFile)
	if _, err := os.Lstat(p); err == nil {
		return
	}
	_ = os.WriteFile(p, []byte(key+"\n"), 0o644)
}

// folderHoldsOtherFiles reports whether Creators/<slug> already has files that are not known to
// come from the channel key.
func folderHoldsOtherFiles(mediaDir, slug, key string) bool {
	jail, err := JailDir(mediaDir, slug)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(jail)
	if err != nil {
		return false
	}
	hasFiles := false
	for _, e := range entries {
		switch e.Name() {
		case ".tmp":
		case folderOwnerFile:
			if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && fi.Size() < 1024 {
				if raw, err := os.ReadFile(filepath.Join(jail, folderOwnerFile)); err == nil && strings.EqualFold(strings.TrimSpace(string(raw)), key) {
					return false
				}
			}
			hasFiles = true
		default:
			hasFiles = true
		}
	}
	return hasFiles
}

// VerifyInsideJail validates a yt-dlp reported filepath against jail and returns the path relative to mediaDir.
func VerifyInsideJail(mediaDir, jail, candidate string) (string, error) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return "", errors.New("empty filepath")
	}
	realJail, err := filepath.EvalSymlinks(jail)
	if err != nil {
		return "", err
	}
	realCand, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	ci := runtime.GOOS == "windows"
	if !IsRelContained(realJail, realCand, ci) {
		return "", errors.New("file escapes channel jail")
	}
	realMedia, err := filepath.EvalSymlinks(mediaDir)
	if err != nil {
		realMedia, _ = filepath.Abs(mediaDir)
	}
	rel, err := filepath.Rel(realMedia, realCand)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", errors.New("file escapes media_dir")
	}
	return filepath.ToSlash(rel), nil
}

// ResolveBinary locates yt-dlp safely (refusing relative ./yt-dlp via exec.ErrDot and refusing binaries inside mediaDir).
func ResolveBinary(customPath, mediaDir string) (string, error) {
	if p := strings.TrimSpace(customPath); p != "" {
		if !filepath.IsAbs(p) {
			return "", errors.New("custom yt-dlp path must be absolute")
		}
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			return "", errors.New("custom yt-dlp path must be an existing regular file")
		}
		if mediaDir != "" {
			if absM, err := filepath.Abs(mediaDir); err == nil {
				if IsRelContained(absM, p, runtime.GOOS == "windows") {
					return "", errors.New("yt-dlp binary must not reside inside media_dir")
				}
				realM, errM := filepath.EvalSymlinks(absM)
				realP, errP := filepath.EvalSymlinks(p)
				if errM == nil && errP == nil && IsRelContained(realM, realP, runtime.GOOS == "windows") {
					return "", errors.New("yt-dlp binary must not reside inside media_dir")
				}
			}
		}
		return p, nil
	}
	found, err := exec.LookPath("yt-dlp")
	if err != nil {
		return "", err
	}
	return found, nil
}

// DetectBinary probes yt-dlp --version with a 10-second deadline.
func DetectBinary(ctx context.Context, customPath, mediaDir string) BinaryInfo {
	bin, err := ResolveBinary(customPath, mediaDir)
	if err != nil {
		return BinaryInfo{Available: false, Error: err.Error()}
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "--version")
	cmd.Env = trimmedEnv()
	configureCmd(cmd)
	out, err := cmd.Output()
	if err != nil {
		return BinaryInfo{Available: false, Path: bin, Error: err.Error()}
	}
	return BinaryInfo{
		Available: true,
		Path:      bin,
		Version:   strings.TrimSpace(string(out)),
	}
}

const (
	maxListingTitleRunes = 200
	maxListingDurationS  = 30 * 24 * 60 * 60
)

// syncListingLimit is how many of a channel's newest videos one sync asks yt-dlp to list.
func syncListingLimit(maxVideos int) int {
	if maxVideos < 1 {
		maxVideos = 1
	}
	if maxVideos > 500 {
		maxVideos = 500
	}
	return maxVideos * 2
}

// clampListingText trims a title reported by yt-dlp and bounds its length.
func clampListingText(raw string) string {
	s := strings.TrimSpace(strings.ToValidUTF8(raw, ""))
	if r := []rune(s); len(r) > maxListingTitleRunes {
		s = strings.TrimSpace(string(r[:maxListingTitleRunes]))
	}
	return s
}

// BuildArgs constructs the exact hardened yt-dlp argv for "sync" or "archive" mode.
// Pure function so flag-injection resistance and invariants are directly unit-testable.
func BuildArgs(mode string, ch Channel, jailDir string) ([]string, error) {
	canonURL, _, err := ValidateChannelURL(ch.ChannelURL)
	if err != nil {
		return nil, err
	}
	fmtSpec, ok := QualityFormats[ch.Quality]
	if !ok {
		return nil, fmt.Errorf("unsupported quality %q", ch.Quality)
	}
	maxVid := ch.MaxVideos
	if maxVid < 1 {
		maxVid = 1
	}
	if maxVid > 500 {
		maxVid = 500
	}

	remaining := maxVid - ch.ArchivedCount
	if mode == "archive" && remaining < 1 {
		return nil, errors.New("channel already holds its maximum number of archived videos")
	}

	args := []string{
		"--ignore-config",
		"--no-exec",
		"--no-color",
		"--newline",
		"--use-extractors", "youtube,youtube:tab",
	}

	switch mode {
	case "sync":
		args = append(args,
			"--flat-playlist",
			"-J",
			"--playlist-end", strconv.Itoa(syncListingLimit(ch.MaxVideos)),
		)
	case "archive":
		if strings.TrimSpace(jailDir) == "" {
			return nil, errors.New("jailDir is required for archive mode")
		}
		args = append(args,
			"--restrict-filenames",
			"--no-overwrites",
			"--no-mtime",
			"--paths", "home:"+jailDir,
			"--paths", "temp:"+filepath.Join(jailDir, ".tmp"),
			"-o", fixedOutputTemplate,
			"-f", fmtSpec,
			"--merge-output-format", "mkv",
			"--download-archive", filepath.Join(jailDir, ".vibarr-archive.txt"),
			"--playlist-end", strconv.Itoa(syncListingLimit(ch.MaxVideos)),
			"--max-downloads", strconv.Itoa(remaining),
			"--max-filesize", "20G",
			"--match-filter", "!is_live & live_status!=is_upcoming",
		)
		if ch.KeepSubtitles {
			args = append(args, "--write-subs", "--sub-langs", "en.*", "--embed-subs")
		}
		args = append(args, "--print", "after_move:filepath")
	default:
		return nil, fmt.Errorf("unknown yt-dlp mode %q", mode)
	}

	// "--" MUST be second-to-last and the canonical URL MUST be last.
	args = append(args, "--", canonURL)
	return args, nil
}

func trimmedEnv() []string {
	keys := []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TEMP", "TMP", "LANG", "LC_ALL"}
	var env []string
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// tailBuffer keeps only the last maxBytes written (4 KiB stderr ring buffer).
type tailBuffer struct {
	max int
	buf []byte
}

func (tb *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= tb.max {
		tb.buf = append(tb.buf[:0], p[len(p)-tb.max:]...)
		return n, nil
	}
	if len(tb.buf)+len(p) > tb.max {
		drop := len(tb.buf) + len(p) - tb.max
		tb.buf = append(tb.buf[:0], tb.buf[drop:]...)
	}
	tb.buf = append(tb.buf, p...)
	return n, nil
}

func (tb *tailBuffer) String() string {
	return strings.TrimSpace(string(tb.buf))
}

// RunSync fetches flat playlist metadata for a channel using yt-dlp (no shell, 2-min deadline).
func RunSync(ctx context.Context, bin string, ch Channel, jailDir string) (SyncResult, string, error) {
	args, err := BuildArgs("sync", ch, jailDir)
	if err != nil {
		return SyncResult{}, "", err
	}
	sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(sctx, bin, args...)
	cmd.Dir = jailDir
	cmd.Env = trimmedEnv()
	configureCmd(cmd)
	releaseLifetime := procutil.TieToParentLifetime(cmd)
	defer releaseLifetime()

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return SyncResult{}, "", err
	}
	stderrTail := &tailBuffer{max: maxStderrBytes}
	cmd.Stderr = stderrTail

	if err := cmd.Start(); err != nil {
		return SyncResult{}, stderrTail.String(), err
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdoutPipe, maxStdoutBytes))
	// Keep draining past the cap so yt-dlp never blocks on a full pipe until its deadline.
	overflow, _ := io.Copy(io.Discard, stdoutPipe)
	waitErr := cmd.Wait()
	if waitErr != nil {
		return SyncResult{}, stderrTail.String(), fmt.Errorf("yt-dlp sync failed: %w (%s)", waitErr, stderrTail.String())
	}
	if readErr != nil {
		return SyncResult{}, stderrTail.String(), readErr
	}
	if overflow > 0 {
		return SyncResult{}, stderrTail.String(), fmt.Errorf("yt-dlp printed more output than Vibarr accepts (%d MiB); the channel listing was ignored", maxStdoutBytes>>20)
	}

	var payload struct {
		Title      string `json:"title"`
		Channel    string `json:"channel"`
		Thumbnails []struct {
			URL string `json:"url"`
		} `json:"thumbnails"`
		Entries []struct {
			ID         string  `json:"id"`
			Title      string  `json:"title"`
			UploadDate string  `json:"upload_date"`
			Duration   float64 `json:"duration"`
			Thumbnails []struct {
				URL string `json:"url"`
			} `json:"thumbnails"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &payload); err != nil {
		return SyncResult{}, stderrTail.String(), fmt.Errorf("parse yt-dlp json: %w", err)
	}

	limit := syncListingLimit(ch.MaxVideos)
	res := SyncResult{
		ChannelTitle: clampListingText(payload.Channel),
		Videos:       make([]SyncedVideo, 0, min(len(payload.Entries), limit)),
	}
	if res.ChannelTitle == "" {
		res.ChannelTitle = clampListingText(payload.Title)
	}
	if len(payload.Thumbnails) > 0 {
		res.AvatarURL = payload.Thumbnails[len(payload.Thumbnails)-1].URL
	}
	for _, e := range payload.Entries {
		if len(res.Videos) >= limit {
			break
		}
		if !videoIDRe.MatchString(e.ID) {
			continue
		}
		thumb := ""
		if len(e.Thumbnails) > 0 {
			thumb = safeAvatarURL(e.Thumbnails[len(e.Thumbnails)-1].URL)
		}
		duration := 0
		if e.Duration > 0 && e.Duration <= maxListingDurationS {
			duration = int(e.Duration)
		}
		res.Videos = append(res.Videos, SyncedVideo{
			VideoID:      e.ID,
			Title:        clampListingText(e.Title),
			UploadDate:   formatYTDLPDate(e.UploadDate),
			DurationS:    duration,
			ThumbnailURL: thumb,
		})
	}
	return res, stderrTail.String(), nil
}

// RunArchive downloads the videos still missing up to max_videos into jailDir (no shell, exit code 101 = success).
func RunArchive(ctx context.Context, bin string, ch Channel, mediaDir, jailDir string) (ArchiveResult, string, error) {
	args, err := BuildArgs("archive", ch, jailDir)
	if err != nil {
		return ArchiveResult{}, "", err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = jailDir
	cmd.Env = trimmedEnv()
	configureCmd(cmd)
	releaseLifetime := procutil.TieToParentLifetime(cmd)
	defer releaseLifetime()

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return ArchiveResult{}, "", err
	}
	stderrTail := &tailBuffer{max: maxStderrBytes}
	cmd.Stderr = stderrTail

	if err := cmd.Start(); err != nil {
		return ArchiveResult{}, stderrTail.String(), err
	}
	rawOut, _ := io.ReadAll(io.LimitReader(stdoutPipe, maxStdoutBytes))
	// Keep draining past the cap so yt-dlp never blocks on a full pipe until the archive timeout.
	_, _ = io.Copy(io.Discard, stdoutPipe)
	waitErr := cmd.Wait()

	res := ArchiveResult{}
	sc := bufio.NewScanner(bytes.NewReader(rawOut))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		rel, err := VerifyInsideJail(mediaDir, jailDir, line)
		if err != nil {
			// Drop any path that escapes jail or does not resolve inside mediaDir
			continue
		}
		res.ArchivedRelPaths = append(res.ArchivedRelPaths, rel)
		// Always keep VideoIDs 1:1 aligned with ArchivedRelPaths so a non-matching filename
		// never shifts subsequent entries onto the wrong video ID.
		res.VideoIDs = append(res.VideoIDs, extractVideoIDFromFilename(filepath.Base(rel)))
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		code := -1
		if errors.As(waitErr, &exitErr) && ctx.Err() == nil {
			code = exitErr.ExitCode()
		}
		switch {
		case code == 101:
			// Exit code 101 = --max-downloads cap reached cleanly.
			res.HitMaxCap = true
		case code == 1 && len(res.ArchivedRelPaths) > 0:
			// yt-dlp also exits 1 when it skipped an unavailable video and archived the others.
			res.Warning = stderrTail.String()
		default:
			return res, stderrTail.String(), fmt.Errorf("yt-dlp archive failed: %w (%s)", waitErr, stderrTail.String())
		}
	}
	return res, stderrTail.String(), nil
}

func formatYTDLPDate(raw string) string {
	if len(raw) != 8 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return ""
		}
	}
	return raw[0:4] + "-" + raw[4:6] + "-" + raw[6:8]
}

var bracketIDRe = regexp.MustCompile(`\[([A-Za-z0-9_-]{11})\]\.[^.]+$`)

func extractVideoIDFromFilename(name string) string {
	m := bracketIDRe.FindStringSubmatch(name)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

var uploadDatePrefixRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} - `)

// uploadDateFromPath reads the date that fixedOutputTemplate puts in front of an archived file name.
func uploadDateFromPath(rel string) string {
	name := path.Base(rel)
	if !uploadDatePrefixRe.MatchString(name) {
		return ""
	}
	return name[:len("2006-01-02")]
}

// videoNameFromPath rebuilds a readable title from a file name written with fixedOutputTemplate.
func videoNameFromPath(rel string) string {
	name := path.Base(rel)
	id := extractVideoIDFromFilename(name)
	if loc := bracketIDRe.FindStringIndex(name); loc != nil {
		name = name[:loc[0]]
	}
	name = strings.TrimPrefix(uploadDatePrefixRe.ReplaceAllString(name, ""), "NA - ")
	name = strings.Join(strings.Fields(strings.ReplaceAll(name, "_", " ")), " ")
	if name == "" {
		return id
	}
	return name
}
