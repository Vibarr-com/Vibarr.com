package tv_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/tv"
)

type fakeSyncSource struct {
	details    map[int64]*metadata.TVDetails
	seasons    map[string]*metadata.TVSeason
	tvdbMap    map[int64]int64
	resolveID  int64
	resolveErr error
	detailErr  error
	seasonErr  map[int]error
	blockCh    chan struct{}
	startedCh  chan struct{}
}

func (f *fakeSyncSource) TVDetails(ctx context.Context, id int64) (*metadata.TVDetails, error) {
	if f.startedCh != nil {
		select {
		case f.startedCh <- struct{}{}:
		default:
		}
	}
	if f.blockCh != nil {
		<-f.blockCh
	}
	if f.detailErr != nil {
		return nil, f.detailErr
	}
	if d, ok := f.details[id]; ok {
		return d, nil
	}
	return nil, metadata.ErrTMDBNotFound
}

func (f *fakeSyncSource) TVSeason(ctx context.Context, id int64, season int) (*metadata.TVSeason, error) {
	if f.seasonErr != nil && f.seasonErr[season] != nil {
		return nil, f.seasonErr[season]
	}
	key := string(rune(season))
	_ = key
	for k, v := range f.seasons {
		if k == "s1" && season == 1 || k == "s2" && season == 2 {
			return v, nil
		}
	}
	return nil, metadata.ErrTMDBNotFound
}

func (f *fakeSyncSource) FindTVByTVDB(ctx context.Context, tvdbID int64) (int64, error) {
	if id, ok := f.tvdbMap[tvdbID]; ok {
		return id, nil
	}
	return 0, metadata.ErrTMDBNotFound
}

func (f *fakeSyncSource) ResolveTVID(ctx context.Context, title string, year int) (int64, error) {
	if f.resolveErr != nil {
		return 0, f.resolveErr
	}
	if f.resolveID > 0 {
		return f.resolveID, nil
	}
	return 0, metadata.ErrTMDBNotFound
}

func newTVTestDB(t *testing.T) (*db.Manager, *tv.Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm, tv.NewService(dbm)
}

func TestSyncFillsNamesAirDatesPrunesPhantomsAndProtectsFilesAndLocks(t *testing.T) {
	dbm, svc := newTVTestDB(t)
	ctx := context.Background()

	// Create 1x10 synthetic grid (Season 1 has only 8 real episodes -> E09 & E10 are phantoms!)
	sr, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 10})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}

	// E01: available with real file_path & file_size_bytes (must NEVER be touched!)
	// E02: grabbed (status must NEVER be touched!)
	// E03: scanner placeholder "S01E03" (must be overwritten with real name)
	// E04: custom unlocked name "Pilot (Director's)" (must be preserved!)
	// E05: manually edited via UpdateEpisode -> meta_locked=1 (must be completely skipped!)
	// E09: phantom with active download (must survive pruning!)
	// E10: plain missing phantom (must be pruned!)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET status='available', file_path='TV/Severance/S01E01.mkv', file_size_bytes=123456, last_searched_at='2026-01-01', scene_season=9, scene_episode=9 WHERE id=?", sr.Episodes[0].ID)
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET status='grabbed' WHERE id=?", sr.Episodes[1].ID)
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET name='S01E03' WHERE id=?", sr.Episodes[2].ID)
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET name=? WHERE id=?", "Pilot (Director's)", sr.Episodes[3].ID)
		_, _ = tx.ExecContext(ctx, "INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, 'Sev.S01E09', 'usenet', 'downloading', '2026-01-01', '2026-01-01')", sr.ID, sr.Episodes[8].ID)
		return nil
	})
	lockName := "My Hand-Edited Title"
	lockDate := "2022-03-11"
	if _, err := svc.UpdateEpisode(ctx, sr.ID, sr.Episodes[4].ID, tv.EpisodePatch{Name: &lockName, AirDate: &lockDate}); err != nil {
		t.Fatalf("UpdateEpisode: %v", err)
	}

	eps := make([]metadata.TVEpisode, 0, 8)
	for i := 1; i <= 8; i++ {
		eps = append(eps, metadata.TVEpisode{
			SeasonNumber:  1,
			EpisodeNumber: i,
			Name:          "Real Ep " + string(rune('0'+i)),
			AirDate:       "2022-02-1" + string(rune('0'+i)),
			Overview:      "Episode overview",
		})
	}
	src := &fakeSyncSource{
		resolveID: 95396,
		details: map[int64]*metadata.TVDetails{
			95396: {
				TMDBID:    95396,
				Name:      "Severance",
				Overview:  "Mark leads a team of office workers.",
				PosterURL: "https://image.tmdb.org/t/p/w342/sev.jpg",
				Seasons:   []metadata.TVSeasonStub{{SeasonNumber: 1, EpisodeCount: 8}},
			},
		},
		seasons: map[string]*metadata.TVSeason{
			"s1": {SeasonNumber: 1, Episodes: eps},
		},
	}

	rep, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if rep.Matched != "search" || rep.TMDBID != 95396 || rep.Pruned != 1 || rep.SkippedLocked != 1 || rep.SkippedProtected != 1 || !rep.PosterUpdated || !rep.OverviewUpdated {
		t.Fatalf("unexpected SyncReport: %+v", rep)
	}

	// Verify DB state
	list, _ := svc.ListSeries(ctx)
	if len(list) != 1 || list[0].TMDBID != 95396 || list[0].PosterURL != "https://image.tmdb.org/t/p/w342/sev.jpg" || list[0].MetaSyncedAt == "" {
		t.Fatalf("series metadata mismatch: %+v", list[0])
	}
	if len(list[0].Episodes) != 9 { // 8 real + E09 protected by active download; E10 pruned!
		t.Fatalf("expected 9 episodes after pruning E10, got %d", len(list[0].Episodes))
	}
	byNum := map[int]tv.Episode{}
	for _, e := range list[0].Episodes {
		byNum[e.EpisodeNumber] = e
	}
	// E01 file/status/scene preserved, name/date filled
	if byNum[1].Status != "available" || byNum[1].Name != "Real Ep 1" || byNum[1].SceneSeason != 9 {
		t.Fatalf("E01 corrupted: %+v", byNum[1])
	}
	var fp string
	var fsz int64
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path, file_size_bytes FROM episodes WHERE id=?", byNum[1].ID).Scan(&fp, &fsz)
	if fp != "TV/Severance/S01E01.mkv" || fsz != 123456 {
		t.Fatalf("E01 file_path/size altered: %q %d", fp, fsz)
	}
	// E02 grabbed preserved
	if byNum[2].Status != "grabbed" || byNum[2].Name != "Real Ep 2" {
		t.Fatalf("E02 corrupted: %+v", byNum[2])
	}
	// E03 placeholder overwritten
	if byNum[3].Name != "Real Ep 3" {
		t.Fatalf("E03 placeholder not overwritten: %q", byNum[3].Name)
	}
	// E04 custom unlocked name kept
	if byNum[4].Name != "Pilot (Director's)" {
		t.Fatalf("E04 custom name clobbered: %q", byNum[4].Name)
	}
	// E05 meta_locked completely untouched
	if byNum[5].Name != lockName || byNum[5].AirDate != lockDate || !byNum[5].MetaLocked {
		t.Fatalf("E05 locked row modified: %+v", byNum[5])
	}

	// Running Sync a second time is idempotent (0 added, 0 updated, 0 pruned)
	rep2, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{})
	if err != nil || rep2.EpisodesAdded != 0 || rep2.NamesUpdated != 0 || rep2.AirDatesUpdated != 0 || rep2.Pruned != 0 {
		t.Fatalf("second sync not idempotent: %+v err=%v", rep2, err)
	}
}

func TestSyncOfflineConflictAndBusy(t *testing.T) {
	_, svc := newTVTestDB(t)
	ctx := context.Background()

	s1, err := svc.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 100, Title: "Show One", Year: 2020, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatalf("AddSeries s1: %v", err)
	}
	// Duplicate TMDBID returns ErrDuplicateSeries
	if _, err := svc.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 100, Title: "Show One Dup", Year: 2020}); err == nil {
		t.Fatal("expected duplicate TMDB error")
	} else {
		var dup *tv.ErrDuplicateSeries
		if !errors.As(err, &dup) || dup.ExistingID != s1.ID {
			t.Fatalf("expected ErrDuplicateSeries(%d), got %v", s1.ID, err)
		}
	}

	s2, _ := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Show Two", Year: 2021, InitialSeasons: 1, EpsPerSeason: 2})

	// Offline -> ErrTMDBUnavailable & no writes
	offSrc := &fakeSyncSource{resolveID: 200, detailErr: metadata.ErrTMDBUnavailable}
	if _, err := svc.Sync(ctx, offSrc, s2.ID, tv.SyncOptions{}); !errors.Is(err, metadata.ErrTMDBUnavailable) {
		t.Fatalf("expected ErrTMDBUnavailable, got %v", err)
	}

	// Conflict -> ErrTMDBConflict when s2 tries to claim s1's TMDBID 100
	confSrc := &fakeSyncSource{
		details: map[int64]*metadata.TVDetails{
			100: {TMDBID: 100, Name: "Show One", Seasons: []metadata.TVSeasonStub{}},
		},
	}
	if _, err := svc.Sync(ctx, confSrc, s2.ID, tv.SyncOptions{TMDBID: 100}); !errors.Is(err, tv.ErrTMDBConflict) {
		t.Fatalf("expected ErrTMDBConflict, got %v", err)
	}

	// Single-flight ErrSyncBusy under concurrent sync
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	slowSrc := &fakeSyncSource{
		blockCh:   block,
		startedCh: started,
		details:   map[int64]*metadata.TVDetails{100: {TMDBID: 100, Name: "Show One", Seasons: []metadata.TVSeasonStub{}}},
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svc.Sync(ctx, slowSrc, s1.ID, tv.SyncOptions{})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first sync did not start")
	}
	if _, err := svc.Sync(ctx, slowSrc, s1.ID, tv.SyncOptions{}); !errors.Is(err, tv.ErrSyncBusy) {
		t.Fatalf("expected ErrSyncBusy, got %v", err)
	}
	close(block)
	wg.Wait()
}

func TestSyncPilotModeLeavesLaterSeasonsUnmonitoredUntilUnlocked(t *testing.T) {
	dbm, svc := newTVTestDB(t)
	ctx := context.Background()

	sr, err := svc.AddSeries(ctx, tv.AddSeriesInput{
		TMDBID:         95396,
		Title:          "Severance",
		Year:           2022,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE titles SET monitor_mode = 'pilot' WHERE id = ?", sr.ID)
		return err
	}); err != nil {
		t.Fatalf("set pilot mode: %v", err)
	}

	src := &fakeSyncSource{
		details: map[int64]*metadata.TVDetails{
			95396: {
				TMDBID: 95396,
				Name:   "Severance",
				Seasons: []metadata.TVSeasonStub{
					{SeasonNumber: 1, EpisodeCount: 2},
					{SeasonNumber: 2, EpisodeCount: 2},
				},
			},
		},
		seasons: map[string]*metadata.TVSeason{
			"s1": {
				SeasonNumber: 1,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 1, EpisodeNumber: 1, Name: "Good News About Hell", AirDate: "2022-02-18"},
					{SeasonNumber: 1, EpisodeNumber: 2, Name: "Half Loop", AirDate: "2022-02-18"},
				},
			},
			"s2": {
				SeasonNumber: 2,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 2, EpisodeNumber: 1, Name: "Hello, Ms. Cobel", AirDate: "2025-01-17"},
					{SeasonNumber: 2, EpisodeNumber: 2, Name: "Goodbye, Mrs. Selvig", AirDate: "2025-01-24"},
				},
			},
		},
	}

	if _, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{}); err != nil {
		t.Fatalf("Sync #1: %v", err)
	}

	checkSeasonMonitored := func(season int, want int) {
		t.Helper()
		rows, err := dbm.Main.QueryContext(ctx, "SELECT episode_number, monitored FROM episodes WHERE title_id = ? AND season_number = ?", sr.ID, season)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var ep, mon int
			if err := rows.Scan(&ep, &mon); err != nil {
				t.Fatal(err)
			}
			count++
			if mon != want {
				t.Fatalf("S%02dE%02d monitored = %d, want %d", season, ep, mon, want)
			}
		}
		if count == 0 {
			t.Fatalf("no episodes found for season %d", season)
		}
	}

	checkSeasonMonitored(1, 1)
	checkSeasonMonitored(2, 0)

	// Simulate pilot prefetch unlocking Season 2 and adding a newly announced episode S02E03 on next sync.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO pilot_prefetch_state (title_id, season_number, triggered_by_ep_id, triggered_at) VALUES (?, 2, ?, '2026-01-01T00:00:00Z')", sr.ID, sr.Episodes[0].ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET monitored = 1 WHERE title_id = ? AND season_number = 2", sr.ID)
		return err
	}); err != nil {
		t.Fatalf("unlock season 2: %v", err)
	}

	src.seasons["s2"].Episodes = append(src.seasons["s2"].Episodes, metadata.TVEpisode{
		SeasonNumber:  2,
		EpisodeNumber: 3,
		Name:          "Who Is Alive?",
		AirDate:       "2025-01-31",
	})

	if _, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{}); err != nil {
		t.Fatalf("Sync #2: %v", err)
	}
	checkSeasonMonitored(2, 1)
}
