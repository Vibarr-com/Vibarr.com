package bridge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/tv"
)

const (
	missingKeep     = "keep"
	missingSkip     = "skip"
	missingDownload = "download"

	importSlotLabel        = "Imported"
	maxBridgeEpisodesShown = 5000
	linkChunk              = 500
	undoWindow             = 24 * time.Hour
)

func missingFilesMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case missingSkip:
		return missingSkip
	case missingDownload:
		return missingDownload
	default:
		return missingKeep
	}
}

type undoRecord struct {
	app        string
	titleIDs   []int64
	indexerIDs []int64
	at         time.Time
	// failed marks an import that stopped part-way; a retry of the same app adds to its undo.
	failed bool
}

func (s *Service) rememberUndo(app string, titleIDs, indexerIDs []int64, failed bool) {
	s.undoMu.Lock()
	if prev := s.undo; prev.failed && prev.app == app && time.Since(prev.at) <= undoWindow {
		titleIDs = append(append([]int64{}, prev.titleIDs...), titleIDs...)
		indexerIDs = append(append([]int64{}, prev.indexerIDs...), indexerIDs...)
	}
	s.undo = undoRecord{app: app, titleIDs: titleIDs, indexerIDs: indexerIDs, at: time.Now(), failed: failed}
	s.undoMu.Unlock()
}

// UndoReport says what UndoLastImport removed.
type UndoReport struct {
	App      string `json:"app"`
	Titles   int    `json:"titles"`
	Indexers int    `json:"indexers"`
}

// ErrNothingToUndo is returned when there is no recent import to take back.
var ErrNothingToUndo = errors.New("there is no recent import to undo")

// UndoLastImport removes the titles or indexers the last import added. Files on disk are never touched:
// only Vibarr's own records go. Titles that already existed before the import stay.
func (s *Service) UndoLastImport(ctx context.Context) (UndoReport, error) {
	s.undoMu.Lock()
	rec := s.undo
	s.undo = undoRecord{}
	s.undoMu.Unlock()
	if rec.app == "" || time.Since(rec.at) > undoWindow {
		return UndoReport{}, ErrNothingToUndo
	}
	// An undo that has started runs to the end even if the request goes away.
	ctx = context.WithoutCancel(ctx)
	rep := UndoReport{App: rec.app}
	for i, id := range rec.titleIDs {
		var err error
		if rec.app == "sonarr" {
			err = s.tv.DeleteSeries(ctx, id)
		} else {
			err = s.movies.DeleteMovie(ctx, id)
		}
		if err == nil {
			rep.Titles++
		} else if !errors.Is(err, sql.ErrNoRows) {
			// Remember what is left so the undo can be repeated.
			rec.titleIDs = rec.titleIDs[i:]
			s.undoMu.Lock()
			if s.undo.app == "" {
				s.undo = rec
			}
			s.undoMu.Unlock()
			return rep, err
		}
	}
	for i, id := range rec.indexerIDs {
		err := s.indexers.Delete(ctx, id)
		if err == nil {
			rep.Indexers++
		} else if !errors.Is(err, sql.ErrNoRows) {
			rec.titleIDs, rec.indexerIDs = nil, rec.indexerIDs[i:]
			s.undoMu.Lock()
			if s.undo.app == "" {
				s.undo = rec
			}
			s.undoMu.Unlock()
			return rep, err
		}
	}
	return rep, nil
}

// existingTitles indexes the titles Vibarr already has so a re-run never adds duplicates.
type existingTitles struct {
	byTMDB  map[int64]int64
	byTVDB  map[int64]int64
	byTitle map[string][]titleRef
	monitor map[int64]bool
	byID    map[int64]titleRef
}

type titleRef struct {
	id, tmdb int64
	title    string
	year     int
}

func newExistingTitles() existingTitles {
	return existingTitles{byTMDB: map[int64]int64{}, byTVDB: map[int64]int64{}, byTitle: map[string][]titleRef{}, monitor: map[int64]bool{}, byID: map[int64]titleRef{}}
}

func (ex existingTitles) add(id, tmdb, tvdb int64, title string, year int) {
	if tmdb > 0 {
		ex.byTMDB[tmdb] = id
	}
	if tvdb > 0 {
		ex.byTVDB[tvdb] = id
	}
	key := titleKey(title, year)
	ref := titleRef{id: id, tmdb: tmdb, title: title, year: year}
	ex.byTitle[key] = append(ex.byTitle[key], ref)
	ex.byID[id] = ref
}

// aim names the matched library title on a link, so the file goes to that title even when
// the other app spells its name or year differently.
func (ex existingTitles) aim(id int64, links []pendingLink) {
	ref, ok := ex.byID[id]
	if !ok {
		return
	}
	for i := range links {
		links[i].item.Title, links[i].item.Year = ref.title, ref.year
		if ref.tmdb > 0 {
			links[i].item.TMDBID = ref.tmdb
		}
	}
}

func titleKey(title string, year int) string {
	return strings.ToLower(db.NormalizeTitle(title)) + "\x00" + strconv.Itoa(year)
}

func (s *Service) loadExisting(ctx context.Context, mediaType string) (existingTitles, error) {
	ex := newExistingTitles()
	if s.dbm == nil {
		return ex, nil
	}
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT id, COALESCE(tmdb_id, 0), COALESCE(tvdb_id, 0), title, year, monitored FROM titles WHERE media_type = ? ORDER BY id", mediaType)
	if err != nil {
		return ex, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, tmdb, tvdb int64
		var title string
		var year, mon int
		if err := rows.Scan(&id, &tmdb, &tvdb, &title, &year, &mon); err != nil {
			return ex, err
		}
		ex.add(id, tmdb, tvdb, title, year)
		ex.monitor[id] = mon == 1
	}
	return ex, rows.Err()
}

// find matches by ID first. A title with the same name and year is the same one only when
// either side has no TMDB ID: two different IDs are two different titles.
func (ex existingTitles) find(tmdb, tvdb int64, title string, year int) int64 {
	if tmdb > 0 {
		if id, ok := ex.byTMDB[tmdb]; ok {
			return id
		}
	}
	if tvdb > 0 {
		if id, ok := ex.byTVDB[tvdb]; ok {
			return id
		}
	}
	for _, r := range ex.byTitle[titleKey(title, year)] {
		if tmdb == 0 || r.tmdb == 0 {
			return r.id
		}
	}
	return 0
}

// libraryContext loads what a migration needs from Vibarr: its library folders and quality profiles.
func (s *Service) libraryContext(ctx context.Context, in MigrateInput) (*resolver, []decision.IntentProfile, error) {
	var roots []LibraryRoot
	if s.roots != nil {
		r, err := s.roots(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("could not read Vibarr's library folders: %w", err)
		}
		roots = r
	}
	profiles := decision.BuiltinProfiles()
	if s.profiles != nil {
		if p, err := s.profiles(ctx); err == nil && len(p) > 0 {
			profiles = p
		}
	}
	return newResolver(roots, in.PathMappings), profiles, nil
}

func (s *Service) fetchList(ctx context.Context, endpoint, apiKey string, dest any) error {
	return s.fetchJSON(ctx, endpoint, apiKey, dest)
}

type arrRootFolder struct {
	Path string `json:"path"`
}

func (s *Service) arrRootFolders(ctx context.Context, baseURL, apiKey string) []string {
	var list []arrRootFolder
	if err := s.fetchList(ctx, baseURL+"/api/v3/rootfolder", apiKey, &list); err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, rf := range list {
		if p := cleanArrPath(rf.Path); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// arrProfiles reads the other app's quality profiles and matches each to a Vibarr profile.
func (s *Service) arrProfiles(ctx context.Context, baseURL, apiKey string, vibarr []decision.IntentProfile) (map[int]string, map[int]string) {
	var list []arrQualityProfile
	ids, names := map[int]string{}, map[int]string{}
	if err := s.fetchList(ctx, baseURL+"/api/v3/qualityprofile", apiKey, &list); err != nil {
		return ids, names
	}
	for _, p := range list {
		ids[p.ID] = matchProfile(p, vibarr)
		names[p.ID] = p.Name
	}
	return ids, names
}

type folderTally struct {
	order []string
	byKey map[string]*FolderReport
}

func newFolderTally() *folderTally { return &folderTally{byKey: map[string]*FolderReport{}} }

func (f *folderTally) get(p string) *FolderReport {
	if r, ok := f.byKey[p]; ok {
		return r
	}
	r := &FolderReport{Path: p}
	f.byKey[p] = r
	f.order = append(f.order, p)
	return r
}

func (f *folderTally) report(res *resolver) []FolderReport {
	out := make([]FolderReport, 0, len(f.order))
	for _, p := range f.order {
		r := *f.byKey[p]
		r.VibarrPath = res.vibarrPathFor(p)
		out = append(out, r)
	}
	return out
}

type profileTally struct {
	byName map[string]*ProfileReport
}

func (p *profileTally) add(name, id string, vibarr []decision.IntentProfile) {
	if name == "" {
		name = "?"
	}
	r, ok := p.byName[name]
	if !ok {
		r = &ProfileReport{Name: name, Profile: id, ProfileName: profileName(id, vibarr)}
		p.byName[name] = r
	}
	r.Titles++
}

func (p *profileTally) report() []ProfileReport {
	out := make([]ProfileReport, 0, len(p.byName))
	for _, r := range p.byName {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Titles != out[j].Titles {
			return out[i].Titles > out[j].Titles
		}
		return out[i].Name < out[j].Name
	})
	return out
}

type pendingLink struct {
	root LibraryRoot
	item scanner.ImportItem
}

// linkFiles records files that already sit in Vibarr's library folders, grouped per folder.
// It goes through the library scanner, which re-checks every path on disk and never moves a file.
// The last result lists the links that could not be recorded.
func (s *Service) linkFiles(ctx context.Context, links []pendingLink) (int, []string, []pendingLink) {
	if s.dbm == nil || len(links) == 0 {
		return 0, nil, nil
	}
	byRoot := map[string][]scanner.ImportItem{}
	rootOf := map[string]LibraryRoot{}
	var order []string
	for _, l := range links {
		if _, ok := byRoot[l.root.Path]; !ok {
			order = append(order, l.root.Path)
			rootOf[l.root.Path] = l.root
		}
		byRoot[l.root.Path] = append(byRoot[l.root.Path], l.item)
	}
	linked := 0
	var problems []string
	var failed []pendingLink
	for _, rp := range order {
		root := rootOf[rp]
		items := byRoot[rp]
		for start := 0; start < len(items); start += linkChunk {
			end := min(start+linkChunk, len(items))
			res, err := scanner.ImportInto(ctx, s.dbm, nil, root.Path, scanner.RootTarget{ID: root.ID, MainID: root.MainID}, items[start:end])
			if err != nil {
				problems = append(problems, err.Error())
				for _, it := range items[start:end] {
					failed = append(failed, pendingLink{root: root, item: it})
				}
				continue
			}
			linked += res.Imported + res.Updated
			for _, e := range res.Errors {
				if len(problems) < 8 {
					problems = append(problems, e.RelPath+": "+e.Error)
				}
				for _, it := range items[start:end] {
					if it.RelPath == e.RelPath || path.Clean(filepath.ToSlash(it.RelPath)) == e.RelPath {
						failed = append(failed, pendingLink{root: root, item: it})
						break
					}
				}
			}
		}
	}
	return linked, problems, failed
}

// holdUnlinked stops the search for what was just added when its file is on disk but could not be
// linked: the movie, or for a series the episodes of that file. Importing again links the file.
// It returns the titles of every failed link and how many movies or episodes it held back.
func (s *Service) holdUnlinked(ctx context.Context, mediaType string, added []int64, failed []pendingLink) (map[int64]bool, int, error) {
	if s.dbm == nil || len(failed) == 0 {
		return nil, 0, nil
	}
	ex, err := s.loadExisting(ctx, mediaType)
	if err != nil {
		return nil, 0, err
	}
	isNew := make(map[int64]bool, len(added))
	for _, id := range added {
		isNew[id] = true
	}
	var unlinked map[int64]bool
	held := 0
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		unlinked = map[int64]bool{}
		held = 0
		for _, l := range failed {
			id := ex.find(l.item.TMDBID, 0, db.NormalizeTitle(l.item.Title), l.item.Year)
			if id <= 0 {
				continue
			}
			unlinked[id] = true
			if !isNew[id] {
				continue
			}
			var res sql.Result
			var err error
			if mediaType == "tv" {
				last := max(l.item.EpisodeEnd, l.item.Episode)
				res, err = tx.ExecContext(ctx, "UPDATE episodes SET monitored = 0, updated_at = ? WHERE title_id = ? AND season_number = ? AND episode_number BETWEEN ? AND ? AND file_path = '' AND monitored = 1",
					now, id, l.item.Season, l.item.Episode, last)
			} else {
				res, err = tx.ExecContext(ctx, "UPDATE titles SET monitored = 0, updated_at = ? WHERE id = ? AND monitored = 1", now, id)
			}
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			held += int(n)
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	return unlinked, held, nil
}

func (s *Service) setMonitored(ctx context.Context, ids []int64) {
	if s.dbm == nil || len(ids) == 0 {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, "UPDATE titles SET monitored = 1, updated_at = ? WHERE id = ? AND monitored = 0", now, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// finishImport links the files and records the undo for the titles a batch saved, also when a
// later part of the batch failed: saved titles are never left without their files or an undo.
func (s *Service) finishImport(ctx context.Context, rep *MigrateReport, mediaType string, added []int64, links []pendingLink, restore []int64, batchErr error) {
	if batchErr != nil {
		links = s.linksForSaved(ctx, mediaType, links)
	}
	linked, problems, failed := s.linkFiles(ctx, links)
	rep.FilesLinked = linked
	addReasons(rep, problems)
	unlinked, held, herr := s.holdUnlinked(ctx, mediaType, added, failed)
	if herr != nil {
		addReasons(rep, []string{"Could not pause search for titles whose files could not be linked: " + herr.Error()})
	} else {
		rep.Kept += held
	}
	if len(unlinked) > 0 {
		var ok []int64
		for _, id := range restore {
			if !unlinked[id] {
				ok = append(ok, id)
			}
		}
		restore = ok
	}
	s.setMonitored(ctx, restore)
	if len(added) > 0 {
		s.rememberUndo(rep.App, added, nil, batchErr != nil)
		rep.CanUndo = true
	}
}

// linksForSaved keeps the links whose title is in the library. Linking a file adds its title when
// it is missing, which must not happen for titles a failed batch did not save.
func (s *Service) linksForSaved(ctx context.Context, mediaType string, links []pendingLink) []pendingLink {
	ex, err := s.loadExisting(ctx, mediaType)
	if err != nil {
		return nil
	}
	var out []pendingLink
	for _, l := range links {
		if ex.find(l.item.TMDBID, 0, db.NormalizeTitle(l.item.Title), l.item.Year) > 0 {
			out = append(out, l)
		}
	}
	return out
}

func addReasons(rep *MigrateReport, more []string) {
	for _, r := range more {
		if len(rep.SkipReasons) >= 8 {
			return
		}
		rep.SkipReasons = append(rep.SkipReasons, r)
	}
}

type radarrItem struct {
	Title            string     `json:"title"`
	Year             int        `json:"year"`
	TMDBID           int64      `json:"tmdbId"`
	Overview         string     `json:"overview"`
	Monitored        *bool      `json:"monitored"`
	Images           []arrImage `json:"images"`
	QualityProfileID int        `json:"qualityProfileId"`
	Path             string     `json:"path"`
	RootFolderPath   string     `json:"rootFolderPath"`
	HasFile          bool       `json:"hasFile"`
	Tags             []int      `json:"tags"`
	MovieFile        *struct {
		Path         string `json:"path"`
		RelativePath string `json:"relativePath"`
	} `json:"movieFile"`
}

func (it radarrItem) filePath() string {
	if !it.HasFile || it.MovieFile == nil {
		return ""
	}
	if p := strings.TrimSpace(it.MovieFile.Path); p != "" {
		return p
	}
	if it.MovieFile.RelativePath != "" && it.Path != "" {
		return strings.TrimRight(strings.ReplaceAll(it.Path, `\`, "/"), "/") + "/" + strings.ReplaceAll(it.MovieFile.RelativePath, `\`, "/")
	}
	return ""
}

func (s *Service) migrateRadarr(ctx context.Context, baseURL, apiKey string, in MigrateInput) (MigrateReport, error) {
	res, vibarrProfiles, err := s.libraryContext(ctx, in)
	if err != nil {
		return MigrateReport{}, err
	}
	mode := missingFilesMode(in.MissingFiles)
	arrRoots := s.arrRootFolders(ctx, baseURL, apiKey)
	profileIDs, profileNames := s.arrProfiles(ctx, baseURL, apiKey, vibarrProfiles)
	existing, err := s.loadExisting(ctx, "movie")
	if err != nil {
		return MigrateReport{}, err
	}

	resp, err := s.openJSONResponse(ctx, baseURL+"/api/v3/movie", apiKey)
	if err != nil {
		return MigrateReport{}, err
	}
	defer resp.Body.Close()

	rep := MigrateReport{App: "radarr", DryRun: in.DryRun}
	folders := newFolderTally()
	profiles := &profileTally{byName: map[string]*ProfileReport{}}
	var batch []movies.AddMovieInput
	var links []pendingLink
	var restore []int64
	planned := newExistingTitles()
	found, err := streamJSONArray(ctx, io.LimitReader(resp.Body, maxBridgeStreamBytes), maxBridgeMigrationItems, func(it radarrItem) error {
		monitored := it.Monitored == nil || *it.Monitored
		profile := profileIDs[it.QualityProfileID]
		if profile == "" {
			profile = "1080p-direct"
		}
		fp := it.filePath()
		arrRoot := arrRootOf(arrRoots, it.Path, it.RootFolderPath)
		fr := folders.get(arrRoot)
		fr.Titles++
		if len(it.Tags) > 0 {
			rep.Tagged++
		}
		var root LibraryRoot
		var rel string
		visible := false
		if fp != "" {
			rep.WithFiles++
			fr.Files++
			root, rel, visible = res.resolve(arrRoot, fp)
			if visible {
				rep.FilesFound++
				fr.Found++
			} else {
				rep.FilesMissing++
			}
		}
		link := func() {
			links = append(links, pendingLink{root: root, item: scanner.ImportItem{
				RelPath: rel, Kind: scanner.KindMovie, TMDBID: it.TMDBID, Title: it.Title, Year: it.Year,
				SlotLabel: importSlotLabel, Profile: profile,
			}})
		}

		if id := existing.find(it.TMDBID, 0, db.NormalizeTitle(it.Title), it.Year); id > 0 || planned.find(it.TMDBID, 0, db.NormalizeTitle(it.Title), it.Year) > 0 {
			rep.Existing++
			rep.Skipped++
			if visible {
				link()
				if monitored && id > 0 && !existing.monitor[id] {
					restore = append(restore, id)
				}
			}
			return nil
		}
		if strings.TrimSpace(it.Title) == "" {
			rep.Skipped++
			addReasons(&rep, []string{"(untitled): title is required"})
			return nil
		}
		if fp != "" && !visible {
			switch mode {
			case missingSkip:
				rep.Skipped++
				return nil
			case missingKeep:
				if monitored {
					rep.Kept++
					monitored = false
				}
			}
		}
		if !monitored {
			rep.NotMonitored++
		}
		profiles.add(profileNames[it.QualityProfileID], profile, vibarrProfiles)
		mon := monitored
		batch = append(batch, movies.AddMovieInput{
			TMDBID:    it.TMDBID,
			Title:     it.Title,
			Year:      it.Year,
			Overview:  it.Overview,
			PosterURL: extractArrPoster(it.Images),
			Monitored: &mon,
			Slots:     []movies.SlotInput{{Label: importSlotLabel, Profile: profile, Edition: "Standard"}},
		})
		planned.add(1, it.TMDBID, 0, it.Title, it.Year)
		if visible {
			link()
		}
		return nil
	})
	if err != nil {
		return MigrateReport{}, err
	}
	rep.Found = found
	rep.Folders = folders.report(res)
	rep.Profiles = profiles.report()
	if in.DryRun {
		rep.Imported = len(batch)
		return rep, nil
	}
	// The other app has been read: the rest runs to the end even if the request goes away.
	ctx = context.WithoutCancel(ctx)
	added, skipped, reasons, err := s.movies.ImportMoviesBatchIDs(ctx, batch)
	rep.Imported = len(added)
	rep.Skipped += skipped
	addReasons(&rep, reasons)
	s.finishImport(ctx, &rep, "movie", added, links, restore, err)
	return rep, err
}

type sonarrSeason struct {
	SeasonNumber int  `json:"seasonNumber"`
	Monitored    bool `json:"monitored"`
	Statistics   struct {
		TotalEpisodeCount int `json:"totalEpisodeCount"`
	} `json:"statistics"`
}

type sonarrItem struct {
	ID               int64          `json:"id"`
	Title            string         `json:"title"`
	Year             int            `json:"year"`
	TMDBID           int64          `json:"tmdbId"`
	TVDBID           int64          `json:"tvdbId"`
	Overview         string         `json:"overview"`
	Monitored        *bool          `json:"monitored"`
	Images           []arrImage     `json:"images"`
	Seasons          []sonarrSeason `json:"seasons"`
	SeriesType       string         `json:"seriesType"`
	QualityProfileID int            `json:"qualityProfileId"`
	Path             string         `json:"path"`
	RootFolderPath   string         `json:"rootFolderPath"`
	Tags             []int          `json:"tags"`
}

type sonarrEpisode struct {
	SeasonNumber          int    `json:"seasonNumber"`
	EpisodeNumber         int    `json:"episodeNumber"`
	AbsoluteEpisodeNumber int    `json:"absoluteEpisodeNumber"`
	Title                 string `json:"title"`
	AirDate               string `json:"airDate"`
	Monitored             bool   `json:"monitored"`
	HasFile               bool   `json:"hasFile"`
	EpisodeFileID         int64  `json:"episodeFileId"`
}

type sonarrEpisodeFile struct {
	ID           int64  `json:"id"`
	Path         string `json:"path"`
	RelativePath string `json:"relativePath"`
}

// errNoEpisodeAPI marks an older or partial Sonarr API without the per-series episode list.
var errNoEpisodeAPI = errors.New("episode list not available")

func (s *Service) sonarrEpisodes(ctx context.Context, baseURL, apiKey string, seriesID int64) ([]sonarrEpisode, []sonarrEpisodeFile, error) {
	if seriesID <= 0 {
		return nil, nil, errNoEpisodeAPI
	}
	q := url.Values{"seriesId": {strconv.FormatInt(seriesID, 10)}}.Encode()
	var eps []sonarrEpisode
	resp, err := s.openJSONResponse(ctx, baseURL+"/api/v3/episode?"+q, apiKey)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return nil, nil, errNoEpisodeAPI
		}
		return nil, nil, err
	}
	_, err = streamJSONArray(ctx, io.LimitReader(resp.Body, maxBridgeStreamBytes), maxBridgeEpisodesShown, func(e sonarrEpisode) error {
		eps = append(eps, e)
		return nil
	})
	_ = resp.Body.Close()
	if err != nil {
		return nil, nil, err
	}
	hasFiles := false
	for _, e := range eps {
		if e.HasFile || e.EpisodeFileID > 0 {
			hasFiles = true
			break
		}
	}
	if !hasFiles {
		return eps, nil, nil
	}
	var files []sonarrEpisodeFile
	resp, err = s.openJSONResponse(ctx, baseURL+"/api/v3/episodefile?"+q, apiKey)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	_, err = streamJSONArray(ctx, io.LimitReader(resp.Body, maxBridgeStreamBytes), maxBridgeEpisodesShown, func(f sonarrEpisodeFile) error {
		files = append(files, f)
		return nil
	})
	return eps, files, err
}

func (s *Service) migrateSonarr(ctx context.Context, baseURL, apiKey string, in MigrateInput) (MigrateReport, error) {
	res, vibarrProfiles, err := s.libraryContext(ctx, in)
	if err != nil {
		return MigrateReport{}, err
	}
	mode := missingFilesMode(in.MissingFiles)
	arrRoots := s.arrRootFolders(ctx, baseURL, apiKey)
	profileIDs, profileNames := s.arrProfiles(ctx, baseURL, apiKey, vibarrProfiles)
	existing, err := s.loadExisting(ctx, "tv")
	if err != nil {
		return MigrateReport{}, err
	}

	resp, err := s.openJSONResponse(ctx, baseURL+"/api/v3/series", apiKey)
	if err != nil {
		return MigrateReport{}, err
	}
	var series []sonarrItem
	found, err := streamJSONArray(ctx, io.LimitReader(resp.Body, maxBridgeStreamBytes), maxBridgeMigrationItems, func(it sonarrItem) error {
		series = append(series, it)
		return nil
	})
	_ = resp.Body.Close()
	if err != nil {
		return MigrateReport{}, err
	}

	rep := MigrateReport{App: "sonarr", DryRun: in.DryRun, Found: found}
	folders := newFolderTally()
	profiles := &profileTally{byName: map[string]*ProfileReport{}}
	var batch []tv.AddSeriesInput
	var links []pendingLink
	var restore []int64
	episodeAPI := true
	listed, unlisted := 0, 0
	var noList []string
	unreadable := 0
	planned := newExistingTitles()
	for _, it := range series {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		monitored := it.Monitored == nil || *it.Monitored
		profile := profileIDs[it.QualityProfileID]
		if profile == "" {
			profile = decision.DefaultProfileID
		}
		arrRoot := arrRootOf(arrRoots, it.Path, it.RootFolderPath)
		fr := folders.get(arrRoot)
		fr.Titles++
		if len(it.Tags) > 0 {
			rep.Tagged++
		}
		anime := strings.EqualFold(it.SeriesType, "anime")
		if anime {
			rep.Anime++
		}

		var eps []sonarrEpisode
		var files []sonarrEpisodeFile
		if episodeAPI {
			eps, files, err = s.sonarrEpisodes(ctx, baseURL, apiKey, it.ID)
			if errors.Is(err, errNoEpisodeAPI) {
				// One series without an episode list does not turn the lists off for the rest;
				// only an app that never answers is taken to have none.
				unlisted++
				episodeAPI = listed > 0 || unlisted < 3
				noList = append(noList, it.Title)
			} else if err != nil {
				// One unreadable series is left out; several in a row mean the other app stopped answering.
				if unreadable++; unreadable >= 3 || ctx.Err() != nil {
					return rep, err
				}
				rep.Skipped++
				addReasons(&rep, []string{it.Title + ": could not read its episodes (" + err.Error() + ")"})
				continue
			} else {
				unreadable = 0
				listed++
			}
		}
		fileByID := make(map[int64]sonarrEpisodeFile, len(files))
		for _, f := range files {
			fileByID[f.ID] = f
		}
		// Episodes per file, so a double episode links both numbers.
		fileEps := map[int64][]sonarrEpisode{}
		for _, e := range eps {
			if e.EpisodeFileID > 0 {
				fileEps[e.EpisodeFileID] = append(fileEps[e.EpisodeFileID], e)
			}
		}
		hidden := map[int64]bool{}
		var seriesLinks []pendingLink
		for _, f := range files {
			epsOf := fileEps[f.ID]
			if len(epsOf) == 0 {
				continue
			}
			rep.WithFiles++
			fr.Files++
			root, rel, ok := res.resolve(arrRoot, f.Path)
			if !ok {
				rep.FilesMissing++
				hidden[f.ID] = true
				continue
			}
			rep.FilesFound++
			fr.Found++
			sort.Slice(epsOf, func(i, j int) bool { return epsOf[i].EpisodeNumber < epsOf[j].EpisodeNumber })
			first, last := epsOf[0], epsOf[len(epsOf)-1]
			item := scanner.ImportItem{
				RelPath: rel, Kind: scanner.KindEpisode, TMDBID: it.TMDBID, Title: it.Title, Year: it.Year,
				Season: first.SeasonNumber, Episode: first.EpisodeNumber, Absolute: max(first.AbsoluteEpisodeNumber, 0),
			}
			if last.SeasonNumber == first.SeasonNumber && last.EpisodeNumber > first.EpisodeNumber {
				item.EpisodeEnd = last.EpisodeNumber
			}
			seriesLinks = append(seriesLinks, pendingLink{root: root, item: item})
		}

		if id := existing.find(it.TMDBID, it.TVDBID, db.NormalizeTitle(it.Title), it.Year); id > 0 || planned.find(it.TMDBID, it.TVDBID, db.NormalizeTitle(it.Title), it.Year) > 0 {
			rep.Existing++
			rep.Skipped++
			existing.aim(id, seriesLinks)
			links = append(links, seriesLinks...)
			if monitored && id > 0 && !existing.monitor[id] && len(seriesLinks) > 0 && len(hidden) == 0 {
				restore = append(restore, id)
			}
			continue
		}
		if strings.TrimSpace(it.Title) == "" {
			rep.Skipped++
			addReasons(&rep, []string{"(untitled): title is required"})
			continue
		}
		if len(hidden) > 0 && mode == missingSkip {
			rep.Skipped++
			continue
		}
		planned.add(1, it.TMDBID, it.TVDBID, it.Title, it.Year)
		if !monitored {
			rep.NotMonitored++
		}
		profiles.add(profileNames[it.QualityProfileID], profile, vibarrProfiles)

		mon := monitored
		add := tv.AddSeriesInput{
			Title:     it.Title,
			Year:      it.Year,
			TMDBID:    it.TMDBID,
			TVDBID:    it.TVDBID,
			Overview:  it.Overview,
			PosterURL: extractArrPoster(it.Images),
			Monitored: &mon,
			Profile:   profile,
		}
		if len(eps) > 0 {
			for _, e := range eps {
				if e.EpisodeNumber <= 0 || e.SeasonNumber < 0 {
					continue
				}
				if e.EpisodeFileID > 0 && hidden[e.EpisodeFileID] && mode == missingKeep && monitored {
					// The file exists, Vibarr just cannot see it yet: leave the episode out instead of downloading it again.
					rep.Kept++
					continue
				}
				hasFile := e.EpisodeFileID > 0 && !hidden[e.EpisodeFileID]
				if !hasFile && monitored && !e.Monitored {
					rep.EpisodesLeftOut++
					continue
				}
				if e.SeasonNumber == 0 {
					rep.Specials++
				}
				add.Episodes = append(add.Episodes, tv.EpisodeSpec{
					Season: e.SeasonNumber, Episode: e.EpisodeNumber, Absolute: max(e.AbsoluteEpisodeNumber, 0),
					Name: e.Title, AirDate: e.AirDate,
				})
			}
			if len(add.Episodes) == 0 {
				// Every episode was left out; keep the series without placeholder episodes to search for.
				add.Seasons = []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 0}}
			}
		} else {
			seasons := it.Seasons
			if len(seasons) > maxBridgeSeasonsPerShow {
				seasons = seasons[:maxBridgeSeasonsPerShow]
			}
			for _, sn := range seasons {
				if sn.SeasonNumber <= 0 {
					continue
				}
				cnt := sn.Statistics.TotalEpisodeCount
				if cnt <= 0 {
					cnt = 10
				}
				add.Seasons = append(add.Seasons, tv.SeasonSpec{SeasonNumber: sn.SeasonNumber, EpisodeCount: cnt})
			}
			if len(add.Seasons) == 0 {
				add.InitialSeasons = 1
				add.EpsPerSeason = 10
			}
		}
		batch = append(batch, add)
		links = append(links, seriesLinks...)
	}
	if listed > 0 {
		for _, title := range noList {
			addReasons(&rep, []string{title + ": episode list not available, so its files were not linked"})
		}
	}
	rep.Folders = folders.report(res)
	rep.Profiles = profiles.report()
	if in.DryRun {
		rep.Imported = len(batch)
		return rep, nil
	}
	ctx = context.WithoutCancel(ctx)
	added, skipped, reasons, err := s.tv.ImportSeriesBatchIDs(ctx, batch)
	rep.Imported = len(added)
	rep.Skipped += skipped
	addReasons(&rep, reasons)
	s.finishImport(ctx, &rep, "tv", added, links, restore, err)
	return rep, err
}
