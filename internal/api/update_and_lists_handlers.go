package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/importlists"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/netguard"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/updatecheck"
)

type serverUpdateListsExt struct {
	mu          sync.Mutex
	checker     *updatecheck.Checker
	importLists *importlists.Service
}

var (
	serverExtMu  sync.Mutex
	serverExtMap = make(map[weak.Pointer[Server]]*serverUpdateListsExt)
)

func (s *Server) updateListsExt() *serverUpdateListsExt {
	wp := weak.Make(s)
	serverExtMu.Lock()
	defer serverExtMu.Unlock()
	if ext, ok := serverExtMap[wp]; ok {
		return ext
	}
	ext := &serverUpdateListsExt{}
	serverExtMap[wp] = ext
	runtime.AddCleanup(s, func(key weak.Pointer[Server]) {
		serverExtMu.Lock()
		delete(serverExtMap, key)
		serverExtMu.Unlock()
	}, wp)
	return ext
}

// UpdateChecker returns the server's zero-telemetry release version checker, initializing it lazily.
func (s *Server) UpdateChecker() *updatecheck.Checker {
	ext := s.updateListsExt()
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if ext.checker == nil {
		ext.checker = updatecheck.NewChecker(updatecheck.Options{
			CurrentVersion: config.Version,
			EnabledFunc:    updatecheck.EnabledFromDB(s.db),
			HTTPClient:     s.updateCheckHTTPClient(),
		})
	}
	return ext.checker
}

// updateCheckHTTPClient returns the public-only client for release checks, with every host it
// contacts, redirects included, listed in the Network Ledger.
func (s *Server) updateCheckHTTPClient() *http.Client {
	client := netguard.NewPublicHTTPClient(updatecheck.RequestTimeout, 3)
	if s.movies != nil {
		client.Transport = &ledgerTransport{ledger: s.movies, purpose: "Update check", next: client.Transport}
	}
	return client
}

type ledgerTransport struct {
	ledger  *movies.Service
	purpose string
	next    http.RoundTripper
}

func (t *ledgerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The entry is kept even when the request itself is cancelled or times out.
	_ = t.ledger.RecordOutboundHost(context.WithoutCancel(req.Context()), req.URL.Host, t.purpose)
	return t.next.RoundTrip(req)
}

// SetUpdateChecker overrides the server's version checker (used by tests or custom bootstrap wiring).
func (s *Server) SetUpdateChecker(c *updatecheck.Checker) {
	ext := s.updateListsExt()
	ext.mu.Lock()
	ext.checker = c
	ext.mu.Unlock()
}

// ImportLists returns the server's SSRF-hardened external watchlist/RSS/JSON sync service.
func (s *Server) ImportLists() *importlists.Service {
	ext := s.updateListsExt()
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if ext.importLists == nil {
		svc := importlists.NewService(s.db, s.requests, newServerTMDBResolver(s))
		svc.SetGatesProvider(s.requestGates)
		svc.SetOnRequestSubmitted(func(ctx context.Context, res requests.SubmitResult) {
			created := res.Request
			if s.events != nil {
				_, _ = s.events.Publish(ctx, "request.created", map[string]any{
					"title": created.Title,
					"by":    created.RequestedBy,
				}, "request", strconv.FormatInt(created.ID, 10))
			}
			if res.AutoApproved {
				s.forwardApprovedRequestToApps(ctx, &created)
				if s.events != nil {
					_, _ = s.events.Publish(ctx, "request.approved", map[string]any{
						"title": created.Title,
						"by":    created.RequestedBy,
						"auto":  true,
					}, "request", strconv.FormatInt(created.ID, 10))
				}
			}
		})
		ext.importLists = svc
	}
	return ext.importLists
}

// SetImportLists overrides the server's import lists service (used by tests or custom bootstrap wiring).
func (s *Server) SetImportLists(svc *importlists.Service) {
	ext := s.updateListsExt()
	ext.mu.Lock()
	ext.importLists = svc
	ext.mu.Unlock()
}

// RunUpdateChecker starts the background 12-hour zero-telemetry update check loop.
func (s *Server) RunUpdateChecker(ctx context.Context) {
	s.UpdateChecker().Start(ctx)
}

// RunImportListsSync starts the background 5-minute import list polling loop.
func (s *Server) RunImportListsSync(ctx context.Context) {
	s.ImportLists().RunLoop(ctx)
}

// RegisterUpdateAndImportListRoutes registers all owner-only system update and import-list endpoints.
func (s *Server) RegisterUpdateAndImportListRoutes() {
	s.handleOwner("GET /api/v1/system/update-status", s.handleGetSystemUpdateStatus)
	s.handleOwner("POST /api/v1/system/update-check", s.handlePostSystemUpdateCheck)
	s.handleOwner("GET /api/v1/import-lists", s.handleListImportLists)
	s.handleOwner("POST /api/v1/import-lists", s.handleCreateImportList)
	s.handleOwner("PATCH /api/v1/import-lists/{id}", s.handleUpdateImportList)
	s.handleOwner("DELETE /api/v1/import-lists/{id}", s.handleDeleteImportList)
	s.handleOwner("POST /api/v1/import-lists/{id}/sync", s.handleSyncImportList)
}

func (s *Server) ensureOwnerCaller(w http.ResponseWriter, r *http.Request) bool {
	u, ok := mustUser(w, r)
	if !ok {
		return false
	}
	if !hasOwnerPrivilege(u) {
		writeError(w, http.StatusForbidden, "owner privileges required")
		return false
	}
	return true
}

// handleGetSystemUpdateStatus returns the cached zero-telemetry version check snapshot.
// Access: owner-only.
func (s *Server) handleGetSystemUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	st := s.UpdateChecker().Status(r.Context())
	writeJSON(w, http.StatusOK, st)
}

// handlePostSystemUpdateCheck triggers an immediate version check (rate-limited to once per 30s).
// Access: owner-only.
func (s *Server) handlePostSystemUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	st, err := s.UpdateChecker().CheckNow(r.Context())
	if err != nil {
		var rlErr *updatecheck.RateLimitError
		if errors.As(err, &rlErr) {
			waitSec := int(rlErr.RetryAfter.Round(time.Second) / time.Second)
			if waitSec < 1 {
				waitSec = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"detail": rlErr.Error(),
				"status": st,
			})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"detail": "Could not reach the release manifest right now.",
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleListImportLists returns all configured external watchlists/RSS/JSON lists with redacted URLs.
// Access: owner-only.
func (s *Server) handleListImportLists(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	lists, err := s.ImportLists().List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load import lists")
		return
	}
	writeJSON(w, http.StatusOK, lists)
}

// handleCreateImportList validates and stores a new external watchlist/RSS/JSON list.
// Access: owner-only.
func (s *Server) handleCreateImportList(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	var in importlists.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	created, err := s.ImportLists().Create(r.Context(), in)
	if err != nil {
		status, msg := mapImportListError(err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// handleUpdateImportList updates an existing external watchlist/RSS/JSON list.
// Access: owner-only.
func (s *Server) handleUpdateImportList(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	id, ok := parseImportListPathID(w, r)
	if !ok {
		return
	}
	var in importlists.UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	updated, err := s.ImportLists().Update(r.Context(), id, in)
	if err != nil {
		status, msg := mapImportListError(err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// handleDeleteImportList deletes an external watchlist/RSS/JSON list.
// Access: owner-only.
func (s *Server) handleDeleteImportList(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	id, ok := parseImportListPathID(w, r)
	if !ok {
		return
	}
	if err := s.ImportLists().Delete(r.Context(), id); err != nil {
		status, msg := mapImportListError(err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleSyncImportList runs an immediate sync of one import list.
// Access: owner-only.
func (s *Server) handleSyncImportList(w http.ResponseWriter, r *http.Request) {
	if !s.ensureOwnerCaller(w, r) {
		return
	}
	id, ok := parseImportListPathID(w, r)
	if !ok {
		return
	}
	res, err := s.ImportLists().SyncList(r.Context(), id)
	if err != nil {
		if errors.Is(err, importlists.ErrNotFound) {
			writeError(w, http.StatusNotFound, "import list not found")
			return
		}
		if errors.Is(err, importlists.ErrSyncInProgress) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if res.List.ID == 0 {
			writeError(w, http.StatusInternalServerError, "import list sync failed")
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"detail": err.Error(),
			"list":   res.List,
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func parseImportListPathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid import list id")
		return 0, false
	}
	return id, true
}

func mapImportListError(err error) (int, string) {
	switch {
	case errors.Is(err, importlists.ErrNotFound):
		return http.StatusNotFound, "import list not found"
	case errors.Is(err, importlists.ErrInvalidInput):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, importlists.ErrTooManyLists):
		return http.StatusConflict, err.Error()
	case errors.Is(err, importlists.ErrSyncInProgress):
		return http.StatusConflict, err.Error()
	default:
		return http.StatusInternalServerError, "import list operation failed"
	}
}

var strictIMDbIDRe = regexp.MustCompile(`^tt[0-9]{7,10}$`)

type serverTMDBResolver struct {
	srv        *Server
	findClient *http.Client
}

func newServerTMDBResolver(s *Server) importlists.TMDBResolver {
	return &serverTMDBResolver{
		srv:        s,
		findClient: netguard.NewPublicHTTPClient(10*time.Second, 0),
	}
}

func (r *serverTMDBResolver) LookupByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*importlists.ResolvedMedia, error) {
	if r.srv == nil || r.srv.meta == nil {
		return nil, nil
	}
	hit, err := r.srv.meta.LookupByID(ctx, mediaType, tmdbID)
	if err != nil || hit == nil || hit.TMDBID <= 0 || strings.TrimSpace(hit.Title) == "" {
		return nil, err
	}
	return &importlists.ResolvedMedia{
		TMDBID:    hit.TMDBID,
		MediaType: mediaType,
		Title:     hit.Title,
		Year:      hit.Year,
	}, nil
}

func (r *serverTMDBResolver) SearchByTitleYear(ctx context.Context, mediaType string, title string, year int) (*importlists.ResolvedMedia, error) {
	if r.srv == nil || r.srv.meta == nil {
		return nil, nil
	}
	var id int64
	var err error
	if mediaType == "tv" {
		id, err = r.srv.meta.ResolveTVID(ctx, title, year)
	} else {
		mediaType = "movie"
		id, err = r.srv.meta.ResolveMovieID(ctx, title, year)
	}
	if err != nil {
		if errors.Is(err, metadata.ErrTMDBNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if id <= 0 {
		return nil, nil
	}
	return r.LookupByTMDBID(ctx, mediaType, id)
}

func (r *serverTMDBResolver) FindByIMDbID(ctx context.Context, imdbID string, preferredMediaType string) (*importlists.ResolvedMedia, error) {
	imdbID = strings.TrimSpace(imdbID)
	if !strictIMDbIDRe.MatchString(imdbID) || r.srv == nil {
		return nil, nil
	}
	apiKey := r.srv.effectiveTrailerTMDBKey(ctx)
	if r.srv.movies != nil {
		_ = r.srv.movies.RecordOutboundHost(ctx, "api.themoviedb.org", "TMDB external ID lookup")
	}
	endpoint := "https://api.themoviedb.org/3/find/" + url.PathEscape(imdbID) +
		"?external_source=imdb_id&api_key=" + url.QueryEscape(apiKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.findClient.Do(req)
	if err != nil {
		// Never return raw transport error because *url.Error embeds the TMDB api_key query param.
		return nil, errors.New("TMDB external ID lookup failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return nil, nil
	}

	const maxTMDBBytes = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTMDBBytes+1))
	if err != nil || len(raw) > maxTMDBBytes {
		return nil, nil
	}
	var payload struct {
		MovieResults []struct {
			ID          int64  `json:"id"`
			Title       string `json:"title"`
			ReleaseDate string `json:"release_date"`
		} `json:"movie_results"`
		TVResults []struct {
			ID           int64  `json:"id"`
			Name         string `json:"name"`
			FirstAirDate string `json:"first_air_date"`
		} `json:"tv_results"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil
	}

	pickMovie := func() *importlists.ResolvedMedia {
		if len(payload.MovieResults) == 0 || payload.MovieResults[0].ID <= 0 {
			return nil
		}
		m := payload.MovieResults[0]
		yr := 0
		if len(m.ReleaseDate) >= 4 {
			yr, _ = strconv.Atoi(m.ReleaseDate[:4])
		}
		return &importlists.ResolvedMedia{
			TMDBID:    m.ID,
			MediaType: "movie",
			Title:     strings.TrimSpace(m.Title),
			Year:      yr,
		}
	}
	pickTV := func() *importlists.ResolvedMedia {
		if len(payload.TVResults) == 0 || payload.TVResults[0].ID <= 0 {
			return nil
		}
		tv := payload.TVResults[0]
		yr := 0
		if len(tv.FirstAirDate) >= 4 {
			yr, _ = strconv.Atoi(tv.FirstAirDate[:4])
		}
		return &importlists.ResolvedMedia{
			TMDBID:    tv.ID,
			MediaType: "tv",
			Title:     strings.TrimSpace(tv.Name),
			Year:      yr,
		}
	}

	if preferredMediaType == "tv" {
		if hit := pickTV(); hit != nil {
			return hit, nil
		}
		return pickMovie(), nil
	}
	if hit := pickMovie(); hit != nil {
		return hit, nil
	}
	return pickTV(), nil
}
