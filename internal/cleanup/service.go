package cleanup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
)

var (
	ErrDryRun            = errors.New("rule is in dry-run mode; switch rule to live before applying")
	ErrAlreadyRunning    = errors.New("a cleanup preview or apply is already running")
	ErrInvalidPreview    = errors.New("preview run is missing, stale (>60m), or belongs to another rule")
	ErrMediaDirUnset     = errors.New("media_dir is not explicitly configured; refusing to run cleanup")
	ErrMediaDirUnmounted = errors.New("media_dir appears empty or unmounted; refusing cleanup to protect your library database")
	ErrConfirmRequired   = errors.New("explicit confirmation is required")
)

type Rule struct {
	ID                  int64  `json:"id"`
	Name                string `json:"name"`
	Enabled             bool   `json:"enabled"`
	MediaScope          string `json:"media_scope"` // movie | tv | both
	MatchProfilesCSV    string `json:"match_profiles_csv"`
	MatchResolutionsCSV string `json:"match_resolutions_csv"`
	MinDaysSinceWatched int    `json:"min_days_since_watched"`
	MinDaysSinceAdded   int    `json:"min_days_since_added"`
	RequireWatched      bool   `json:"require_watched"`
	WatchedScope        string `json:"watched_scope"` // any | all_adults
	Keep4K              bool   `json:"keep_4k"`
	ProtectKids         bool   `json:"protect_kids"`
	KeepLastCopy        bool   `json:"keep_last_copy"`
	MaxItemsPerRun      int    `json:"max_items_per_run"`
	MaxBytesPerRun      int64  `json:"max_bytes_per_run"`
	GraceDays           int    `json:"grace_days"`
	DryRun              bool   `json:"dry_run"`
	LastRunAt           string `json:"last_run_at"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
}

type CreateRuleInput struct {
	Name                string `json:"name"`
	Enabled             *bool  `json:"enabled"`
	MediaScope          string `json:"media_scope"`
	MatchProfilesCSV    string `json:"match_profiles_csv"`
	MatchResolutionsCSV string `json:"match_resolutions_csv"`
	MinDaysSinceWatched int    `json:"min_days_since_watched"`
	MinDaysSinceAdded   int    `json:"min_days_since_added"`
	RequireWatched      *bool  `json:"require_watched"`
	WatchedScope        string `json:"watched_scope"`
	Keep4K              *bool  `json:"keep_4k"`
	ProtectKids         *bool  `json:"protect_kids"`
	KeepLastCopy        *bool  `json:"keep_last_copy"`
	MaxItemsPerRun      int    `json:"max_items_per_run"`
	MaxBytesPerRun      int64  `json:"max_bytes_per_run"`
	GraceDays           int    `json:"grace_days"`
	DryRun              *bool  `json:"dry_run"` // nil -> true (ALWAYS defaults to dry-run!)
}

type UpdateRuleInput struct {
	Name                *string `json:"name"`
	Enabled             *bool   `json:"enabled"`
	MediaScope          *string `json:"media_scope"`
	MatchProfilesCSV    *string `json:"match_profiles_csv"`
	MatchResolutionsCSV *string `json:"match_resolutions_csv"`
	MinDaysSinceWatched *int    `json:"min_days_since_watched"`
	MinDaysSinceAdded   *int    `json:"min_days_since_added"`
	RequireWatched      *bool   `json:"require_watched"`
	WatchedScope        *string `json:"watched_scope"`
	Keep4K              *bool   `json:"keep_4k"`
	ProtectKids         *bool   `json:"protect_kids"`
	KeepLastCopy        *bool   `json:"keep_last_copy"`
	MaxItemsPerRun      *int    `json:"max_items_per_run"`
	MaxBytesPerRun      *int64  `json:"max_bytes_per_run"`
	GraceDays           *int    `json:"grace_days"`
	DryRun              *bool   `json:"dry_run"`
	ConfirmLive         bool    `json:"confirm_live"`
}

type Run struct {
	ID             int64  `json:"id"`
	RuleID         int64  `json:"rule_id"`
	RuleName       string `json:"rule_name"`
	Trigger        string `json:"trigger"`
	Mode           string `json:"mode"`
	State          string `json:"state"`
	PreviewRunID   int64  `json:"preview_run_id"`
	Candidates     int    `json:"candidates"`
	Protected      int    `json:"protected"`
	Deleted        int    `json:"deleted"`
	BytesCandidate int64  `json:"bytes_candidate"`
	BytesReclaimed int64  `json:"bytes_reclaimed"`
	Error          string `json:"error"`
	RequestedBy    int64  `json:"requested_by"`
	StartedAt      string `json:"started_at"`
	FinishedAt     string `json:"finished_at"`
}

type RunItem struct {
	ID            int64  `json:"id"`
	RunID         int64  `json:"run_id"`
	Kind          string `json:"kind"` // slot | episode
	ItemID        int64  `json:"item_id"`
	TitleID       int64  `json:"title_id"`
	TitleName     string `json:"title_name"`
	ItemLabel     string `json:"item_label"`
	RelPath       string `json:"rel_path"`
	SizeBytes     int64  `json:"size_bytes"`
	Resolution    string `json:"resolution"`
	LastWatchedAt string `json:"last_watched_at"`
	Action        string `json:"action"` // would_delete | deleted | already_missing | protected | refused | error
	Reason        string `json:"reason"`

	rootKey string // library folder of the file; empty for the main folder
}

// fileKey identifies a physical file: its library folder plus its relative path.
func fileKey(rootKey, rel string) string { return rootKey + "\x00" + rel }

type SchedPayload struct {
	DryRun  bool    `json:"dry_run"`
	RuleIDs []int64 `json:"rule_ids"`
}

type Service struct {
	dbm   *db.Manager
	now   func() time.Time
	mu    sync.Mutex
	roots RootResolver
}

// RootResolver tells cleanup which library folder holds a library row's file.
type RootResolver interface {
	ItemRoot(ctx context.Context, kind string, itemID int64) (library.RootFolder, error)
	RootOrMain(ctx context.Context, id library.RootID) (library.RootFolder, error)
}

// SetRootResolver lets cleanup act on files in every library folder. Without it, only the main
// folder (media_dir) is used.
func (s *Service) SetRootResolver(r RootResolver) {
	s.roots = r
}

// itemFolder returns the folder holding a candidate's file: mainDir with an empty ID for the
// main folder, or the additional folder's path and ID.
func (s *Service) itemFolder(ctx context.Context, it RunItem, mainDir string) (string, library.RootID, error) {
	if s.roots == nil {
		return mainDir, "", nil
	}
	r, err := s.roots.ItemRoot(ctx, it.Kind, it.ItemID)
	if err != nil {
		return "", "", err
	}
	if r.IsMain {
		return mainDir, "", nil
	}
	return r.Path, r.ID, nil
}

// mainFolder is the main library folder: the saved media_dir, or the library's default main folder
// when none was ever saved. A saved folder that is unusable is never replaced by the default.
func (s *Service) mainFolder(ctx context.Context) (string, error) {
	dir, saved := s.savedMediaDir(ctx)
	if saved || s.roots == nil {
		if dir == "" || isFilesystemRoot(dir) {
			return "", ErrMediaDirUnset
		}
		return dir, nil
	}
	r, err := s.roots.RootOrMain(ctx, "")
	if err != nil {
		return "", ErrMediaDirUnset
	}
	def := strings.TrimSpace(r.Path)
	if def == "" || !filepath.IsAbs(def) || isFilesystemRoot(def) {
		return "", ErrMediaDirUnset
	}
	return def, nil
}

// isFilesystemRoot reports whether dir is the top of a filesystem ("/", a drive or a share root).
func isFilesystemRoot(dir string) bool {
	clean := filepath.Clean(dir)
	if clean == "/" || clean == string(os.PathSeparator) {
		return true
	}
	return filepath.IsAbs(clean) && filepath.Dir(clean) == clean
}

// trashFolder returns the folder a recycle bin entry lives in.
func (s *Service) trashFolder(ctx context.Context, rootID string, mainDir string) (string, error) {
	if rootID == "" || s.roots == nil {
		if rootID != "" {
			return "", errors.New("recycle bin entry belongs to an unknown library folder")
		}
		return mainDir, nil
	}
	r, err := s.roots.RootOrMain(ctx, library.RootID(rootID))
	if err != nil {
		return "", err
	}
	if r.IsMain {
		return mainDir, nil
	}
	return r.Path, nil
}

func NewService(dbm *db.Manager) *Service {
	return &Service{dbm: dbm, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Service) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Service) SetPinned(ctx context.Context, titleID int64, pinned bool, by int64) error {
	_, err := s.SetPinnedAt(ctx, titleID, pinned, by)
	return err
}

func (s *Service) SetPinnedAt(ctx context.Context, titleID int64, pinned bool, by int64) (string, error) {
	p := 0
	pat := ""
	pby := int64(0)
	if pinned {
		p = 1
		pat = s.now().UTC().Format(time.RFC3339Nano)
		pby = by
	}
	err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE titles SET pinned = ?, pinned_at = ?, pinned_by = ? WHERE id = ?", p, pat, pby, titleID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	return pat, err
}

func (s *Service) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT id, name, enabled, media_scope, match_profiles_csv, match_resolutions_csv, "+
			"min_days_since_watched, min_days_since_added, require_watched, watched_scope, "+
			"keep_4k, protect_kids, keep_last_copy, max_items_per_run, max_bytes_per_run, grace_days, dry_run, "+
			"last_run_at, created_at, updated_at FROM cleanup_rules ORDER BY id ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) GetRule(ctx context.Context, id int64) (Rule, error) {
	row := s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT id, name, enabled, media_scope, match_profiles_csv, match_resolutions_csv, "+
			"min_days_since_watched, min_days_since_added, require_watched, watched_scope, "+
			"keep_4k, protect_kids, keep_last_copy, max_items_per_run, max_bytes_per_run, grace_days, dry_run, "+
			"last_run_at, created_at, updated_at FROM cleanup_rules WHERE id = ?",
		id,
	)
	return scanRule(row)
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Service) CreateRule(ctx context.Context, in CreateRuleInput) (Rule, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Rule{}, errors.New("rule name is required")
	}
	scope := strings.ToLower(strings.TrimSpace(in.MediaScope))
	if scope == "" {
		scope = "movie"
	}
	if scope != "movie" && scope != "tv" && scope != "both" {
		return Rule{}, errors.New("media_scope must be movie, tv, or both")
	}
	wscope := strings.ToLower(strings.TrimSpace(in.WatchedScope))
	if wscope == "" {
		wscope = "any"
	}
	if wscope != "any" && wscope != "all_adults" {
		return Rule{}, errors.New("watched_scope must be any or all_adults")
	}
	minWatched := in.MinDaysSinceWatched
	if minWatched <= 0 {
		minWatched = 30
	}
	minAdded := in.MinDaysSinceAdded
	if minAdded < 0 {
		minAdded = 0
	}
	maxItems := in.MaxItemsPerRun
	if maxItems <= 0 {
		maxItems = 50
	}
	if maxItems > 1000 {
		maxItems = 1000
	}
	graceDays := in.GraceDays
	if graceDays < 0 {
		graceDays = 0
	}
	if graceDays > 90 {
		graceDays = 90
	}
	// Invariant I2: new rules ALWAYS start in dry_run=true; switching to live requires UpdateRule with confirm_live=true.
	dryRun := true
	now := s.now().UTC().Format(time.RFC3339Nano)
	var id int64
	err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO cleanup_rules (name, enabled, media_scope, match_profiles_csv, match_resolutions_csv, "+
				"min_days_since_watched, min_days_since_added, require_watched, watched_scope, "+
				"keep_4k, protect_kids, keep_last_copy, max_items_per_run, max_bytes_per_run, grace_days, dry_run, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
			name,
			b2i(boolOr(in.Enabled, true)),
			scope,
			strings.TrimSpace(in.MatchProfilesCSV),
			strings.TrimSpace(in.MatchResolutionsCSV),
			minWatched,
			minAdded,
			b2i(boolOr(in.RequireWatched, true)),
			wscope,
			b2i(boolOr(in.Keep4K, true)),
			b2i(boolOr(in.ProtectKids, true)),
			b2i(boolOr(in.KeepLastCopy, true)),
			maxItems,
			in.MaxBytesPerRun,
			graceDays,
			b2i(dryRun),
			now, now,
		).Scan(&id)
	})
	if err != nil {
		return Rule{}, err
	}
	return s.GetRule(ctx, id)
}

func (s *Service) UpdateRule(ctx context.Context, id int64, in UpdateRuleInput) (Rule, error) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	var updated Rule
	err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			"SELECT id, name, enabled, media_scope, match_profiles_csv, match_resolutions_csv, "+
				"min_days_since_watched, min_days_since_added, require_watched, watched_scope, "+
				"keep_4k, protect_kids, keep_last_copy, max_items_per_run, max_bytes_per_run, grace_days, dry_run, "+
				"last_run_at, created_at, updated_at FROM cleanup_rules WHERE id = ?",
			id,
		)
		r, err := scanRule(row)
		if err != nil {
			return err
		}
		wasLive := !r.DryRun
		hadProfiles, hadResolutions := len(csvSet(r.MatchProfilesCSV)) > 0, len(csvSet(r.MatchResolutionsCSV)) > 0
		if in.Name != nil {
			n := strings.TrimSpace(*in.Name)
			if n == "" {
				return errors.New("name cannot be empty")
			}
			r.Name = n
		}
		if in.Enabled != nil {
			r.Enabled = *in.Enabled
		}
		if in.MediaScope != nil {
			sc := strings.ToLower(strings.TrimSpace(*in.MediaScope))
			if sc != "movie" && sc != "tv" && sc != "both" {
				return errors.New("invalid media_scope")
			}
			r.MediaScope = sc
		}
		if in.MatchProfilesCSV != nil {
			r.MatchProfilesCSV = strings.TrimSpace(*in.MatchProfilesCSV)
		}
		if in.MatchResolutionsCSV != nil {
			r.MatchResolutionsCSV = strings.TrimSpace(*in.MatchResolutionsCSV)
		}
		if in.MinDaysSinceWatched != nil && *in.MinDaysSinceWatched >= 1 {
			r.MinDaysSinceWatched = *in.MinDaysSinceWatched
		}
		if in.MinDaysSinceAdded != nil && *in.MinDaysSinceAdded >= 0 {
			r.MinDaysSinceAdded = *in.MinDaysSinceAdded
		}
		if in.RequireWatched != nil {
			r.RequireWatched = *in.RequireWatched
		}
		if in.WatchedScope != nil {
			ws := strings.ToLower(strings.TrimSpace(*in.WatchedScope))
			if ws != "any" && ws != "all_adults" {
				return errors.New("invalid watched_scope")
			}
			r.WatchedScope = ws
		}
		if in.Keep4K != nil {
			r.Keep4K = *in.Keep4K
		}
		if in.ProtectKids != nil {
			r.ProtectKids = *in.ProtectKids
		}
		if in.KeepLastCopy != nil {
			r.KeepLastCopy = *in.KeepLastCopy
		}
		if in.MaxItemsPerRun != nil && *in.MaxItemsPerRun >= 1 && *in.MaxItemsPerRun <= 1000 {
			r.MaxItemsPerRun = *in.MaxItemsPerRun
		}
		if in.MaxBytesPerRun != nil && *in.MaxBytesPerRun >= 0 {
			r.MaxBytesPerRun = *in.MaxBytesPerRun
		}
		if in.GraceDays != nil {
			g := *in.GraceDays
			if g < 0 {
				g = 0
			}
			if g > 90 {
				g = 90
			}
			r.GraceDays = g
		}
		if in.DryRun != nil {
			// Invariant I2: switching dry_run from true -> false requires explicit confirm_live: true
			if r.DryRun && !*in.DryRun && !in.ConfirmLive {
				return fmt.Errorf("%w: switching rule to live deletion requires confirm_live=true", ErrConfirmRequired)
			}
			r.DryRun = *in.DryRun
		}
		// Clearing a filter makes a rule match every profile or resolution; on a live rule that needs the same confirmation as going live.
		if wasLive && !r.DryRun && !in.ConfirmLive &&
			((hadProfiles && strings.TrimSpace(r.MatchProfilesCSV) == "") || (hadResolutions && strings.TrimSpace(r.MatchResolutionsCSV) == "")) {
			return fmt.Errorf("%w: removing a filter from a live rule requires confirm_live=true", ErrConfirmRequired)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE cleanup_rules SET name=?, enabled=?, media_scope=?, match_profiles_csv=?, match_resolutions_csv=?, "+
				"min_days_since_watched=?, min_days_since_added=?, require_watched=?, watched_scope=?, "+
				"keep_4k=?, protect_kids=?, keep_last_copy=?, max_items_per_run=?, max_bytes_per_run=?, grace_days=?, dry_run=?, updated_at=? WHERE id=?",
			r.Name, b2i(r.Enabled), r.MediaScope, r.MatchProfilesCSV, r.MatchResolutionsCSV,
			r.MinDaysSinceWatched, r.MinDaysSinceAdded, b2i(r.RequireWatched), r.WatchedScope,
			b2i(r.Keep4K), b2i(r.ProtectKids), b2i(r.KeepLastCopy), r.MaxItemsPerRun, r.MaxBytesPerRun, r.GraceDays, b2i(r.DryRun), now, id,
		); err != nil {
			return err
		}
		r.UpdatedAt = now
		updated = r
		return nil
	})
	if err != nil {
		return Rule{}, err
	}
	return updated, nil
}

func (s *Service) DeleteRule(ctx context.Context, id int64) error {
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM cleanup_rules WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Service) ListRuns(ctx context.Context, limit int) ([]Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT id, rule_id, rule_name, trigger, mode, state, preview_run_id, candidates, protected, deleted, "+
			"bytes_candidate, bytes_reclaimed, error, requested_by, started_at, finished_at "+
			"FROM cleanup_runs ORDER BY id DESC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.RuleID, &r.RuleName, &r.Trigger, &r.Mode, &r.State, &r.PreviewRunID,
			&r.Candidates, &r.Protected, &r.Deleted, &r.BytesCandidate, &r.BytesReclaimed, &r.Error, &r.RequestedBy, &r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) ListRunItems(ctx context.Context, runID int64, actionFilter string) ([]RunItem, error) {
	q := "SELECT id, run_id, kind, item_id, title_id, title_name, item_label, rel_path, size_bytes, resolution, last_watched_at, action, reason " +
		"FROM cleanup_run_items WHERE run_id = ?"
	args := []any{runID}
	if strings.TrimSpace(actionFilter) != "" {
		q += " AND action = ?"
		args = append(args, strings.TrimSpace(actionFilter))
	}
	q += " ORDER BY id ASC"
	rows, err := s.dbm.ReadMain().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunItem{}
	for rows.Next() {
		var it RunItem
		if err := rows.Scan(&it.ID, &it.RunID, &it.Kind, &it.ItemID, &it.TitleID, &it.TitleName, &it.ItemLabel,
			&it.RelPath, &it.SizeBytes, &it.Resolution, &it.LastWatchedAt, &it.Action, &it.Reason); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// savedMediaDir reads the media_dir setting. saved is false only when no folder was ever stored;
// a stored value that cannot be read counts as saved with an empty dir.
func (s *Service) savedMediaDir(ctx context.Context) (dir string, saved bool) {
	var raw string
	err := s.dbm.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'media_dir'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil || json.Unmarshal([]byte(raw), &dir) != nil {
		return "", true
	}
	dir = strings.TrimSpace(dir)
	return dir, dir != ""
}

// defaultTVProfile is the intent profile TV episodes are hunted with when their series has no
// profile of its own (it matches the hunt service's default), so profile-scoped cleanup rules
// treat TV episodes exactly as they were acquired.
const defaultTVProfile = "any"

type rawCandidate struct {
	kind            string // slot | episode
	itemID          int64
	titleID         int64
	tmdbID          int64
	mediaType       string
	titleName       string
	pinned          bool
	itemLabel       string
	profile         string
	measuredQuality string
	relPath         string
	rootKey         string
	sizeBytes       int64
	addedAt         string
	updatedAt       string // set when a file is imported or replaced; the row itself may be much older
	availableSlots  int
}

// evaluateRule inspects slots and/or episodes against every safety invariant without touching the filesystem.
func (s *Service) evaluateRule(ctx context.Context, rule Rule) ([]RunItem, error) {
	raws, err := s.loadCandidates(ctx, rule.MediaScope)
	if err != nil {
		return nil, err
	}
	kidsTitles, kidsTMDB, err := s.loadKidsAllowsets(ctx)
	if err != nil {
		return nil, fmt.Errorf("load kids allowlist: %w", err)
	}
	adultCount, err := s.countActiveAdults(ctx)
	if err != nil {
		return nil, fmt.Errorf("count active adults: %w", err)
	}

	now := s.now().UTC()
	watchedCutoff := now.AddDate(0, 0, -rule.MinDaysSinceWatched)
	addedCutoff := now.AddDate(0, 0, -rule.MinDaysSinceAdded)
	// A file that arrived in the last day is never removed, whatever the rule says.
	freshCutoff := now.Add(-24 * time.Hour)
	midWatchCutoff := now.AddDate(0, 0, -30)
	pathRefs, err := s.loadAvailablePathRefCounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("load shared path references: %w", err)
	}

	profFilter := csvSet(rule.MatchProfilesCSV)
	resFilter := csvSet(rule.MatchResolutionsCSV)
	// A stored filter that holds no usable entry matches nothing rather than everything.
	if (len(profFilter) == 0 && strings.TrimSpace(rule.MatchProfilesCSV) != "") ||
		(len(resFilter) == 0 && strings.TrimSpace(rule.MatchResolutionsCSV) != "") {
		return []RunItem{}, nil
	}

	items := make([]RunItem, 0, len(raws))
	wouldDeleteCount := 0
	var wouldDeleteBytes int64
	protectedStored := 0
	// Track remaining available copies per movie title so keep_last_copy never deletes the last copy in a batch
	remainingSlots := map[int64]int{}
	for _, rc := range raws {
		if rc.kind == "slot" {
			remainingSlots[rc.titleID] = rc.availableSlots
		}
	}

	for _, rc := range raws {
		resStr := detectResolution(rc)

		// Profile / resolution filter matching: non-matching items simply don't belong to this rule.
		// Applies to movie slots and TV episodes alike (episodes carry their series' effective profile),
		// so a profile-scoped rule never sweeps up episodes from unrelated profiles.
		if len(profFilter) > 0 && !profFilter[strings.ToLower(strings.TrimSpace(rc.profile))] {
			continue
		}
		if len(resFilter) > 0 && !resFilter[strings.ToLower(resStr)] {
			continue
		}

		item := RunItem{
			Kind:       rc.kind,
			ItemID:     rc.itemID,
			TitleID:    rc.titleID,
			TitleName:  rc.titleName,
			ItemLabel:  rc.itemLabel,
			RelPath:    rc.relPath,
			SizeBytes:  rc.sizeBytes,
			Resolution: resStr,
			rootKey:    rc.rootKey,
		}

		// Invariant I3: Pinned titles are ALWAYS protected (non-configurable)
		if rc.pinned {
			item.Action = "protected"
			item.Reason = "pinned"
		} else if rule.Keep4K && is4KSignal(rc, resStr) {
			// Invariant I4: 4K protection
			item.Action = "protected"
			item.Reason = "4k"
		} else if rule.ProtectKids && (kidsTitles[rc.titleID] || (rc.tmdbID > 0 && kidsTMDB[fmt.Sprintf("%s:%d", rc.mediaType, rc.tmdbID)])) {
			// Invariant I6: Kids allowlist protection (both tables)
			item.Action = "protected"
			item.Reason = "kids"
		} else if rule.KeepLastCopy && rc.kind == "slot" && remainingSlots[rc.titleID] <= 1 {
			// Invariant I10: Keep at least one available copy of a movie
			item.Action = "protected"
			item.Reason = "last_copy"
		} else if (rule.MinDaysSinceAdded > 0 && (isAfterTime(rc.addedAt, addedCutoff) || isAfterTime(rc.updatedAt, addedCutoff))) ||
			isAfterTime(rc.addedAt, freshCutoff) || isAfterTime(rc.updatedAt, freshCutoff) {
			item.Action = "protected"
			item.Reason = "recently_added"
		} else {
			// Multi-user watch & mid-watch evaluation
			wState, lastWatched, midUser := s.evaluateWatchStatus(ctx, rc, watchedCutoff, midWatchCutoff, rule.WatchedScope, adultCount)
			item.LastWatchedAt = lastWatched
			if midUser != "" {
				// Mid-watch guard is ALWAYS active even if require_watched=false!
				item.Action = "protected"
				item.Reason = "mid_watch:" + midUser
			} else if rule.RequireWatched && wState != "eligible" {
				item.Action = "protected"
				item.Reason = wState // unwatched | recently_watched | waiting_other_adults
			} else {
				// Check per-run item & byte caps (Invariant I11)
				if wouldDeleteCount >= rule.MaxItemsPerRun || (rule.MaxBytesPerRun > 0 && wouldDeleteBytes+rc.sizeBytes > rule.MaxBytesPerRun) {
					item.Action = "protected"
					item.Reason = "cap"
				} else {
					item.Action = "would_delete"
					wouldDeleteCount++
					wouldDeleteBytes += rc.sizeBytes
					if rc.kind == "slot" {
						remainingSlots[rc.titleID]--
					}
				}
			}
		}

		if item.Action == "protected" {
			if protectedStored >= 500 {
				continue
			}
			protectedStored++
		}
		items = append(items, item)
	}

	// Multi-episode / shared-file guard: never mark a file would_delete if another available
	// slot or episode referencing the same file_path is protected or outside this rule.
	wouldDeleteByPath := map[string]int{}
	for _, it := range items {
		if it.Action == "would_delete" && it.RelPath != "" {
			wouldDeleteByPath[fileKey(it.rootKey, it.RelPath)]++
		}
	}
	for i := range items {
		if items[i].Action != "would_delete" || items[i].RelPath == "" {
			continue
		}
		if k := fileKey(items[i].rootKey, items[i].RelPath); pathRefs[k] > wouldDeleteByPath[k] {
			items[i].Action = "protected"
			items[i].Reason = "shared_file"
		}
	}
	return items, nil
}

// Preview evaluates a rule without deleting anything and records a preview run in SQLite.
// Preview has zero filesystem-removal calls by construction (Invariant I1).
func (s *Service) Preview(ctx context.Context, ruleID int64, trigger string, requestedBy int64) (Run, []RunItem, error) {
	if !s.mu.TryLock() {
		return Run{}, nil, ErrAlreadyRunning
	}
	defer s.mu.Unlock()
	return s.previewLocked(ctx, ruleID, trigger, requestedBy)
}

func (s *Service) previewLocked(ctx context.Context, ruleID int64, trigger string, requestedBy int64) (Run, []RunItem, error) {
	rule, err := s.GetRule(ctx, ruleID)
	if err != nil {
		return Run{}, nil, err
	}
	if trigger != "schedule" {
		trigger = "manual"
	}
	if trigger == "schedule" && !rule.Enabled {
		return Run{}, nil, errors.New("scheduled cleanup skipped: rule is disabled")
	}
	started := s.now().UTC().Format(time.RFC3339Nano)
	run := Run{
		RuleID:      rule.ID,
		RuleName:    rule.Name,
		Trigger:     trigger,
		Mode:        "preview",
		State:       "ok",
		RequestedBy: requestedBy,
		StartedAt:   started,
	}

	if _, err := s.mainFolder(ctx); err != nil {
		run.State = "failed"
		run.Error = err.Error()
		run.FinishedAt = s.now().UTC().Format(time.RFC3339Nano)
		_ = s.persistRun(ctx, &run, nil)
		return run, nil, err
	}

	items, err := s.evaluateRule(ctx, rule)
	if err != nil {
		run.State = "failed"
		run.Error = err.Error()
		run.FinishedAt = s.now().UTC().Format(time.RFC3339Nano)
		_ = s.persistRun(ctx, &run, nil)
		return run, nil, err
	}

	seenCandPaths := map[string]bool{}
	for _, it := range items {
		if it.Action == "would_delete" {
			run.Candidates++
			if it.RelPath == "" || !seenCandPaths[it.RelPath] {
				run.BytesCandidate += it.SizeBytes
				if it.RelPath != "" {
					seenCandPaths[it.RelPath] = true
				}
			}
		} else if it.Action == "protected" {
			run.Protected++
		}
	}
	run.FinishedAt = s.now().UTC().Format(time.RFC3339Nano)
	if err := s.persistRun(ctx, &run, items); err != nil {
		return run, nil, err
	}
	_ = s.dropStaleNotices(ctx, rule.ID, items)
	if !rule.DryRun && rule.GraceDays > 0 {
		_ = s.stageLeavingSoon(ctx, rule, items)
	}
	return run, items, nil
}

// Apply deletes ONLY items marked would_delete in a recent (<60m) preview for the same LIVE rule,
// re-checking every eligibility invariant and symlink-safe path gate right before each os.Remove.
func (s *Service) Apply(ctx context.Context, ruleID, previewRunID int64, trigger string, requestedBy int64) (Run, error) {
	if !s.mu.TryLock() {
		return Run{}, ErrAlreadyRunning
	}
	defer s.mu.Unlock()
	return s.applyLocked(ctx, ruleID, previewRunID, trigger, requestedBy)
}

func (s *Service) applyLocked(ctx context.Context, ruleID, previewRunID int64, trigger string, requestedBy int64) (Run, error) {
	rule, err := s.GetRule(ctx, ruleID)
	if err != nil {
		return Run{}, err
	}
	// Invariant I1: Dry-run rule can NEVER delete files.
	if rule.DryRun {
		return Run{}, ErrDryRun
	}
	if trigger != "schedule" {
		trigger = "manual"
	}
	if trigger == "schedule" && !rule.Enabled {
		return Run{}, errors.New("scheduled cleanup skipped: rule is disabled")
	}

	// Invariant I9: Verify preview belongs to this rule and is <60 minutes old
	var pRuleID int64
	var pMode, pFinished string
	err = s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT rule_id, mode, finished_at FROM cleanup_runs WHERE id = ?",
		previewRunID,
	).Scan(&pRuleID, &pMode, &pFinished)
	if err != nil || pRuleID != rule.ID || pMode != "preview" {
		return Run{}, ErrInvalidPreview
	}
	if ft, perr := time.Parse(time.RFC3339Nano, pFinished); perr != nil {
		return Run{}, ErrInvalidPreview
	} else if elapsed := s.now().UTC().Sub(ft); elapsed > 60*time.Minute || elapsed < -2*time.Minute {
		return Run{}, ErrInvalidPreview
	}

	mediaDir, err := s.mainFolder(ctx)
	if err != nil {
		return Run{}, err
	}

	folderOnline := map[string]bool{}
	folderReady := func(dir string) bool {
		if v, ok := folderOnline[dir]; ok {
			return v
		}
		dents, rerr := os.ReadDir(dir)
		v := rerr == nil && len(dents) > 0
		folderOnline[dir] = v
		return v
	}

	var copyFolders map[string]auditRoot
	if rule.KeepLastCopy {
		if copyFolders, err = s.onlineFolders(ctx, mediaDir, folderReady); err != nil {
			return Run{}, fmt.Errorf("load library folders: %w", err)
		}
	}

	// Snapshot would_delete keys from the verified preview
	prevItems, err := s.ListRunItems(ctx, previewRunID, "would_delete")
	if err != nil {
		return Run{}, err
	}
	previewAllowed := map[string]bool{}
	for _, pi := range prevItems {
		previewAllowed[fmt.Sprintf("%s:%d:%s", pi.Kind, pi.ItemID, pi.RelPath)] = true
	}

	// Guard against unmounted NAS shares: if media_dir has zero entries while we have delete candidates,
	// refuse Apply so we never mass-prune a temporarily offline drive out of the library database.
	if len(previewAllowed) > 0 {
		if dents, rerr := os.ReadDir(mediaDir); rerr != nil || len(dents) == 0 {
			return Run{}, ErrMediaDirUnmounted
		}
	}

	// Re-evaluate live DB state right before deleting (Invariant I9)
	freshItems, err := s.evaluateRule(ctx, rule)
	if err != nil {
		return Run{}, err
	}
	pathRefs, err := s.loadAvailablePathRefCounts(ctx)
	if err != nil {
		return Run{}, fmt.Errorf("load shared path references: %w", err)
	}

	caseTwins := caseTwinIndex(pathRefs)

	// Pre-count how many preview-approved, unpinned would_delete items share each rel_path so
	// we never unlink a multi-episode file while any sibling reference remains active/protected.
	queryTitlePinned := func(titleID int64) bool {
		var pinned int
		err := s.dbm.ReadMain().QueryRowContext(ctx, "SELECT pinned FROM titles WHERE id = ?", titleID).Scan(&pinned)
		return err != nil || pinned != 0
	}
	pinnedCache := map[int64]bool{}
	isTitlePinned := func(titleID int64) bool {
		if v, ok := pinnedCache[titleID]; ok {
			return v
		}
		res := queryTitlePinned(titleID)
		pinnedCache[titleID] = res
		return res
	}
	batchDeleteByPath := map[string]int{}
	batchItemsByPath := map[string][]RunItem{}
	for _, it := range freshItems {
		key := fmt.Sprintf("%s:%d:%s", it.Kind, it.ItemID, it.RelPath)
		if !previewAllowed[key] || it.Action != "would_delete" || isTitlePinned(it.TitleID) {
			continue
		}
		if it.RelPath != "" {
			fk := fileKey(it.rootKey, it.RelPath)
			batchDeleteByPath[fk]++
			batchItemsByPath[fk] = append(batchItemsByPath[fk], it)
		}
	}
	dropFromBatch := func(it RunItem) {
		if it.RelPath == "" {
			return
		}
		fk := fileKey(it.rootKey, it.RelPath)
		if batchDeleteByPath[fk] > 0 {
			batchDeleteByPath[fk]--
		}
	}

	started := s.now().UTC().Format(time.RFC3339Nano)
	run := Run{
		RuleID:       rule.ID,
		RuleName:     rule.Name,
		Trigger:      trigger,
		Mode:         "apply",
		State:        "ok",
		PreviewRunID: previewRunID,
		RequestedBy:  requestedBy,
		StartedAt:    started,
	}

	var results []RunItem
	hasErrors := false
	deletedPaths := map[string]bool{}

	for _, it := range freshItems {
		key := fmt.Sprintf("%s:%d:%s", it.Kind, it.ItemID, it.RelPath)
		if !previewAllowed[key] {
			continue
		}
		if it.Action != "would_delete" {
			// Eligibility changed since preview (e.g., pinned or mid-watch started)
			run.Protected++
			results = append(results, it)
			continue
		}

		// Double-check live pinned flag directly from SQLite right before unlink (Invariant I3)
		// so a title pinned while a long Apply is running is never trashed.
		if queryTitlePinned(it.TitleID) {
			dropFromBatch(it)
			it.Action = "protected"
			it.Reason = "pinned"
			run.Protected++
			results = append(results, it)
			continue
		}

		// Shared-file guard: refuse to unlink if any other available slot/episode still references this file
		if k := fileKey(it.rootKey, it.RelPath); pathRefs[k] > batchDeleteByPath[k] {
			dropFromBatch(it)
			it.Action = "protected"
			it.Reason = "shared_file"
			run.Protected++
			results = append(results, it)
			continue
		}

		// Leaving Soon grace-period gate: when grace_days > 0, stage candidates first and only delete once grace expires.
		// A file this run already moved needs no second check for the other items recorded on it.
		if rule.GraceDays > 0 && !deletedPaths[fileKey(it.rootKey, it.RelPath)] {
			ready, holdReason := s.checkLeavingSoonGate(ctx, rule, it)
			if !ready {
				dropFromBatch(it)
				it.Action = "protected"
				it.Reason = holdReason
				run.Protected++
				results = append(results, it)
				continue
			}
		}

		run.Candidates++
		if !deletedPaths[fileKey(it.rootKey, it.RelPath)] {
			run.BytesCandidate += it.SizeBytes
		}

		// If an earlier item in this same Apply run already unlinked this shared multi-episode file,
		// just mark this sibling row pruned cleanly without double-counting reclaimed bytes.
		if deletedPaths[fileKey(it.rootKey, it.RelPath)] {
			if err := s.markPruned(ctx, it.Kind, it.ItemID, it.RelPath); err != nil {
				it.Action = "error"
				it.Reason = "shared file deleted on disk, db update failed: " + err.Error()
				hasErrors = true
			} else {
				it.Action = "deleted"
				it.Reason = ""
				run.Deleted++
			}
			results = append(results, it)
			continue
		}

		itemDir, itemRoot, ferr := s.itemFolder(ctx, it, mediaDir)
		if ferr != nil {
			it.Action = "refused"
			it.Reason = "library folder unknown"
			results = append(results, it)
			continue
		}
		if itemRoot != "" && !folderReady(itemDir) {
			it.Action = "refused"
			it.Reason = "library folder appears empty or unmounted"
			results = append(results, it)
			continue
		}

		// Invariant I7 + I13: Symlink-safe regular video file gate
		target, fi, missing, refuseReason := ResolveForDelete(itemDir, it.RelPath)
		if refuseReason != "" {
			it.Action = "refused"
			it.Reason = refuseReason
			results = append(results, it)
			continue
		}

		if missing {
			// File already gone on disk: mark pruned in DB cleanly (Invariant I8)
			if err := s.markPruned(ctx, it.Kind, it.ItemID, it.RelPath); err != nil {
				it.Action = "error"
				it.Reason = err.Error()
				hasErrors = true
			} else {
				it.Action = "already_missing"
				it.Reason = "file already absent; marked pruned"
			}
			results = append(results, it)
			continue
		}

		if k := fileKey(it.rootKey, it.RelPath); keptUnderAnotherCase(itemDir, fi, k, caseTwins[strings.ToLower(k)], pathRefs, batchDeleteByPath) {
			it.Action = "protected"
			it.Reason = "shared_file"
			run.Protected++
			results = append(results, it)
			continue
		}

		// Re-check live rule state, pin/keep status, and live item state right before moving so
		// switching/disabling/deleting the rule, clicking Pin/Keep, or landing an upgrade during a
		// long Apply never trashes a protected file.
		if liveRule, rerr := s.GetRule(ctx, rule.ID); rerr != nil || liveRule.DryRun || ((trigger == "schedule" || rule.Enabled) && !liveRule.Enabled) {
			dropFromBatch(it)
			it.Action = "refused"
			switch {
			case rerr != nil:
				it.Reason = "rule deleted or unreadable during apply"
			case liveRule.DryRun:
				it.Reason = "rule switched to dry-run during apply"
			default:
				it.Reason = "rule disabled during apply"
			}
			results = append(results, it)
			continue
		}
		if queryTitlePinned(it.TitleID) {
			dropFromBatch(it)
			it.Action = "protected"
			it.Reason = "pinned"
			run.Protected++
			results = append(results, it)
			continue
		}
		if rule.GraceDays > 0 {
			if ok, why := s.checkLeavingSoonGate(ctx, rule, it); !ok {
				dropFromBatch(it)
				it.Action = "protected"
				it.Reason = why
				run.Protected++
				results = append(results, it)
				continue
			}
		}
		if reason := s.verifyItemSafeToPruneNow(ctx, it); reason != "" {
			dropFromBatch(it)
			it.Action = "refused"
			it.Reason = reason
			results = append(results, it)
			continue
		}
		// If other rows in this same Apply batch share this file (e.g. multi-episode S01E01-E02),
		// verify every co-referencing row is still unpinned and safe to prune before moving the file.
		if fk := fileKey(it.rootKey, it.RelPath); len(batchItemsByPath[fk]) > 1 {
			siblingUnsafe := false
			for _, sib := range batchItemsByPath[fk] {
				if sib.Kind == it.Kind && sib.ItemID == it.ItemID {
					continue
				}
				if queryTitlePinned(sib.TitleID) || s.verifyItemSafeToPruneNow(ctx, sib) != "" {
					siblingUnsafe = true
					break
				}
			}
			if siblingUnsafe {
				dropFromBatch(it)
				it.Action = "protected"
				it.Reason = "shared_file"
				run.Protected++
				results = append(results, it)
				continue
			}
		}

		// The rule counts library entries; the copy that stays must also be on disk right now.
		if rule.KeepLastCopy && it.Kind == "slot" {
			ref := dbFileRef{kind: it.Kind, itemID: it.ItemID, titleID: it.TitleID}
			if other, cerr := s.hasOtherPhysicalCopy(ctx, ref, fi, copyFolders); cerr != nil || !other {
				dropFromBatch(it)
				it.Action = "protected"
				it.Reason = "last_copy"
				run.Protected++
				results = append(results, it)
				continue
			}
		}

		reclaimed := reclaimedBytesForStat(fi)
		if err := s.moveToTrash(ctx, itemDir, itemRoot, target, fi, it, rule.ID, fi.Size()); err != nil {
			dropFromBatch(it)
			it.Action = "error"
			it.Reason = err.Error()
			hasErrors = true
			results = append(results, it)
			continue
		}
		deletedPaths[fileKey(it.rootKey, it.RelPath)] = true
		// Detach DB recording from caller context cancellation so a file already moved into
		// .vibarr-trash never stays marked 'available' if a timeout fires right after os.Rename.
		wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		markErr := s.markPruned(wctx, it.Kind, it.ItemID, it.RelPath)
		if markErr != nil {
			wcancel()
			it.Action = "error"
			it.Reason = "moved to recycle bin, db update failed: " + markErr.Error()
			hasErrors = true
		} else {
			if rule.GraceDays > 0 {
				s.markLeavingSoonDeleted(wctx, rule.ID, it.RelPath)
			}
			wcancel()
			it.Action = "deleted"
			it.Reason = ""
			run.Deleted++
			run.BytesReclaimed += reclaimed
		}
		results = append(results, it)
	}

	if hasErrors {
		run.State = "partial"
	}
	run.FinishedAt = s.now().UTC().Format(time.RFC3339Nano)
	pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer pcancel()
	_ = s.persistRun(pctx, &run, results)
	_ = s.dbm.WriteMain(pctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(pctx, "UPDATE cleanup_rules SET last_run_at = ? WHERE id = ?", run.FinishedAt, rule.ID)
		return err
	})
	return run, nil
}

// RunScheduled executes enabled cleanup rules via the scheduler.
// Deletes occur ONLY when BOTH payload.DryRun == false AND rule.DryRun == false.
func (s *Service) RunScheduled(ctx context.Context, payload SchedPayload) (string, error) {
	if !s.mu.TryLock() {
		return "", ErrAlreadyRunning
	}
	defer s.mu.Unlock()

	rules, err := s.ListRules(ctx)
	if err != nil {
		return "", err
	}
	filter := map[int64]bool{}
	for _, id := range payload.RuleIDs {
		filter[id] = true
	}

	ran := 0
	anyLive := false
	totalCandidates := 0
	totalDeleted := 0
	var totalReclaimed int64
	// One rule failing must not hold back the other rules, the recycle bin or the storage history.
	var failed []error
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if len(filter) > 0 && !filter[r.ID] {
			continue
		}
		live := !payload.DryRun && !r.DryRun
		anyLive = anyLive || live
		prev, _, err := s.previewLocked(ctx, r.ID, "schedule", 0)
		if err != nil {
			failed = append(failed, fmt.Errorf("rule %q: %w", r.Name, err))
			continue
		}
		ran++
		totalCandidates += prev.Candidates
		if live && prev.Candidates > 0 {
			app, err := s.applyLocked(ctx, r.ID, prev.ID, "schedule", 0)
			if err != nil {
				failed = append(failed, fmt.Errorf("rule %q: %w", r.Name, err))
				continue
			}
			totalDeleted += app.Deleted
			totalReclaimed += app.BytesReclaimed
		}
	}
	// Files a rule pruned are purged only while at least one enabled rule is live, so pausing every
	// rule into dry-run also pauses their permanent removal. Files of titles the owner removed are
	// purged once their restore window ends either way.
	expired := purgeRemovedTitles
	if anyLive {
		expired = purgeAutomatic
	}
	_, _, _ = s.purgeExpiredTrashLocked(ctx, expired)
	_, _ = s.RecordStorageSnapshot(ctx)

	if len(failed) > 0 {
		return "", errors.Join(failed...)
	}
	if ran == 0 {
		return "no enabled cleanup rules", nil
	}
	return fmt.Sprintf("%d rule(s): %d candidate(s), %d deleted (%.2f GB reclaimed)", ran, totalCandidates, totalDeleted, float64(totalReclaimed)/(1024*1024*1024)), nil
}

// ResolveForDelete is the single symlink-safe gate before os.Remove.
// Refuses symlinks (file or parent dir), non-regular files (dirs, FIFOs), non-video extensions, and escapes.
func ResolveForDelete(mediaDir, rel string) (target string, fi os.FileInfo, missing bool, refuseReason string) {
	root := strings.TrimSpace(mediaDir)
	if root == "" || isFilesystemRoot(root) {
		return "", nil, false, "media_dir unset"
	}
	if strings.TrimSpace(rel) == "" || strings.ContainsRune(rel, '\x00') {
		return "", nil, false, "invalid rel_path"
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", nil, false, "absolute path refused"
	}
	slash := filepath.ToSlash(rel)
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", nil, false, "traversal refused"
		}
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", nil, false, "invalid media_dir"
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", nil, false, "media_dir unreachable"
	}

	cleanRel := filepath.Clean(filepath.FromSlash(slash))
	lexical := filepath.Join(realRoot, cleanRel)
	if lexical == realRoot || !player.IsContained(realRoot, lexical) {
		return "", nil, false, "escapes media_dir"
	}

	// Walk every ancestor between realRoot and lexical via Lstat to catch symlinked parent dirs BEFORE file check
	cur := realRoot
	for _, seg := range strings.Split(filepath.ToSlash(cleanRel), "/") {
		cur = filepath.Join(cur, seg)
		lfi, lerr := os.Lstat(cur)
		if errors.Is(lerr, fs.ErrNotExist) {
			if folderOffline(realRoot, cur, lexical) {
				return "", nil, false, "folder_missing"
			}
			return lexical, nil, true, ""
		}
		if lerr != nil {
			return "", nil, false, "lstat error"
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			return "", nil, false, "symlink"
		}
	}

	lfi, err := os.Lstat(lexical)
	if errors.Is(err, fs.ErrNotExist) {
		return lexical, nil, true, ""
	}
	if err != nil {
		return "", nil, false, "lstat error"
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return "", nil, false, "symlink"
	}
	if !lfi.Mode().IsRegular() {
		return "", nil, false, "not_regular"
	}
	resolved, err := player.SafeResolve(realRoot, slash)
	if err != nil || resolved != lexical {
		return "", nil, false, "symlink"
	}
	if !player.IsVideoExt(filepath.Ext(lexical)) {
		return "", nil, false, "not_video"
	}
	return lexical, lfi, false, ""
}

// keptUnderAnotherCase reports whether the file fi is also recorded, in the same library folder, under
// a path that differs only in letter case and that this run is not removing. On filesystems that
// ignore case both paths are one file.
func keptUnderAnotherCase(dir string, fi os.FileInfo, key string, twins []string, refs, removing map[string]int) bool {
	realRoot := ""
	for _, other := range twins {
		if other == key || refs[other] <= removing[other] {
			continue
		}
		if realRoot == "" {
			r, err := resolveRealMediaRoot(dir)
			if err != nil {
				return true
			}
			realRoot = r
		}
		_, rel, ok := strings.Cut(other, "\x00")
		if !ok {
			continue
		}
		if st, serr := os.Stat(filepath.Join(realRoot, filepath.FromSlash(rel))); serr == nil && os.SameFile(fi, st) {
			return true
		}
	}
	return false
}

// caseTwinIndex groups recorded files by their lower-cased key.
func caseTwinIndex(refs map[string]int) map[string][]string {
	out := make(map[string][]string, len(refs))
	for k := range refs {
		f := strings.ToLower(k)
		out[f] = append(out[f], k)
	}
	return out
}

// folderOffline reports whether the nearest folder that still exists above the missing path is media_dir
// itself or is empty, as happens when a separately mounted share is offline; files there must not be counted
// as already deleted. A file kept straight in media_dir is not covered.
func folderOffline(realRoot, missing, lexical string) bool {
	nearest := filepath.Dir(missing)
	if nearest == realRoot {
		return missing != lexical
	}
	dents, err := os.ReadDir(nearest)
	return err != nil || len(dents) == 0
}

func (s *Service) verifyItemSafeToPruneNow(ctx context.Context, it RunItem) string {
	var status, filePath, updatedAt string
	var err error
	if it.Kind == "slot" {
		err = s.dbm.ReadMain().QueryRowContext(ctx,
			"SELECT status, COALESCE(file_path, ''), COALESCE(updated_at, '') FROM slots WHERE id = ?",
			it.ItemID,
		).Scan(&status, &filePath, &updatedAt)
	} else {
		err = s.dbm.ReadMain().QueryRowContext(ctx,
			"SELECT status, COALESCE(file_path, ''), COALESCE(updated_at, '') FROM episodes WHERE id = ?",
			it.ItemID,
		).Scan(&status, &filePath, &updatedAt)
	}
	if err != nil {
		return "item changed or removed during apply"
	}
	if status != "available" || filePath != it.RelPath {
		return "item path or status changed during apply"
	}
	if isAfterTime(updatedAt, s.now().UTC().Add(-24*time.Hour)) {
		return "recently updated during apply (24h import guard)"
	}
	return ""
}

func (s *Service) markPruned(ctx context.Context, kind string, itemID int64, relPath string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if kind == "slot" {
			res, err = tx.ExecContext(ctx,
				"UPDATE slots SET status = 'pruned', file_path = '', file_size_bytes = 0, root_id = NULL, updated_at = ? WHERE id = ? AND file_path = ?",
				now, itemID, relPath,
			)
		} else {
			res, err = tx.ExecContext(ctx,
				"UPDATE episodes SET status = 'pruned', file_path = '', file_size_bytes = 0, root_id = NULL, updated_at = ? WHERE id = ? AND file_path = ?",
				now, itemID, relPath,
			)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errors.New("item path changed before prune could be recorded")
		}
		return nil
	})
}

func (s *Service) persistRun(ctx context.Context, run *Run, items []RunItem) error {
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO cleanup_runs (rule_id, rule_name, trigger, mode, state, preview_run_id, candidates, protected, deleted, bytes_candidate, bytes_reclaimed, error, requested_by, started_at, finished_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
			run.RuleID, run.RuleName, run.Trigger, run.Mode, run.State, run.PreviewRunID,
			run.Candidates, run.Protected, run.Deleted, run.BytesCandidate, run.BytesReclaimed,
			run.Error, run.RequestedBy, run.StartedAt, run.FinishedAt,
		).Scan(&run.ID); err != nil {
			return err
		}
		for i := range items {
			items[i].RunID = run.ID
			_ = tx.QueryRowContext(ctx,
				"INSERT INTO cleanup_run_items (run_id, kind, item_id, title_id, title_name, item_label, rel_path, size_bytes, resolution, last_watched_at, action, reason) "+
					"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
				run.ID, items[i].Kind, items[i].ItemID, items[i].TitleID, items[i].TitleName, items[i].ItemLabel,
				items[i].RelPath, items[i].SizeBytes, items[i].Resolution, items[i].LastWatchedAt, items[i].Action, items[i].Reason,
			).Scan(&items[i].ID)
		}
		return nil
	})
}

func (s *Service) loadCandidates(ctx context.Context, scope string) ([]rawCandidate, error) {
	var out []rawCandidate
	if scope == "movie" || scope == "both" {
		rows, err := s.dbm.ReadMain().QueryContext(ctx,
			"SELECT sl.id, t.id, COALESCE(t.tmdb_id, 0), t.media_type, t.title, t.pinned, sl.label, sl.profile, sl.measured_quality, sl.file_path, sl.file_size_bytes, sl.created_at, sl.updated_at, "+
				"CASE WHEN "+library.OnMainRootSQL("sl")+" THEN '' ELSE "+library.EffectiveRootSQL("sl")+" END, "+
				"(SELECT COUNT(*) FROM slots s2 WHERE s2.title_id = t.id AND s2.status = 'available' AND s2.file_path != '') "+
				"FROM slots sl INNER JOIN titles t ON t.id = sl.title_id "+
				"WHERE t.media_type = 'movie' AND sl.status = 'available' AND sl.file_path != '' ORDER BY sl.id ASC",
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rc rawCandidate
			var pin int
			rc.kind = "slot"
			if err := rows.Scan(&rc.itemID, &rc.titleID, &rc.tmdbID, &rc.mediaType, &rc.titleName, &pin, &rc.itemLabel, &rc.profile, &rc.measuredQuality, &rc.relPath, &rc.sizeBytes, &rc.addedAt, &rc.updatedAt, &rc.rootKey, &rc.availableSlots); err != nil {
				rows.Close()
				return nil, err
			}
			rc.pinned = pin != 0
			out = append(out, rc)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if scope == "tv" || scope == "both" {
		rows, err := s.dbm.ReadMain().QueryContext(ctx,
			"SELECT ep.id, t.id, COALESCE(t.tmdb_id, 0), t.media_type, t.title, t.pinned, ep.season_number, ep.episode_number, COALESCE(ep.measured_quality, ''), ep.file_path, ep.file_size_bytes, ep.created_at, ep.updated_at, "+
				"CASE WHEN "+library.OnMainRootSQL("ep")+" THEN '' ELSE "+library.EffectiveRootSQL("ep")+" END, "+
				"COALESCE(NULLIF(NULLIF(t.profile, ''), 'any'), (SELECT s2.profile FROM slots s2 WHERE s2.title_id = t.id AND s2.profile != '' ORDER BY s2.id ASC LIMIT 1), NULLIF(t.profile, ''), ?) "+
				"FROM episodes ep INNER JOIN titles t ON t.id = ep.title_id "+
				"WHERE t.media_type = 'tv' AND ep.status = 'available' AND ep.file_path != '' ORDER BY ep.id ASC",
			defaultTVProfile,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rc rawCandidate
			var pin, sn, en int
			rc.kind = "episode"
			if err := rows.Scan(&rc.itemID, &rc.titleID, &rc.tmdbID, &rc.mediaType, &rc.titleName, &pin, &sn, &en, &rc.measuredQuality, &rc.relPath, &rc.sizeBytes, &rc.addedAt, &rc.updatedAt, &rc.rootKey, &rc.profile); err != nil {
				rows.Close()
				return nil, err
			}
			rc.pinned = pin != 0
			rc.itemLabel = fmt.Sprintf("S%02dE%02d", sn, en)
			out = append(out, rc)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// loadAvailablePathRefCounts counts how many available slots and episodes reference each rel_path,
// failing closed on any DB read error so cleanup can never unlink a shared multi-episode file.
func (s *Service) loadAvailablePathRefCounts(ctx context.Context) (map[string]int, error) {
	return s.pathRefCountsExcept(ctx, 0)
}

// pathRefCountsExcept counts, per file, the available library rows of every title but exceptTitle.
func (s *Service) pathRefCountsExcept(ctx context.Context, exceptTitle int64) (map[string]int, error) {
	counts := map[string]int{}
	for _, q := range []string{
		"SELECT CASE WHEN " + library.OnMainRootSQL("x") + " THEN '' ELSE " + library.EffectiveRootSQL("x") + " END AS r, x.file_path, COUNT(*) FROM slots x WHERE x.status = 'available' AND x.file_path != '' AND x.title_id != ? GROUP BY r, x.file_path",
		"SELECT CASE WHEN " + library.OnMainRootSQL("x") + " THEN '' ELSE " + library.EffectiveRootSQL("x") + " END AS r, x.file_path, COUNT(*) FROM episodes x WHERE x.status = 'available' AND x.file_path != '' AND x.title_id != ? GROUP BY r, x.file_path",
	} {
		rows, err := s.dbm.ReadMain().QueryContext(ctx, q, exceptTitle)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var root, fp string
			var n int
			if err := rows.Scan(&root, &fp, &n); err != nil {
				rows.Close()
				return nil, err
			}
			if fp != "" {
				counts[fileKey(root, fp)] += n
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return counts, nil
}

// loadKidsAllowsets loads all Kid-Protected title IDs and TMDB keys, failing closed on any DB read error
// so cleanup can never mark a kid-protected title eligible for deletion.
func (s *Service) loadKidsAllowsets(ctx context.Context) (map[int64]bool, map[string]bool, error) {
	byTitle := map[int64]bool{}
	byTMDB := map[string]bool{}
	rows1, err := s.dbm.ReadMain().QueryContext(ctx, "SELECT DISTINCT title_id FROM kids_title_allowlist")
	if err != nil {
		return nil, nil, err
	}
	for rows1.Next() {
		var tid int64
		if err := rows1.Scan(&tid); err != nil {
			rows1.Close()
			return nil, nil, err
		}
		byTitle[tid] = true
	}
	if err := rows1.Err(); err != nil {
		rows1.Close()
		return nil, nil, err
	}
	rows1.Close()

	rows2, err := s.dbm.ReadMain().QueryContext(ctx, "SELECT DISTINCT media_type, tmdb_id FROM kids_allowlist")
	if err != nil {
		return nil, nil, err
	}
	for rows2.Next() {
		var mt string
		var tid int64
		if err := rows2.Scan(&mt, &tid); err != nil {
			rows2.Close()
			return nil, nil, err
		}
		byTMDB[fmt.Sprintf("%s:%d", mt, tid)] = true
	}
	if err := rows2.Err(); err != nil {
		rows2.Close()
		return nil, nil, err
	}
	rows2.Close()
	return byTitle, byTMDB, nil
}

func (s *Service) countActiveAdults(ctx context.Context) (int, error) {
	var n int
	if err := s.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE disabled = 0 AND role IN ('owner','member')").Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func parseCleanupTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func isAfterTime(raw string, cutoff time.Time) bool {
	t, ok := parseCleanupTime(raw)
	return ok && t.After(cutoff)
}

func (s *Service) evaluateWatchStatus(ctx context.Context, rc rawCandidate, watchedCutoff, midWatchCutoff time.Time, watchedScope string, adultCount int) (state, lastWatched, midWatchUser string) {
	// Query all watch_progress rows matching this movie (any slot) or episode
	var q string
	var args []any
	if rc.kind == "slot" {
		q = "SELECT wp.user_id, COALESCE(u.username, ''), COALESCE(u.role, ''), COALESCE(u.disabled, 1), wp.completed, wp.position_s, wp.updated_at " +
			"FROM watch_progress wp LEFT JOIN users u ON u.id = wp.user_id " +
			"WHERE wp.title_id = ? OR wp.rel_path IN (SELECT file_path FROM slots WHERE title_id = ? AND file_path != '')"
		args = []any{rc.titleID, rc.titleID}
	} else {
		q = "SELECT wp.user_id, COALESCE(u.username, ''), COALESCE(u.role, ''), COALESCE(u.disabled, 1), wp.completed, wp.position_s, wp.updated_at " +
			"FROM watch_progress wp LEFT JOIN users u ON u.id = wp.user_id " +
			"WHERE wp.episode_id = ? OR wp.rel_path = ?"
		args = []any{rc.itemID, rc.relPath}
	}

	rows, err := s.dbm.ReadMain().QueryContext(ctx, q, args...)
	if err != nil {
		// Fail safe on DB read error: protect the item as mid-watch so we never delete an active watch.
		return "mid_watch", "", "watch_check_error"
	}
	defer rows.Close()

	completedAdults := map[int64]bool{}
	anyCompleted := false
	recentCompleted := false
	var lastWatchedTime time.Time

	for rows.Next() {
		var uid int64
		var uname, urole string
		var uDisabled, comp int
		var pos float64
		var upd string
		if err := rows.Scan(&uid, &uname, &urole, &uDisabled, &comp, &pos, &upd); err != nil {
			// Fail safe on scan error: protect as mid-watch so we never delete an active watch.
			return "mid_watch", "", "watch_check_error"
		}
		updTime, updOK := parseCleanupTime(upd)
		// Mid-watch guard: any user actively mid-watch (pos >= 30s, not completed, within last 30 days)
		if comp == 0 && pos >= 30 && updOK && updTime.After(midWatchCutoff) {
			if uname == "" {
				uname = fmt.Sprintf("user#%d", uid)
			}
			midWatchUser = uname
		}
		if comp == 1 {
			anyCompleted = true
			if updOK {
				if lastWatchedTime.IsZero() || updTime.After(lastWatchedTime) {
					lastWatchedTime = updTime
					lastWatched = upd
				}
				if updTime.After(watchedCutoff) {
					recentCompleted = true
				}
			} else {
				// Fail safe: a completed watch row without a readable timestamp stays protected as recently watched.
				recentCompleted = true
			}
			if uDisabled == 0 && (urole == "owner" || urole == "member") {
				completedAdults[uid] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		// Fail safe on cursor iteration error: protect as mid-watch.
		return "mid_watch", "", "watch_check_error"
	}

	if midWatchUser != "" {
		return "mid_watch", lastWatched, midWatchUser
	}
	if !anyCompleted {
		return "unwatched", "", ""
	}
	if recentCompleted {
		return "recently_watched", lastWatched, ""
	}
	if watchedScope == "all_adults" && (len(completedAdults) == 0 || len(completedAdults) < adultCount) {
		return "waiting_other_adults", lastWatched, ""
	}
	return "eligible", lastWatched, ""
}

func detectResolution(rc rawCandidate) string {
	lowProf := strings.ToLower(rc.profile)
	lowLbl := strings.ToLower(rc.itemLabel)
	lowMQ := strings.ToLower(rc.measuredQuality)
	for _, s := range []string{lowMQ, lowProf, lowLbl} {
		if strings.Contains(s, "2160") || strings.Contains(s, "4k") || strings.Contains(s, "uhd") {
			return "2160p"
		}
		if strings.Contains(s, "1080") {
			return "1080p"
		}
		if strings.Contains(s, "720") {
			return "720p"
		}
		if strings.Contains(s, "480") {
			return "480p"
		}
	}
	parsed := decision.Parse(filepath.Base(rc.relPath), float64(rc.sizeBytes)/(1024*1024*1024))
	if parsed.Resolution != "" {
		return parsed.Resolution
	}
	return "unknown"
}

func is4KSignal(rc rawCandidate, resStr string) bool {
	if strings.EqualFold(resStr, "2160p") {
		return true
	}
	for _, s := range []string{strings.ToLower(rc.profile), strings.ToLower(rc.itemLabel), strings.ToLower(rc.measuredQuality), strings.ToLower(rc.relPath)} {
		if strings.Contains(s, "2160p") || strings.Contains(s, "2160") || strings.Contains(s, "4k") || strings.Contains(s, "uhd") {
			return true
		}
	}
	return false
}

func csvSet(csv string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(csv, ",") {
		p := strings.ToLower(strings.TrimSpace(part))
		if p != "" {
			out[p] = true
		}
	}
	return out
}

type scannerRow interface {
	Scan(dest ...any) error
}

func scanRule(s scannerRow) (Rule, error) {
	var r Rule
	var en, rw, k4, pk, klc, dr int
	if err := s.Scan(
		&r.ID, &r.Name, &en, &r.MediaScope, &r.MatchProfilesCSV, &r.MatchResolutionsCSV,
		&r.MinDaysSinceWatched, &r.MinDaysSinceAdded, &rw, &r.WatchedScope,
		&k4, &pk, &klc, &r.MaxItemsPerRun, &r.MaxBytesPerRun, &r.GraceDays, &dr,
		&r.LastRunAt, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return Rule{}, err
	}
	r.Enabled = en != 0
	r.RequireWatched = rw != 0
	r.Keep4K = k4 != 0
	r.ProtectKids = pk != 0
	r.KeepLastCopy = klc != 0
	r.DryRun = dr != 0
	return r, nil
}
