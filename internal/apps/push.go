package apps

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/requests"
)

const (
	forwardTimeout  = 90 * time.Second
	episodeListWait = 30 * time.Second
	episodeListPoll = 2 * time.Second
)

type ForwardRequestInput struct {
	MediaType string `json:"media_type"` // tv | movie
	Title     string `json:"title"`
	Year      int    `json:"year"`
	TMDBID    int64  `json:"tmdb_id"`
	// Targets limits a TV request to some seasons or episodes. Empty means the whole show.
	Targets []requests.RequestTarget `json:"targets,omitempty"`
}

type ForwardResult struct {
	AppID      int64  `json:"app_id"`
	AppName    string `json:"app_name"`
	AppType    string `json:"app_type"`
	OK         bool   `json:"ok"`
	Status     string `json:"status"` // added | already_exists | error
	ExternalID int64  `json:"external_id,omitempty"`
	Detail     string `json:"detail"`
}

type enabledAppCreds struct {
	ID      int64
	AppType string
	Name    string
	BaseURL string
	APIKey  string
}

func (s *Service) listEnabledByType(ctx context.Context, appTypes ...string) ([]enabledAppCreds, error) {
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT id, app_type, name, base_url, api_key FROM external_apps WHERE enabled = 1 ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	want := map[string]bool{}
	for _, t := range appTypes {
		want[strings.ToLower(strings.TrimSpace(t))] = true
	}
	out := []enabledAppCreds{}
	for rows.Next() {
		var c enabledAppCreds
		if err := rows.Scan(&c.ID, &c.AppType, &c.Name, &c.BaseURL, &c.APIKey); err != nil {
			return nil, err
		}
		c.APIKey = s.db.MustDecryptSecret("external_apps.api_key", c.APIKey)
		if len(want) == 0 || want[strings.ToLower(c.AppType)] {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

func (s *Service) arrDo(ctx context.Context, method, endpoint, apiKey string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rdr)
	if err != nil {
		return 0, nil, err
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := s.arrHTTP
	if hc == nil {
		hc = s.http
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, withoutAddress(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw, nil
}

// withoutAddress reduces a transport error to its reason, so logs never show where an app lives.
func withoutAddress(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return errors.New("timed out")
		}
		err = ue.Err
	}
	if errors.Is(err, errAppDialBlocked) {
		return errAppDialBlocked
	}
	var he x509.HostnameError
	if errors.As(err, &he) {
		return errors.New("the certificate does not match the app's address")
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		return errors.New(de.Err)
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return oe.Err
	}
	return err
}

// ForwardRequest pushes an approved TV or Movie request to all enabled connected Sonarr or Radarr instances.
// It finishes even when the caller goes away, but keeps any deadline the caller set.
func (s *Service) ForwardRequest(ctx context.Context, in ForwardRequestInput) []ForwardResult {
	targetType := "radarr"
	if strings.EqualFold(strings.TrimSpace(in.MediaType), "tv") {
		targetType = "sonarr"
	}
	deadline := time.Now().Add(forwardTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	ctx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()

	appsList, err := s.listEnabledByType(ctx, targetType)
	if err != nil {
		slog.Warn("approved request was not forwarded: could not read connected apps", "app_type", targetType, "title", in.Title, "error", err)
		return nil
	}
	if len(appsList) == 0 {
		return nil
	}
	results := make([]ForwardResult, 0, len(appsList))
	for _, app := range appsList {
		var res ForwardResult
		if targetType == "sonarr" {
			res = s.forwardToSonarr(ctx, app, in)
		} else {
			res = s.forwardToRadarr(ctx, app, in)
		}
		if !res.OK {
			slog.Warn("approved request was not forwarded", "app", app.Name, "title", in.Title, "detail", res.Detail)
		}
		results = append(results, res)
	}
	return results
}

func (s *Service) arrDefaults(ctx context.Context, app enabledAppCreds) (rootFolder string, profileID int, err error) {
	st, raw, err := s.arrDo(ctx, http.MethodGet, app.BaseURL+"/api/v3/rootfolder", app.APIKey, nil)
	if err != nil {
		return "", 0, fmt.Errorf("could not reach %s root folders: %v", app.Name, err)
	}
	if st < 200 || st >= 300 {
		return "", 0, fmt.Errorf("%s /api/v3/rootfolder returned HTTP %d", app.Name, st)
	}
	var folders []struct {
		Path       string `json:"path"`
		Accessible *bool  `json:"accessible"`
		FreeSpace  int64  `json:"freeSpace"`
	}
	if json.Unmarshal(raw, &folders) != nil || len(folders) == 0 {
		return "", 0, fmt.Errorf("%s has no root folder configured — add one in %s Settings → Media Management", app.Name, app.AppType)
	}
	// Prefer the first accessible root folder so an offline/unmounted drive at index 0 doesn't break forwarding.
	for _, f := range folders {
		p := strings.TrimSpace(f.Path)
		if p == "" {
			continue
		}
		if f.Accessible != nil && !*f.Accessible {
			continue
		}
		rootFolder = p
		break
	}
	if rootFolder == "" {
		for _, f := range folders {
			if p := strings.TrimSpace(f.Path); p != "" {
				rootFolder = p
				break
			}
		}
	}
	if rootFolder == "" {
		return "", 0, fmt.Errorf("%s has no root folder configured — add one in %s Settings → Media Management", app.Name, app.AppType)
	}

	st, raw, err = s.arrDo(ctx, http.MethodGet, app.BaseURL+"/api/v3/qualityprofile", app.APIKey, nil)
	if err != nil {
		return "", 0, fmt.Errorf("could not reach %s quality profiles: %v", app.Name, err)
	}
	if st < 200 || st >= 300 {
		return "", 0, fmt.Errorf("%s /api/v3/qualityprofile returned HTTP %d", app.Name, st)
	}
	var profiles []struct {
		ID int `json:"id"`
	}
	if json.Unmarshal(raw, &profiles) != nil || len(profiles) == 0 || profiles[0].ID <= 0 {
		return "", 0, fmt.Errorf("%s has no quality profile configured", app.Name)
	}
	return rootFolder, profiles[0].ID, nil
}

func extractArrValidationMsg(raw []byte) string {
	var arrErrs []struct {
		ErrorCode    string `json:"errorCode"`
		ErrorMessage string `json:"errorMessage"`
	}
	if json.Unmarshal(raw, &arrErrs) == nil && len(arrErrs) > 0 {
		if m := strings.TrimSpace(arrErrs[0].ErrorMessage); m != "" {
			return m
		}
		if c := strings.TrimSpace(arrErrs[0].ErrorCode); c != "" {
			return c
		}
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && strings.TrimSpace(obj.Message) != "" {
		return strings.TrimSpace(obj.Message)
	}
	return ""
}

func (s *Service) forwardToSonarr(ctx context.Context, app enabledAppCreds, in ForwardRequestInput) ForwardResult {
	res := ForwardResult{AppID: app.ID, AppName: app.Name, AppType: app.AppType, Status: "error"}
	rootFolder, profID, err := s.arrDefaults(ctx, app)
	if err != nil {
		res.Detail = err.Error()
		return res
	}

	// Lookup via tmdb:<id> first (Sonarr v4 native lookup), falling back to title query.
	terms := []string{}
	if in.TMDBID > 0 {
		terms = append(terms, fmt.Sprintf("tmdb:%d", in.TMDBID))
	}
	if strings.TrimSpace(in.Title) != "" {
		terms = append(terms, strings.TrimSpace(in.Title))
	}

	type lookupSeries struct {
		ID         int64  `json:"id"`
		Title      string `json:"title"`
		Year       int    `json:"year"`
		TVDBID     int64  `json:"tvdbId"`
		TMDBID     int64  `json:"tmdbId"`
		TitleSlug  string `json:"titleSlug"`
		SeriesType string `json:"seriesType"`
		Seasons    []struct {
			SeasonNumber int  `json:"seasonNumber"`
			Monitored    bool `json:"monitored"`
		} `json:"seasons"`
	}
	var chosen *lookupSeries
	for _, term := range terms {
		endpoint := app.BaseURL + "/api/v3/series/lookup?term=" + url.QueryEscape(term)
		st, raw, lerr := s.arrDo(ctx, http.MethodGet, endpoint, app.APIKey, nil)
		if lerr != nil || st < 200 || st >= 300 {
			continue
		}
		var hits []lookupSeries
		if json.Unmarshal(raw, &hits) != nil || len(hits) == 0 {
			continue
		}
		for i := range hits {
			if in.TMDBID > 0 && hits[i].TMDBID == in.TMDBID {
				chosen = &hits[i]
				break
			}
		}
		if chosen == nil {
			for i := range hits {
				if strings.EqualFold(strings.TrimSpace(hits[i].Title), strings.TrimSpace(in.Title)) && (in.Year == 0 || hits[i].Year == in.Year) && (in.TMDBID == 0 || hits[i].TMDBID == 0) {
					chosen = &hits[i]
					break
				}
			}
		}
		if chosen != nil {
			break
		}
	}
	if chosen == nil || chosen.TVDBID <= 0 {
		res.Detail = fmt.Sprintf("Could not resolve %q via Sonarr series lookup", in.Title)
		return res
	}
	scope := newSonarrScope(in.Targets)
	if chosen.ID > 0 && !scope.wholeShow() {
		res.ExternalID = chosen.ID
		if err := s.selectInExistingSeries(ctx, app, chosen.ID, scope); err != nil {
			res.Detail = fmt.Sprintf("%s is in %s but the request was not passed on: %v", chosen.Title, app.Name, err)
			return res
		}
		res.OK = true
		res.Status = "already_exists"
		res.Detail = fmt.Sprintf("%s already exists in %s; searching for the requested seasons or episodes", chosen.Title, app.Name)
		return res
	}
	if chosen.ID > 0 {
		res.OK = true
		res.Status = "already_exists"
		res.ExternalID = chosen.ID
		res.Detail = fmt.Sprintf("%s already exists in %s (id=%d)", chosen.Title, app.Name, chosen.ID)
		return res
	}

	seasons := make([]map[string]any, 0, len(chosen.Seasons))
	known := map[int]bool{}
	for _, sn := range chosen.Seasons {
		known[sn.SeasonNumber] = true
		monitored := sn.SeasonNumber > 0
		if !scope.wholeShow() {
			monitored = scope.seasons[sn.SeasonNumber]
		}
		seasons = append(seasons, map[string]any{
			"seasonNumber": sn.SeasonNumber,
			"monitored":    monitored,
		})
	}
	if n, ok := scope.missingSeason(known); ok {
		res.Detail = fmt.Sprintf("%s does not list season %d of %s", app.Name, n, chosen.Title)
		return res
	}
	seriesType := chosen.SeriesType
	if seriesType == "" {
		seriesType = "standard"
	}
	payload := map[string]any{
		"tvdbId":           chosen.TVDBID,
		"title":            chosen.Title,
		"titleSlug":        chosen.TitleSlug,
		"qualityProfileId": profID,
		"rootFolderPath":   rootFolder,
		"monitored":        true,
		"seasonFolder":     true,
		"seriesType":       seriesType,
		"seasons":          seasons,
	}
	switch {
	case scope.wholeShow():
		payload["addOptions"] = map[string]any{"monitor": "all", "searchForMissingEpisodes": true}
	case len(scope.episodes) == 0:
		// A "monitor" option would override the season flags.
		payload["monitorNewItems"] = "none"
		payload["addOptions"] = map[string]any{"searchForMissingEpisodes": true}
	default:
		payload["monitorNewItems"] = "none"
	}

	st, raw, err := s.arrDo(ctx, http.MethodPost, app.BaseURL+"/api/v3/series", app.APIKey, payload)
	if err != nil {
		res.Detail = fmt.Sprintf("Failed to add series to %s: %v", app.Name, err)
		return res
	}
	if st >= 200 && st < 300 {
		var created struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		}
		_ = json.Unmarshal(raw, &created)
		res.ExternalID = created.ID
		if len(scope.episodes) > 0 {
			if err := s.searchScope(ctx, app, created.ID, scope); err != nil {
				res.Detail = fmt.Sprintf("Added %s to %s but the requested episodes were not searched: %v", firstNonEmpty(created.Title, chosen.Title), app.Name, err)
				return res
			}
		}
		res.OK = true
		res.Status = "added"
		res.Detail = fmt.Sprintf("Added %s to %s (search triggered)", firstNonEmpty(created.Title, chosen.Title), app.Name)
		return res
	}
	lowBody := strings.ToLower(string(raw))
	if st == http.StatusBadRequest && (strings.Contains(lowBody, "already been added") || strings.Contains(lowBody, "seriesexistsvalidator")) {
		if !scope.wholeShow() {
			res.Detail = fmt.Sprintf("%s already exists in %s but the requested seasons or episodes could not be selected", chosen.Title, app.Name)
			return res
		}
		res.OK = true
		res.Status = "already_exists"
		res.Detail = fmt.Sprintf("%s already exists in %s", chosen.Title, app.Name)
		return res
	}
	msg := extractArrValidationMsg(raw)
	if msg != "" {
		res.Detail = fmt.Sprintf("%s rejected series (HTTP %d): %s", app.Name, st, msg)
	} else {
		res.Detail = fmt.Sprintf("%s rejected series (HTTP %d)", app.Name, st)
	}
	return res
}

type episodeKey struct{ season, episode int }

// sonarrScope holds the requested seasons and the requested single episodes outside those seasons.
type sonarrScope struct {
	seasons  map[int]bool
	episodes map[episodeKey]bool
}

func newSonarrScope(targets []requests.RequestTarget) sonarrScope {
	sc := sonarrScope{seasons: map[int]bool{}, episodes: map[episodeKey]bool{}}
	for _, t := range targets {
		switch t.Scope {
		case "season":
			sc.seasons[t.SeasonNumber] = true
		case "episode":
			sc.episodes[episodeKey{t.SeasonNumber, t.EpisodeNumber}] = true
		default:
			return sonarrScope{}
		}
	}
	for k := range sc.episodes {
		if sc.seasons[k.season] {
			delete(sc.episodes, k)
		}
	}
	return sc
}

func (sc sonarrScope) wholeShow() bool { return len(sc.seasons) == 0 && len(sc.episodes) == 0 }

func (sc sonarrScope) missingSeason(known map[int]bool) (int, bool) {
	for n := range sc.seasons {
		if !known[n] {
			return n, true
		}
	}
	for k := range sc.episodes {
		if !known[k.season] {
			return k.season, true
		}
	}
	return 0, false
}

func (s *Service) arrSend(ctx context.Context, app enabledAppCreds, method, path string, body any) ([]byte, error) {
	st, raw, err := s.arrDo(ctx, method, app.BaseURL+path, app.APIKey, body)
	if err != nil {
		return nil, err
	}
	if st < 200 || st >= 300 {
		if msg := extractArrValidationMsg(raw); msg != "" {
			return nil, fmt.Errorf("HTTP %d: %s", st, msg)
		}
		return nil, fmt.Errorf("HTTP %d", st)
	}
	return raw, nil
}

// selectInExistingSeries turns on only the requested seasons or episodes and searches for them.
func (s *Service) selectInExistingSeries(ctx context.Context, app enabledAppCreds, seriesID int64, scope sonarrScope) error {
	path := fmt.Sprintf("/api/v3/series/%d", seriesID)
	raw, err := s.arrSend(ctx, app, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var series map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&series); err != nil {
		return errors.New("the show could not be read")
	}
	// Switching a paused show back on could start downloads nobody asked for.
	if on, _ := series["monitored"].(bool); !on {
		return errors.New("the show is not monitored there")
	}
	known := map[int]bool{}
	changed := false
	list, _ := series["seasons"].([]any)
	for _, item := range list {
		season, _ := item.(map[string]any)
		num, _ := season["seasonNumber"].(json.Number)
		n, err := strconv.Atoi(num.String())
		if err != nil {
			continue
		}
		known[n] = true
		if on, _ := season["monitored"].(bool); !on && scope.seasons[n] {
			season["monitored"] = true
			changed = true
		}
	}
	if n, ok := scope.missingSeason(known); ok {
		return fmt.Errorf("season %d is not listed there", n)
	}
	if changed {
		if _, err := s.arrSend(ctx, app, http.MethodPut, path, series); err != nil {
			return err
		}
	}
	return s.searchScope(ctx, app, seriesID, scope)
}

func (s *Service) searchScope(ctx context.Context, app enabledAppCreds, seriesID int64, scope sonarrScope) error {
	if seriesID <= 0 {
		return errors.New("the show has no id")
	}
	if len(scope.episodes) > 0 {
		ids, err := s.waitForEpisodes(ctx, app, seriesID, scope.episodes)
		if err != nil {
			return err
		}
		if _, err := s.arrSend(ctx, app, http.MethodPut, "/api/v3/episode/monitor", map[string]any{"episodeIds": ids, "monitored": true}); err != nil {
			return err
		}
		if _, err := s.arrSend(ctx, app, http.MethodPost, "/api/v3/command", map[string]any{"name": "EpisodeSearch", "episodeIds": ids}); err != nil {
			return err
		}
	}
	for n := range scope.seasons {
		if _, err := s.arrSend(ctx, app, http.MethodPost, "/api/v3/command", map[string]any{"name": "SeasonSearch", "seriesId": seriesID, "seasonNumber": n}); err != nil {
			return err
		}
	}
	return nil
}

// waitForEpisodes returns the ids of the wanted episodes. A show that was just added has no episodes until Sonarr has loaded them.
func (s *Service) waitForEpisodes(ctx context.Context, app enabledAppCreds, seriesID int64, want map[episodeKey]bool) ([]int64, error) {
	ctx, cancel := context.WithTimeout(ctx, episodeListWait)
	defer cancel()
	for {
		raw, err := s.arrSend(ctx, app, http.MethodGet, fmt.Sprintf("/api/v3/episode?seriesId=%d", seriesID), nil)
		if err != nil {
			return nil, err
		}
		var list []struct {
			ID            int64 `json:"id"`
			SeasonNumber  int   `json:"seasonNumber"`
			EpisodeNumber int   `json:"episodeNumber"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, errors.New("the episode list could not be read")
		}
		ids := []int64{}
		for _, ep := range list {
			if ep.ID > 0 && want[episodeKey{ep.SeasonNumber, ep.EpisodeNumber}] {
				ids = append(ids, ep.ID)
			}
		}
		if len(ids) == len(want) {
			return ids, nil
		}
		if len(list) > 0 {
			return nil, errors.New("a requested episode is not listed there")
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("the episode list is not ready yet")
		case <-time.After(episodeListPoll):
		}
	}
}

func (s *Service) forwardToRadarr(ctx context.Context, app enabledAppCreds, in ForwardRequestInput) ForwardResult {
	res := ForwardResult{AppID: app.ID, AppName: app.Name, AppType: app.AppType, Status: "error"}
	rootFolder, profID, err := s.arrDefaults(ctx, app)
	if err != nil {
		res.Detail = err.Error()
		return res
	}

	type lookupMovie struct {
		ID        int64  `json:"id"`
		Title     string `json:"title"`
		Year      int    `json:"year"`
		TMDBID    int64  `json:"tmdbId"`
		TitleSlug string `json:"titleSlug"`
	}
	var chosen *lookupMovie
	if in.TMDBID > 0 {
		ep := app.BaseURL + "/api/v3/movie/lookup/tmdb?tmdbId=" + strconv.FormatInt(in.TMDBID, 10)
		if st, raw, lerr := s.arrDo(ctx, http.MethodGet, ep, app.APIKey, nil); lerr == nil && st >= 200 && st < 300 {
			var m lookupMovie
			if json.Unmarshal(raw, &m) == nil && m.TMDBID > 0 {
				chosen = &m
			}
		}
	}
	if chosen == nil && strings.TrimSpace(in.Title) != "" {
		ep := app.BaseURL + "/api/v3/movie/lookup?term=" + url.QueryEscape(strings.TrimSpace(in.Title))
		if st, raw, lerr := s.arrDo(ctx, http.MethodGet, ep, app.APIKey, nil); lerr == nil && st >= 200 && st < 300 {
			var hits []lookupMovie
			if json.Unmarshal(raw, &hits) == nil && len(hits) > 0 {
				for i := range hits {
					if in.TMDBID > 0 && hits[i].TMDBID == in.TMDBID {
						chosen = &hits[i]
						break
					}
				}
				if chosen == nil {
					for i := range hits {
						if strings.EqualFold(strings.TrimSpace(hits[i].Title), strings.TrimSpace(in.Title)) && (in.Year == 0 || hits[i].Year == in.Year) && (in.TMDBID == 0 || hits[i].TMDBID == 0) {
							chosen = &hits[i]
							break
						}
					}
				}
			}
		}
	}
	if chosen == nil || chosen.TMDBID <= 0 {
		res.Detail = fmt.Sprintf("Could not resolve %q via Radarr movie lookup", in.Title)
		return res
	}
	if chosen.ID > 0 {
		res.OK = true
		res.Status = "already_exists"
		res.ExternalID = chosen.ID
		res.Detail = fmt.Sprintf("%s already exists in %s (id=%d)", chosen.Title, app.Name, chosen.ID)
		return res
	}

	payload := map[string]any{
		"tmdbId":           chosen.TMDBID,
		"title":            chosen.Title,
		"titleSlug":        chosen.TitleSlug,
		"year":             chosen.Year,
		"qualityProfileId": profID,
		"rootFolderPath":   rootFolder,
		"monitored":        true,
		"addOptions": map[string]any{
			"searchForMovie": true,
		},
	}
	st, raw, err := s.arrDo(ctx, http.MethodPost, app.BaseURL+"/api/v3/movie", app.APIKey, payload)
	if err != nil {
		res.Detail = fmt.Sprintf("Failed to add movie to %s: %v", app.Name, err)
		return res
	}
	if st >= 200 && st < 300 {
		var created struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		}
		_ = json.Unmarshal(raw, &created)
		res.OK = true
		res.Status = "added"
		res.ExternalID = created.ID
		res.Detail = fmt.Sprintf("Added %s to %s (search triggered)", firstNonEmpty(created.Title, chosen.Title), app.Name)
		return res
	}
	lowBody := strings.ToLower(string(raw))
	if st == http.StatusBadRequest && (strings.Contains(lowBody, "already been added") || strings.Contains(lowBody, "movieexistsvalidator")) {
		res.OK = true
		res.Status = "already_exists"
		res.Detail = fmt.Sprintf("%s already exists in %s", chosen.Title, app.Name)
		return res
	}
	msg := extractArrValidationMsg(raw)
	if msg != "" {
		res.Detail = fmt.Sprintf("%s rejected movie (HTTP %d): %s", app.Name, st, msg)
	} else {
		res.Detail = fmt.Sprintf("%s rejected movie (HTTP %d)", app.Name, st)
	}
	return res
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}
