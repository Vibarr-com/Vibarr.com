package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	appBackoffBase = 30 * time.Second
	appBackoffMax  = 5 * time.Minute
)

func (s *Service) now() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

// HasEnabledQueueApps reports whether at least one enabled Sonarr or Radarr instance is configured,
// allowing callers to skip queue polling completely when running standalone.
func (s *Service) HasEnabledQueueApps(ctx context.Context) bool {
	if s == nil || s.db == nil {
		return false
	}
	var cnt int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM external_apps WHERE enabled = 1 AND app_type IN ('sonarr', 'radarr')",
	).Scan(&cnt)
	return err == nil && cnt > 0
}

// ResetPollBackoff clears any error cooldown for an app instance (e.g. after editing or testing it).
func (s *Service) ResetPollBackoff(appID int64) {
	if s == nil {
		return
	}
	s.pollMu.Lock()
	if s.appBackoff != nil {
		delete(s.appBackoff, appID)
	}
	s.pollMu.Unlock()
}

func (s *Service) checkBackoff(appID int64) (time.Duration, string, bool) {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	if s.appBackoff == nil {
		return 0, "", false
	}
	st := s.appBackoff[appID]
	if st == nil || st.backoffUntil.IsZero() {
		return 0, "", false
	}
	rem := st.backoffUntil.Sub(s.now())
	if rem <= 0 {
		return 0, "", false
	}
	return rem, st.lastErr, true
}

func (s *Service) recordPollSuccess(appID int64) {
	s.pollMu.Lock()
	if s.appBackoff != nil {
		delete(s.appBackoff, appID)
	}
	s.pollMu.Unlock()
}

func (s *Service) recordPollFailure(appID int64, errMsg string) time.Duration {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	if s.appBackoff == nil {
		s.appBackoff = map[int64]*appPollBackoff{}
	}
	st := s.appBackoff[appID]
	if st == nil {
		st = &appPollBackoff{}
		s.appBackoff[appID] = st
	}
	st.consecutiveFails++
	st.lastErr = errMsg
	shift := st.consecutiveFails - 1
	if shift > 4 {
		shift = 4
	}
	delay := appBackoffBase << shift
	if delay > appBackoffMax {
		delay = appBackoffMax
	}
	st.backoffUntil = s.now().Add(delay)
	return delay
}

// AppQueueItem captures what an external Sonarr or Radarr instance sees in its /api/v3/queue,
// including downloadId so Vibarr can cross-correlate it against SABnzbd, NZBGet, qBittorrent, or Transmission.
type AppQueueItem struct {
	AppID               int64    `json:"app_id"`
	AppName             string   `json:"app_name"`
	AppType             string   `json:"app_type"` // sonarr | radarr
	QueueID             int64    `json:"queue_id"`
	DownloadID          string   `json:"download_id"`
	TMDBID              int64    `json:"tmdb_id,omitempty"`
	Year                int      `json:"year,omitempty"`
	Title               string   `json:"title"`
	MediaTitle          string   `json:"media_title,omitempty"`
	Season              int      `json:"season,omitempty"`
	Episode             int      `json:"episode,omitempty"`
	Protocol            string   `json:"protocol"`
	DownloadClient      string   `json:"download_client"`
	Status              string   `json:"status"`
	TrackedStatus       string   `json:"tracked_status"` // ok | warning | error
	TrackedState        string   `json:"tracked_state"`  // downloading | importPending | importing | failedPending | ...
	StatusMessages      []string `json:"status_messages,omitempty"`
	SizeMB              float64  `json:"size_mb"`
	RemainingMB         float64  `json:"remaining_mb"`
	ProgressPct         float64  `json:"progress_pct"`
	TimeLeft            string   `json:"time_left,omitempty"`
	DownloaderMatched   bool     `json:"downloader_matched"`
	DownloaderClient    string   `json:"downloader_client,omitempty"`
	DownloaderState     string   `json:"downloader_state,omitempty"`
	DownloaderSpeedKBps float64  `json:"downloader_speed_kbps,omitempty"`
}

// PollQueues queries /api/v3/queue across all enabled Sonarr and Radarr instances in parallel,
// applying per-instance exponential backoff (30s -> 60s -> 120s -> 300s) after errors so a busy
// or offline Sonarr/Radarr instance is never hammered.
func (s *Service) PollQueues(ctx context.Context) ([]AppQueueItem, []string) {
	list, err := s.listEnabledByType(ctx, "sonarr", "radarr")
	if err != nil {
		return []AppQueueItem{}, []string{err.Error()}
	}
	if len(list) == 0 {
		return []AppQueueItem{}, []string{}
	}

	type res struct {
		items []AppQueueItem
		err   string
	}
	results := make([]res, len(list))
	var wg sync.WaitGroup
	for i, app := range list {
		if rem, lastErr, cooling := s.checkBackoff(app.ID); cooling {
			secs := int(rem.Round(time.Second) / time.Second)
			if secs < 1 {
				secs = 1
			}
			results[i].err = fmt.Sprintf("%s: backing off %ds after error (%s)", app.Name, secs, lastErr)
			continue
		}
		wg.Add(1)
		go func(idx int, a enabledAppCreds) {
			defer wg.Done()
			items, total, qerr := s.pollOneAppQueue(ctx, a)
			if qerr != nil {
				s.recordPollFailure(a.ID, qerr.Error())
				results[idx].err = fmt.Sprintf("%s: %s", a.Name, qerr.Error())
			} else {
				s.recordPollSuccess(a.ID)
				results[idx].items = items
				if total > len(items) {
					results[idx].err = fmt.Sprintf("%s: showing the first %d of %d queue items", a.Name, len(items), total)
				}
			}
		}(i, app)
	}
	wg.Wait()

	out := []AppQueueItem{}
	errs := []string{}
	for _, r := range results {
		if r.err != "" {
			errs = append(errs, r.err)
		}
		out = append(out, r.items...)
	}
	return out, errs
}

// pollOneAppQueue returns the queue items it read and how many the app says it has.
func (s *Service) pollOneAppQueue(ctx context.Context, app enabledAppCreds) ([]AppQueueItem, int, error) {
	const (
		pageSize = 100
		maxPages = 10 // one record per episode, so a few season packs run to hundreds
	)
	type queueRecord struct {
		ID                    int64   `json:"id"`
		DownloadID            string  `json:"downloadId"`
		Title                 string  `json:"title"`
		Protocol              string  `json:"protocol"`
		DownloadClient        string  `json:"downloadClient"`
		Status                string  `json:"status"`
		TrackedDownloadStatus string  `json:"trackedDownloadStatus"`
		TrackedDownloadState  string  `json:"trackedDownloadState"`
		Size                  float64 `json:"size"`
		SizeLeft              float64 `json:"sizeleft"`
		TimeLeft              string  `json:"timeleft"`
		SeasonNumber          int     `json:"seasonNumber"`
		Series                *struct {
			Title  string `json:"title"`
			Year   int    `json:"year"`
			TMDBID int64  `json:"tmdbId"`
		} `json:"series"`
		Episode *struct {
			SeasonNumber  int `json:"seasonNumber"`
			EpisodeNumber int `json:"episodeNumber"`
		} `json:"episode"`
		Movie *struct {
			Title  string `json:"title"`
			Year   int    `json:"year"`
			TMDBID int64  `json:"tmdbId"`
		} `json:"movie"`
		StatusMessages []struct {
			Title    string   `json:"title"`
			Messages []string `json:"messages"`
		} `json:"statusMessages"`
	}

	var allRecords []queueRecord
	total := 0
	for page := 1; page <= maxPages; page++ {
		ep := fmt.Sprintf("%s/api/v3/queue?page=%d&pageSize=%d&includeUnknownSeriesItems=true&includeSeries=true&includeEpisode=true", app.BaseURL, page, pageSize)
		if app.AppType == "radarr" {
			ep = fmt.Sprintf("%s/api/v3/queue?page=%d&pageSize=%d&includeUnknownMovieItems=true&includeMovie=true", app.BaseURL, page, pageSize)
		}
		st, raw, err := s.arrDo(ctx, http.MethodGet, ep, app.APIKey, nil)
		if err != nil {
			if page == 1 {
				return nil, 0, err
			}
			break
		}
		if st < 200 || st >= 300 {
			if page == 1 {
				return nil, 0, fmt.Errorf("HTTP %d from %s queue", st, app.AppType)
			}
			break
		}
		var payload struct {
			TotalRecords int           `json:"totalRecords"`
			Records      []queueRecord `json:"records"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			if page == 1 {
				return nil, 0, fmt.Errorf("invalid %s queue JSON", app.AppType)
			}
			break
		}
		total = payload.TotalRecords
		allRecords = append(allRecords, payload.Records...)
		if len(payload.Records) < pageSize || payload.TotalRecords <= len(allRecords) {
			break
		}
	}

	out := make([]AppQueueItem, 0, len(allRecords))
	for _, rec := range allRecords {
		pct := 0.0
		if rec.Size > 0 {
			pct = ((rec.Size - rec.SizeLeft) / rec.Size) * 100.0
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
		}
		mediaTitle := ""
		var tmdbID int64
		year := 0
		season := rec.SeasonNumber
		episode := 0
		if rec.Series != nil {
			mediaTitle = strings.TrimSpace(rec.Series.Title)
			tmdbID = rec.Series.TMDBID
			year = rec.Series.Year
		}
		if rec.Episode != nil {
			if rec.Episode.SeasonNumber > 0 {
				season = rec.Episode.SeasonNumber
			}
			episode = rec.Episode.EpisodeNumber
		}
		if rec.Movie != nil {
			if mediaTitle == "" {
				mediaTitle = strings.TrimSpace(rec.Movie.Title)
			}
			if tmdbID == 0 {
				tmdbID = rec.Movie.TMDBID
			}
			if year == 0 {
				year = rec.Movie.Year
			}
		}
		var msgs []string
		for _, sm := range rec.StatusMessages {
			if len(sm.Messages) > 0 {
				for _, m := range sm.Messages {
					if t := strings.TrimSpace(m); t != "" {
						msgs = append(msgs, t)
					}
				}
			} else if t := strings.TrimSpace(sm.Title); t != "" {
				msgs = append(msgs, t)
			}
		}
		out = append(out, AppQueueItem{
			AppID:          app.ID,
			AppName:        app.Name,
			AppType:        app.AppType,
			QueueID:        rec.ID,
			DownloadID:     strings.TrimSpace(rec.DownloadID),
			TMDBID:         tmdbID,
			Year:           year,
			Title:          strings.TrimSpace(rec.Title),
			MediaTitle:     mediaTitle,
			Season:         season,
			Episode:        episode,
			Protocol:       strings.ToLower(strings.TrimSpace(rec.Protocol)),
			DownloadClient: strings.TrimSpace(rec.DownloadClient),
			Status:         strings.ToLower(strings.TrimSpace(rec.Status)),
			TrackedStatus:  strings.ToLower(strings.TrimSpace(rec.TrackedDownloadStatus)),
			TrackedState:   strings.TrimSpace(rec.TrackedDownloadState),
			StatusMessages: msgs,
			SizeMB:         rec.Size / (1024 * 1024),
			RemainingMB:    rec.SizeLeft / (1024 * 1024),
			ProgressPct:    pct,
			TimeLeft:       strings.TrimSpace(rec.TimeLeft),
		})
	}
	return out, total, nil
}
