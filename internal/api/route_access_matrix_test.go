package api_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// routePolicy says who may call every registered route, with default settings and an empty JSON
// body. "user:XXXX" lists, for kid, member, member API key and owner write-scope API key, whether
// the call is let through (P) or refused (D). An owner read-only key is refused on every write.
// Adding a route without a line here fails TestRouteAccessMatrix.
var routePolicy = map[string]string{
	"DELETE /api/v1/activity/history":                       "owner",
	"DELETE /api/v1/apps/{id}":                              "owner",
	"DELETE /api/v1/auth/api-keys/{prefix}":                 "owner",
	"DELETE /api/v1/auth/household/enroll":                  "owner",
	"DELETE /api/v1/auth/passkeys/{id}":                     "user:DPDD",
	"DELETE /api/v1/blacklist/{id}":                         "user:DDDD",
	"DELETE /api/v1/blocklist/{id}":                         "owner",
	"DELETE /api/v1/channels/{id}":                          "owner",
	"DELETE /api/v1/cleanup/duplicates/ignore/{id}":         "owner",
	"DELETE /api/v1/cleanup/rules/{id}":                     "owner",
	"DELETE /api/v1/cleanup/trash/{id}":                     "owner",
	"DELETE /api/v1/connect/devices/{id}":                   "user:DPDD",
	"DELETE /api/v1/decision/profiles/{id}":                 "owner",
	"DELETE /api/v1/download-clients/{id}":                  "owner",
	"DELETE /api/v1/downloads/torrent/{hash}":               "owner",
	"DELETE /api/v1/exchange/downloads/{id}":                "owner",
	"DELETE /api/v1/exchange/passes/{id}":                   "owner",
	"DELETE /api/v1/exchange/peers/{id}":                    "owner",
	"DELETE /api/v1/import-lists/{id}":                      "owner",
	"DELETE /api/v1/indexers/{id}":                          "owner",
	"DELETE /api/v1/iptv/epg/{id}":                          "owner",
	"DELETE /api/v1/iptv/export/tokens/{id}":                "owner",
	"DELETE /api/v1/iptv/logical/{id}":                      "owner",
	"DELETE /api/v1/iptv/playlists/{id}":                    "owner",
	"DELETE /api/v1/issues/{id}":                            "owner",
	"DELETE /api/v1/library/roots/{id}":                     "owner",
	"DELETE /api/v1/media/presets/{id}":                     "owner",
	"DELETE /api/v1/movies/{id}":                            "owner",
	"DELETE /api/v1/movies/{id}/slots/{slotId}":             "owner",
	"DELETE /api/v1/ondemand/sessions/{id}":                 "user:PPPP",
	"DELETE /api/v1/ondemand/sources/{id}":                  "owner",
	"DELETE /api/v1/player/hls/{id}":                        "user:PPPP",
	"DELETE /api/v1/player/progress":                        "user:PPPP",
	"DELETE /api/v1/player/subtitles/uploaded/{id}":         "user:PPPP",
	"DELETE /api/v1/playlists/{id}":                         "user:PPPP",
	"DELETE /api/v1/playlists/{id}/items/{itemId}":          "user:PPPP",
	"DELETE /api/v1/queue-guard/strikes/{id}":               "owner",
	"DELETE /api/v1/sports-events/{id}":                     "owner",
	"DELETE /api/v1/tv/{id}":                                "owner",
	"DELETE /api/v1/users/invites/{id}":                     "owner",
	"DELETE /api/v1/users/{id}":                             "owner",
	"DELETE /api/v1/users/{id}/allowlist/{entryId}":         "owner",
	"DELETE /api/v1/users/{id}/title-allowlist/{titleId}":   "owner",
	"DELETE /api/v1/watch-stats/history":                    "owner",
	"DELETE /api/v1/watch/v1/hls/{id}":                      "device",
	"DELETE /api/v1/watchlist/{mediaType}/{tmdbId}":         "user:PPPP",
	"DELETE /api/v1/webhooks/{id}":                          "owner",
	"GET /manifest.webmanifest":                             "public",
	"HEAD /manifest.webmanifest":                            "public",
	"GET /api/v1/backups/mirror":                            "owner",
	"PUT /api/v1/backups/mirror":                            "owner",
	"POST /api/v1/backups/mirror/run":                       "owner",
	"GET /api/v1/cleanup/duplicates":                        "owner",
	"POST /api/v1/cleanup/duplicates/ignore":                "owner",
	"POST /api/v1/cleanup/duplicates/trash":                 "owner",
	"GET /api/v1/collections":                               "user:PPPP",
	"GET /api/v1/collections/{collectionId}":                "user:PPPP",
	"GET /api/v1/diagnostics/support-bundle/preview":        "owner",
	"POST /api/v1/diagnostics/support-bundle":               "owner",
	"GET /api/v1/discover/movie/{tmdbId}/trailer":           "user:DPPP",
	"GET /api/v1/discover/tv/{tmdbId}/trailer":              "user:DPPP",
	"GET /api/v1/downloads/cinema-priority":                 "owner",
	"PUT /api/v1/downloads/cinema-priority":                 "owner",
	"GET /api/v1/import-lists":                              "owner",
	"POST /api/v1/import-lists":                             "owner",
	"PATCH /api/v1/import-lists/{id}":                       "owner",
	"POST /api/v1/import-lists/{id}/sync":                   "owner",
	"GET /api/v1/indexers/leaderboard":                      "owner",
	"POST /api/v1/media/gpus/benchmark":                     "owner",
	"POST /api/v1/player/external-link":                     "user:PPPP",
	"GET /api/v1/player/external-stream":                    "token",
	"HEAD /api/v1/player/external-stream":                   "token",
	"OPTIONS /api/v1/player/external-stream":                "preflight",
	"GET /api/v1/player/external-playlist.m3u":              "token",
	"HEAD /api/v1/player/external-playlist.m3u":             "token",
	"GET /api/v1/player/iptv/dvr":                           "user:DDDD",
	"POST /api/v1/player/iptv/dvr/start":                    "user:DDDD",
	"POST /api/v1/player/iptv/dvr/{id}/stop":                "user:DDDD",
	"POST /api/v1/player/iptv/multiview/prepare":            "user:DDDD",
	"GET /api/v1/player/subtitles/uploaded":                 "user:PPPP",
	"GET /api/v1/player/subtitles/uploaded/{id}":            "user:PPPP",
	"POST /api/v1/player/subtitles/upload":                  "user:PPPP",
	"GET /api/v1/playlists":                                 "user:PPPP",
	"POST /api/v1/playlists":                                "user:PPPP",
	"GET /api/v1/playlists/{id}":                            "user:PPPP",
	"PATCH /api/v1/playlists/{id}":                          "user:PPPP",
	"POST /api/v1/playlists/{id}/items":                     "user:PPPP",
	"GET /api/v1/system/launch-readiness":                   "owner",
	"GET /api/v1/system/remote-access":                      "owner",
	"POST /api/v1/system/remote-access":                     "owner",
	"GET /api/v1/remote-check/{marker}":                     "public",
	"POST /api/v1/remote-check/{marker}":                    "public",
	"GET /api/v1/system/update-status":                      "owner",
	"POST /api/v1/system/update-check":                      "owner",
	"PATCH /api/v1/titles/{id}/monitor-mode":                "owner",
	"GET /api/v1/activity/history":                          "owner",
	"GET /api/v1/activity/history/export":                   "owner",
	"GET /api/v1/activity/history/types":                    "owner",
	"GET /api/v1/activity/history/{id}":                     "owner",
	"GET /api/v1/apps":                                      "owner",
	"GET /api/v1/apps/queue":                                "owner",
	"GET /api/v1/auth/api-keys":                             "owner",
	"GET /api/v1/auth/backdrops":                            "public",
	"GET /api/v1/auth/household/profiles":                   "public",
	"GET /api/v1/auth/me":                                   "user:PPPP",
	"GET /api/v1/auth/passkeys":                             "user:DPDD",
	"GET /api/v1/auth/passkeys/status":                      "public",
	"GET /api/v1/auth/preferences":                          "user:PPPP",
	"GET /api/v1/auth/status":                               "public",
	"GET /api/v1/blacklist":                                 "user:PPPP",
	"GET /api/v1/blocklist":                                 "user:DPPP",
	"GET /api/v1/calendar":                                  "user:PPPP",
	"GET /api/v1/calendar.ics":                              "user:PPPP",
	"GET /api/v1/channels":                                  "user:PPPP",
	"GET /api/v1/channels/ytdlp":                            "owner",
	"GET /api/v1/channels/{id}":                             "user:DPPP",
	"GET /api/v1/channels/{id}/items":                       "user:DPPP",
	"GET /api/v1/cleanup/leaving-soon":                      "user:PPPP",
	"GET /api/v1/cleanup/rules":                             "owner",
	"GET /api/v1/cleanup/runs":                              "owner",
	"GET /api/v1/cleanup/runs/{id}/items":                   "owner",
	"GET /api/v1/cleanup/storage-history":                   "owner",
	"GET /api/v1/cleanup/trash":                             "owner",
	"GET /api/v1/connect/devices":                           "user:DPPP",
	"GET /api/v1/connect/v1/discover":                       "public",
	"GET /api/v1/dashboard/summary":                         "user:PPPP",
	"GET /api/v1/decision/profiles":                         "user:PPPP",
	"GET /api/v1/desktop/browser":                           "owner",
	"GET /api/v1/desktop/browser/session/ws":                "owner",
	"GET /api/v1/discover/credits/{mediaType}/{tmdbId}":     "user:DPPP",
	"GET /api/v1/discover/movies":                           "user:PPPP",
	"GET /api/v1/discover/person/{personId}":                "user:PPPP",
	"GET /api/v1/discover/recommendations":                  "user:PPPP",
	"GET /api/v1/discover/search":                           "user:PPPP",
	"GET /api/v1/discover/showcase/{mediaType}/{tmdbId}":    "user:DPPP",
	"GET /api/v1/discover/smart-hunt":                       "user:PPPP",
	"GET /api/v1/discover/smart-hunt/settings":              "user:PPPP",
	"GET /api/v1/discover/theme-audio/{mediaType}/{tmdbId}": "user:DPPP",
	"GET /api/v1/discover/trending":                         "user:PPPP",
	"GET /api/v1/discover/tv":                               "user:PPPP",
	"GET /api/v1/discover/tv/{tmdbId}/season/{num}":         "user:DPPP",
	"GET /api/v1/discover/tv/{tmdbId}/seasons":              "user:DPPP",
	"GET /api/v1/download-clients":                          "owner",
	"GET /api/v1/download-clients/categories":               "owner",
	"GET /api/v1/download-clients/routing":                  "owner",
	"GET /api/v1/downloads":                                 "user:DPPP",
	"GET /api/v1/downloads/live":                            "owner",
	"GET /api/v1/downloads/path-diagnostics":                "owner",
	"GET /api/v1/downloads/providers/stats":                 "owner",
	"GET /api/v1/downloads/staging-health":                  "owner",
	"GET /api/v1/downloads/torrent/settings":                "owner",
	"GET /api/v1/drives/capabilities":                       "owner",
	"GET /api/v1/drives/overview":                           "owner",
	"GET /api/v1/email/config":                              "owner",
	"GET /api/v1/email/presets":                             "owner",
	"GET /api/v1/events":                                    "user:PPPP",
	"GET /api/v1/exchange/downloads":                        "owner",
	"GET /api/v1/exchange/peers":                            "owner",
	"GET /api/v1/exchange/peers/{id}/catalog":               "owner",
	"GET /api/v1/exchange/peers/{id}/stream":                "owner",
	"GET /api/v1/exchange/peers/{id}/subtitle":              "owner",
	"GET /api/v1/exchange/status":                           "owner",
	"GET /api/v1/exchange/v1/catalog":                       "peer",
	"GET /api/v1/exchange/v1/download":                      "peer",
	"GET /api/v1/exchange/v1/ping":                          "peer",
	"GET /api/v1/exchange/v1/stream":                        "peer",
	"GET /api/v1/exchange/v1/subtitle":                      "peer",
	"GET /api/v1/health":                                    "public",
	"GET /api/v1/indexers":                                  "owner",
	"GET /api/v1/indexers/presets":                          "owner",
	"GET /api/v1/iptv/epg":                                  "owner",
	"GET /api/v1/iptv/export/guide.xml":                     "token",
	"GET /api/v1/iptv/export/playlist.m3u":                  "token",
	"GET /api/v1/iptv/export/stream/channel/{id}":           "token",
	"GET /api/v1/iptv/export/stream/logical/{id}":           "token",
	"GET /api/v1/iptv/export/tokens":                        "owner",
	"GET /api/v1/iptv/logical":                              "owner",
	"GET /api/v1/iptv/logical/suggestions":                  "owner",
	"GET /api/v1/iptv/playlists":                            "owner",
	"GET /api/v1/issues":                                    "user:PPPP",
	"GET /api/v1/jobs":                                      "owner",
	"GET /api/v1/library/roots":                             "owner",
	"GET /api/v1/library/roots/{id}/usage":                  "owner",
	"GET /api/v1/library/scan/status":                       "owner",
	"GET /api/v1/media/convert-rules":                       "owner",
	"GET /api/v1/media/flows":                               "owner",
	"GET /api/v1/media/gpus":                                "owner",
	"GET /api/v1/media/library-browse":                      "owner",
	"GET /api/v1/media/optimizer/info":                      "owner",
	"GET /api/v1/media/presets":                             "owner",
	"GET /api/v1/media/transcodes":                          "owner",
	"GET /api/v1/media/transcodes/{id}":                     "owner",
	"GET /api/v1/movies":                                    "user:PPPP",
	"GET /api/v1/movies/{id}":                               "user:PPPP",
	"GET /api/v1/movies/search":                             "user:PPPP",
	"GET /api/v1/ondemand/sessions/{id}/fmp4":               "user:DDDP",
	"GET /api/v1/ondemand/sessions/{id}/stream":             "user:DDDP",
	"GET /api/v1/ondemand/settings":                         "owner",
	"GET /api/v1/ondemand/sources":                          "user:DDDP",
	"GET /api/v1/ondemand/status":                           "user:PPPP",
	"GET /api/v1/photos/file":                               "user:DDDP",
	"GET /api/v1/photos/library":                            "user:DDDP",
	"GET /api/v1/photos/random":                             "user:DDDP",
	"GET /api/v1/player/cast/stream":                        "token",
	"GET /api/v1/player/cast/subtitle":                      "token",
	"GET /api/v1/player/continue-watching":                  "user:PPPP",
	"GET /api/v1/player/embedded-subtitle":                  "user:PPPP",
	"GET /api/v1/player/hls/{id}/index.m3u8":                "user:PPPP",
	"GET /api/v1/player/hls/{id}/{segment}":                 "user:PPPP",
	"GET /api/v1/player/iptv/channels":                      "user:DDDD",
	"GET /api/v1/player/iptv/groups":                        "user:DDDD",
	"GET /api/v1/player/iptv/guide":                         "user:DDDD",
	"GET /api/v1/player/iptv/logical":                       "user:DDDD",
	"GET /api/v1/player/iptv/logical/{id}/stream":           "user:DDDD",
	"GET /api/v1/player/iptv/logo/{id}":                     "user:DDDD",
	"GET /api/v1/player/download":                           "user:DDDP",
	"GET /api/v1/player/iptv/stream/{id}":                   "user:DDDD",
	"GET /api/v1/player/library":                            "user:PPPP",
	"GET /api/v1/player/markers":                            "user:PPPP",
	"GET /api/v1/player/pick-tonight":                       "user:PPPP",
	"GET /api/v1/player/progress":                           "user:PPPP",
	"GET /api/v1/player/show-prefs":                         "user:PPPP",
	"GET /api/v1/player/shuffle-tv":                         "user:PPPP",
	"GET /api/v1/player/speed-test":                         "user:PPPP",
	"GET /api/v1/player/stream":                             "user:PPPP",
	"GET /api/v1/player/subtitle":                           "user:PPPP",
	"GET /api/v1/player/theme-audio":                        "user:PPPP",
	"GET /api/v1/player/title-showcase":                     "user:PPPP",
	"GET /api/v1/player/tracks":                             "user:PPPP",
	"GET /api/v1/player/transcode":                          "user:PPPP",
	"GET /api/v1/player/transcode/settings":                 "owner",
	"GET /api/v1/queue-guard/config":                        "owner",
	"GET /api/v1/queue-guard/strikes":                       "owner",
	"GET /api/v1/requests":                                  "user:PPPP",
	"GET /api/v1/requests/options":                          "user:PPPP",
	"GET /api/v1/requests/progress":                         "user:PPPP",
	"GET /api/v1/requests/ready":                            "user:PPPP",
	"GET /api/v1/requests/scopes":                           "user:PPPP",
	"GET /api/v1/security/external-cooloff":                 "owner",
	"GET /api/v1/security/lockdown":                         "owner",
	"GET /api/v1/settings":                                  "user:PPPP",
	"GET /api/v1/settings/metadata":                         "user:PPPP",
	"GET /api/v1/settings/workspace/impact":                 "owner",
	"GET /api/v1/sports-events":                             "user:PPPP",
	"GET /api/v1/sports-events/{id}":                        "user:DPPP",
	"GET /api/v1/supporter/config":                          "owner",
	"GET /api/v1/supporter/public":                          "user:PPPP",
	"GET /api/v1/swaparr/config":                            "owner",
	"GET /api/v1/swaparr/strikes":                           "owner",
	"GET /api/v1/system/announcement":                       "user:PPPP",
	"GET /api/v1/system/backups":                            "owner",
	"GET /api/v1/system/backups/download":                   "owner",
	"GET /api/v1/system/cloudflare":                         "owner",
	"GET /api/v1/system/doctor":                             "owner",
	"GET /api/v1/system/fs/browse":                          "owner",
	"GET /api/v1/system/path/suggestions":                   "owner",
	"GET /api/v1/system/hosting":                            "owner",
	"GET /api/v1/system/logs":                               "owner",
	"GET /api/v1/system/logs/config":                        "owner",
	"GET /api/v1/system/logs/stream":                        "owner",
	"GET /api/v1/system/network-ledger":                     "owner",
	"GET /api/v1/system/pulse":                              "owner",
	"GET /api/v1/system/schedules":                          "owner",
	"GET /api/v1/system/schedules/history":                  "owner",
	"GET /api/v1/system/time":                               "owner",
	"GET /api/v1/system/worker":                             "owner",
	"GET /api/v1/titles/{id}/location":                      "owner",
	"GET /api/v1/tv":                                        "user:PPPP",
	"GET /api/v1/tv/{id}":                                   "user:PPPP",
	"GET /api/v1/users":                                     "owner",
	"GET /api/v1/users/invites":                             "owner",
	"GET /api/v1/users/{id}/allowlist":                      "owner",
	"GET /api/v1/version":                                   "public",
	"GET /api/v1/vpn/config":                                "owner",
	"GET /api/v1/vpn/presets":                               "user:PPPP",
	"GET /api/v1/vpn/status":                                "user:PPPP",
	"GET /api/v1/watch-stats/overview":                      "user:PPPP",
	"GET /api/v1/watch-party/rooms/{code}":                  "user:PPPP",
	"GET /api/v1/watch/v1/catalog":                          "device",
	"GET /api/v1/watch/v1/continue-watching":                "device",
	"GET /api/v1/watch/v1/hls/{id}/index.m3u8":              "device",
	"GET /api/v1/watch/v1/hls/{id}/{segment}":               "device",
	"GET /api/v1/watch/v1/info":                             "device",
	"GET /api/v1/watch/v1/photos/file":                      "device",
	"GET /api/v1/watch/v1/photos/library":                   "device",
	"GET /api/v1/watch/v1/photos/random":                    "device",
	"GET /api/v1/watch/v1/play-info":                        "device",
	"GET /api/v1/watch/v1/remux":                            "device",
	"GET /api/v1/watch/v1/stream":                           "device",
	"GET /api/v1/watch/v1/subtitle":                         "device",
	"GET /api/v1/watchlist":                                 "user:PPPP",
	"GET /api/v1/webhooks":                                  "owner",
	"GET /api/v1/webhooks/event-types":                      "owner",
	"GET /ping":                                             "public",
	"HEAD /api/v1/player/cast/stream":                       "token",
	"HEAD /api/v1/player/cast/subtitle":                     "token",
	"OPTIONS /api/v1/player/cast/stream":                    "preflight",
	"OPTIONS /api/v1/player/cast/subtitle":                  "preflight",
	"PATCH /api/v1/auth/passkeys/{id}":                      "user:DPDD",
	"PATCH /api/v1/auth/preferences":                        "user:PPPP",
	"PATCH /api/v1/channels/{id}":                           "owner",
	"PATCH /api/v1/cleanup/rules/{id}":                      "owner",
	"PATCH /api/v1/decision/profiles/{id}":                  "owner",
	"PATCH /api/v1/download-clients/{id}":                   "owner",
	"PATCH /api/v1/email/config":                            "owner",
	"PATCH /api/v1/exchange/identity":                       "owner",
	"PATCH /api/v1/exchange/peers/{id}":                     "owner",
	"PATCH /api/v1/indexers/{id}":                           "owner",
	"PATCH /api/v1/iptv/channels/{id}":                      "owner",
	"PATCH /api/v1/iptv/epg/{id}":                           "owner",
	"PATCH /api/v1/iptv/playlists/{id}":                     "owner",
	"PATCH /api/v1/issues/{id}":                             "owner",
	"PATCH /api/v1/library/roots/{id}":                      "owner",
	"PATCH /api/v1/media/convert-rules":                     "owner",
	"PATCH /api/v1/media/gpus":                              "owner",
	"PATCH /api/v1/media/presets/{id}":                      "owner",
	"PATCH /api/v1/movies/{id}/slots/{slotId}":              "owner",
	"PATCH /api/v1/queue-guard/config":                      "owner",
	"PATCH /api/v1/requests/options":                        "owner",
	"PATCH /api/v1/settings":                                "owner",
	"PATCH /api/v1/sports-events/{id}":                      "owner",
	"PATCH /api/v1/swaparr/config":                          "owner",
	"PATCH /api/v1/system/cloudflare":                       "owner",
	"PATCH /api/v1/system/hosting":                          "owner",
	"PATCH /api/v1/system/logs/config":                      "owner",
	"PATCH /api/v1/system/schedules/{id}":                   "owner",
	"PATCH /api/v1/titles/{id}/monitored":                   "owner",
	"PATCH /api/v1/tv/{id}/episodes/{epId}":                 "owner",
	"PATCH /api/v1/tv/{id}/profile":                         "owner",
	"PATCH /api/v1/users/{id}":                              "owner",
	"PATCH /api/v1/vpn/config":                              "owner",
	"PATCH /api/v1/watch-stats/settings":                    "owner",
	"PATCH /api/v1/webhooks/{id}":                           "owner",
	"POST /api/v1/apps":                                     "owner",
	"POST /api/v1/apps/{id}/import":                         "owner",
	"POST /api/v1/apps/{id}/test":                           "owner",
	"POST /api/v1/auth/2fa/disable":                         "user:PPDD",
	"POST /api/v1/auth/2fa/setup":                           "user:DDDD",
	"POST /api/v1/auth/2fa/verify":                          "user:PPDD",
	"POST /api/v1/auth/api-keys":                            "owner",
	"POST /api/v1/auth/household/enroll":                    "owner",
	"POST /api/v1/auth/household/switch":                    "public",
	"POST /api/v1/auth/invite/accept":                       "public",
	"POST /api/v1/auth/invite/lookup":                       "public",
	"POST /api/v1/auth/login":                               "public",
	"POST /api/v1/auth/logout":                              "user:PPPP",
	"POST /api/v1/auth/passkeys/address-impact":             "owner",
	"POST /api/v1/auth/passkeys/login/begin":                "public",
	"POST /api/v1/auth/passkeys/login/finish":               "public",
	"POST /api/v1/auth/passkeys/register/begin":             "user:DPDD",
	"POST /api/v1/auth/passkeys/register/finish":            "user:DPDD",
	"POST /api/v1/auth/password":                            "user:DPDD",
	"POST /api/v1/auth/recovery-key/generate":               "user:DDDD",
	"POST /api/v1/auth/renewal-notify":                      "public",
	"POST /api/v1/auth/sessions/revoke-others":              "user:PPDD",
	"POST /api/v1/auth/setup":                               "public",
	"POST /api/v1/blacklist":                                "user:PPPP",
	"POST /api/v1/blocklist":                                "owner",
	"POST /api/v1/bridge/migrate":                           "owner",
	"POST /api/v1/bridge/test":                              "owner",
	"POST /api/v1/bridge/undo":                              "owner",
	"POST /api/v1/channels":                                 "owner",
	"POST /api/v1/channels/{id}/archive":                    "owner",
	"POST /api/v1/channels/{id}/sync":                       "owner",
	"POST /api/v1/cleanup/leaving-soon/{id}/keep":           "user:DPPP",
	"POST /api/v1/cleanup/rules":                            "owner",
	"POST /api/v1/cleanup/rules/{id}/apply":                 "owner",
	"POST /api/v1/cleanup/rules/{id}/preview":               "owner",
	"POST /api/v1/cleanup/trash/purge-expired":              "owner",
	"POST /api/v1/cleanup/trash/{id}/restore":               "owner",
	"POST /api/v1/connect/qr":                               "user:DPDD",
	"POST /api/v1/connect/quick-code/approve":               "user:DPDD",
	"POST /api/v1/connect/v1/logout":                        "device",
	"POST /api/v1/connect/v1/quick-code":                    "public",
	"POST /api/v1/connect/v1/quick-code/poll":               "public",
	"POST /api/v1/connect/v1/redeem":                        "public",
	"POST /api/v1/connect/v1/token/rotate":                  "device",
	"POST /api/v1/decision/evaluate":                        "user:DPPP",
	"POST /api/v1/decision/profiles":                        "owner",
	"POST /api/v1/desktop/browser/clear-history":            "owner",
	"POST /api/v1/desktop/browser/install":                  "owner",
	"POST /api/v1/desktop/browser/stop":                     "owner",
	"POST /api/v1/desktop/browser/uninstall":                "owner",
	"POST /api/v1/download-clients":                         "owner",
	"POST /api/v1/download-clients/test":                    "owner",
	"POST /api/v1/download-clients/{id}/test":               "owner",
	"POST /api/v1/downloads":                                "owner",
	"POST /api/v1/downloads/import-sweep":                   "owner",
	"POST /api/v1/downloads/live/bulk":                      "owner",
	"POST /api/v1/downloads/live/control":                   "owner",
	"POST /api/v1/downloads/live/speed-limit":               "owner",
	"POST /api/v1/downloads/staging-cleanup":                "owner",
	"POST /api/v1/downloads/torrent/add":                    "owner",
	"POST /api/v1/downloads/torrent/{hash}/pause":           "owner",
	"POST /api/v1/downloads/torrent/{hash}/recheck":         "owner",
	"POST /api/v1/downloads/torrent/{hash}/resume":          "owner",
	"POST /api/v1/downloads/{id}/import":                    "owner",
	"POST /api/v1/downloads/{id}/search-again":              "owner",
	"POST /api/v1/downloads/{id}/transition":                "owner",
	"POST /api/v1/email/test":                               "owner",
	"POST /api/v1/exchange/connect":                         "owner",
	"POST /api/v1/exchange/passes":                          "owner",
	"POST /api/v1/exchange/peers/{id}/approve-mutual":       "owner",
	"POST /api/v1/exchange/peers/{id}/download":             "owner",
	"POST /api/v1/exchange/peers/{id}/ping":                 "owner",
	"POST /api/v1/exchange/v1/disconnect":                   "peer",
	"POST /api/v1/exchange/v1/redeem":                       "public",
	"POST /api/v1/indexers":                                 "owner",
	"POST /api/v1/indexers/search":                          "owner",
	"POST /api/v1/indexers/test":                            "owner",
	"POST /api/v1/indexers/{id}/test":                       "owner",
	"POST /api/v1/iptv/epg":                                 "owner",
	"POST /api/v1/iptv/epg/{id}/sync":                       "owner",
	"POST /api/v1/iptv/export/tokens":                       "owner",
	"POST /api/v1/iptv/logical":                             "owner",
	"POST /api/v1/iptv/playlists":                           "owner",
	"POST /api/v1/iptv/playlists/{id}/sync":                 "owner",
	"POST /api/v1/issues":                                   "user:PPPP",
	"POST /api/v1/issues/scan":                              "owner",
	"POST /api/v1/issues/{id}/replace":                      "owner",
	"POST /api/v1/issues/{id}/verify":                       "owner",
	"POST /api/v1/jobs":                                     "owner",
	"POST /api/v1/library/roots":                            "owner",
	"POST /api/v1/library/roots/validate":                   "owner",
	"POST /api/v1/library/scan":                             "owner",
	"POST /api/v1/mcp":                                      "user:PPPP",
	"POST /api/v1/media/convert-rules/preview":              "owner",
	"POST /api/v1/media/flows/evaluate":                     "owner",
	"POST /api/v1/media/inspect":                            "owner",
	"POST /api/v1/media/markers/detect":                     "owner",
	"POST /api/v1/media/optimizer/enqueue":                  "owner",
	"POST /api/v1/media/presets":                            "owner",
	"POST /api/v1/media/probe":                              "owner",
	"POST /api/v1/media/transcodes":                         "owner",
	"POST /api/v1/media/transcodes/dry-run":                 "owner",
	"POST /api/v1/media/transcodes/{id}/cancel":             "owner",
	"POST /api/v1/movies":                                   "owner",
	"POST /api/v1/movies/{id}/grab":                         "owner",
	"POST /api/v1/movies/{id}/search":                       "owner",
	"POST /api/v1/movies/{id}/slots":                        "owner",
	"POST /api/v1/movies/{id}/sync":                         "owner",
	"POST /api/v1/ondemand/auto-play":                       "user:DDDP",
	"POST /api/v1/ondemand/discover":                        "user:DDDP",
	"POST /api/v1/ondemand/play":                            "user:DDDP",
	"POST /api/v1/ondemand/sessions/{id}/failover":          "user:DDDP",
	"POST /api/v1/ondemand/sessions/{id}/keep":              "owner",
	"POST /api/v1/ondemand/sessions/{id}/keepalive":         "user:DDDP",
	"POST /api/v1/ondemand/sessions/{id}/seek":              "user:DDDP",
	"POST /api/v1/ondemand/sources":                         "owner",
	"POST /api/v1/ondemand/sources/{id}/probe":              "user:DDDP",
	"POST /api/v1/ondemand/vpn-warning-pref":                "user:PPPP",
	"POST /api/v1/player/cast-token":                        "user:PPPP",
	"POST /api/v1/player/hls/start":                         "user:PPPP",
	"POST /api/v1/player/play-info":                         "user:PPPP",
	"POST /api/v1/queue-guard/malware/check":                "owner",
	"POST /api/v1/queue-guard/sweep":                        "owner",
	"POST /api/v1/requests":                                 "user:DPPP",
	"POST /api/v1/requests/bulk":                            "owner",
	"POST /api/v1/requests/{id}/approve":                    "owner",
	"POST /api/v1/requests/{id}/deny":                       "owner",
	"POST /api/v1/requests/{id}/ready/dismiss":              "user:PPPP",
	"POST /api/v1/requests/{id}/vote":                       "user:PPPP",
	"POST /api/v1/scanner/import":                           "owner",
	"POST /api/v1/scanner/scan":                             "owner",
	"POST /api/v1/security/lockdown":                        "owner",
	"POST /api/v1/settings/metadata":                        "owner",
	"POST /api/v1/sports-events":                            "owner",
	"POST /api/v1/sports-events/{id}/grab":                  "owner",
	"POST /api/v1/sports-events/{id}/search":                "owner",
	"POST /api/v1/supporter/renewal-request":                "user:DPPP",
	"POST /api/v1/supporter/webhook":                        "public",
	"POST /api/v1/supporter/webhook/rotate":                 "owner",
	"POST /api/v1/swaparr/sweep":                            "owner",
	"POST /api/v1/system/backup":                            "owner",
	"POST /api/v1/system/backups/export":                    "owner",
	"POST /api/v1/system/backups/export-link":               "owner",
	"POST /api/v1/system/backups/restore":                   "owner",
	"POST /api/v1/system/backups/verify":                    "owner",
	"POST /api/v1/system/cloudflare/apply":                  "owner",
	"POST /api/v1/system/cloudflare/check":                  "owner",
	"POST /api/v1/system/cloudflare/probe":                  "owner",
	"POST /api/v1/system/cloudflare/ranges/refresh":         "owner",
	"POST /api/v1/system/cloudflare/undo":                   "owner",
	"POST /api/v1/system/doctor/checkpoint":                 "owner",
	"POST /api/v1/system/fs/mkdir":                          "owner",
	"POST /api/v1/system/hosting/snippet":                   "owner",
	"POST /api/v1/system/logs/clear":                        "owner",
	"POST /api/v1/system/logs/test-sink":                    "owner",
	"POST /api/v1/system/path/validate":                     "owner",
	"POST /api/v1/system/schedules/{id}/run":                "owner",
	"POST /api/v1/system/worker/sweep":                      "owner",
	"POST /api/v1/tv":                                       "owner",
	"POST /api/v1/tv/sync-unsynced":                         "owner",
	"POST /api/v1/tv/{id}/episodes/{epId}/grab":             "owner",
	"POST /api/v1/tv/{id}/episodes/{epId}/search":           "owner",
	"POST /api/v1/tv/{id}/seasons/{season}/grab":            "owner",
	"POST /api/v1/tv/{id}/seasons/{season}/search":          "owner",
	"POST /api/v1/tv/{id}/sync":                             "owner",
	"POST /api/v1/users":                                    "owner",
	"POST /api/v1/users/invites":                            "owner",
	"POST /api/v1/users/invites/revoke-all":                 "owner",
	"POST /api/v1/users/{id}/allowlist":                     "owner",
	"POST /api/v1/users/{id}/extend":                        "owner",
	"POST /api/v1/users/{id}/password":                      "owner",
	"POST /api/v1/users/{id}/revoke-sessions":               "owner",
	"POST /api/v1/users/{id}/title-allowlist":               "owner",
	"POST /api/v1/vpn/compose":                              "owner",
	"POST /api/v1/vpn/gluetun/probe":                        "owner",
	"POST /api/v1/vpn/sync-port":                            "owner",
	"POST /api/v1/vpn/wireguard/sample":                     "owner",
	"POST /api/v1/vpn/wireguard/validate":                   "owner",
	"POST /api/v1/watch-stats/streams/{id}/stop":            "owner",
	"POST /api/v1/watch-party/rooms":                        "user:PPPP",
	"POST /api/v1/watch-party/rooms/{code}/join":            "user:PPPP",
	"POST /api/v1/watch-party/rooms/{code}/leave":           "user:PPPP",
	"POST /api/v1/watch-party/rooms/{code}/react":           "user:PPPP",
	"POST /api/v1/watch-party/rooms/{code}/state":           "user:PPPP",
	"POST /api/v1/watch/v1/hls/start":                       "device",
	"POST /api/v1/watch/v1/signed-url":                      "device",
	"POST /api/v1/watchlist":                                "user:PPPP",
	"POST /api/v1/webhooks":                                 "owner",
	"POST /api/v1/webhooks/inbound/renewal":                 "public",
	"POST /api/v1/webhooks/test":                            "owner",
	"POST /api/v1/webhooks/{id}/test":                       "owner",
	"PUT /api/v1/desktop/browser":                           "owner",
	"PUT /api/v1/auth/pin":                                  "user:PPDD",
	"PUT /api/v1/discover/smart-hunt/settings":              "user:PPPP",
	"PUT /api/v1/download-clients/order":                    "owner",
	"PUT /api/v1/downloads/torrent/settings":                "owner",
	"PUT /api/v1/library/roots/default":                     "owner",
	"PUT /api/v1/media/flows":                               "owner",
	"PUT /api/v1/ondemand/settings":                         "owner",
	"PUT /api/v1/player/progress":                           "user:PPPP",
	"PUT /api/v1/player/show-prefs":                         "user:PPPP",
	"PUT /api/v1/player/transcode/settings":                 "owner",
	"PUT /api/v1/security/external-cooloff":                 "owner",
	"PUT /api/v1/supporter/config":                          "owner",
	"PUT /api/v1/system/announcement":                       "owner",
	"PUT /api/v1/titles/{id}/location":                      "owner",
	"PUT /api/v1/titles/{id}/pin":                           "owner",
	"PUT /api/v1/watch/v1/progress":                         "device",
}

type matrixCaller struct {
	name   string
	userID int64
	apiKey string
}

type matrixHarness struct {
	t       *testing.T
	srv     *api.Server
	h       http.Handler
	authSvc *auth.Service
	callers map[string]matrixCaller
	seq     int
}

// offlineTransport refuses every outbound connection so no handler reaches a real metadata
// service, indexer or download client while the matrix runs.
type offlineTransport struct {
	mu    sync.Mutex
	hosts map[string]bool
}

func installOfflineTransport(t *testing.T) *offlineTransport {
	o := &offlineTransport{hosts: map[string]bool{}}
	prev := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			o.mu.Lock()
			o.hosts[addr] = true
			o.mu.Unlock()
			return nil, errors.New("offline")
		},
	}
	t.Cleanup(func() { http.DefaultTransport = prev })
	return o
}

func newMatrixHarness(t *testing.T) *matrixHarness {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "member1", Password: "memberpass123", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "kid1", Password: "kidpass1234", Role: "kid", MaxRating: "G"})
	if err != nil {
		t.Fatal(err)
	}
	key := func(userID int64, scopes ...string) string {
		_, k, err := authSvc.CreateAPIKey(ctx, userID, "matrix", scopes)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	return &matrixHarness{
		t: t, srv: srv, h: srv.Handler(), authSvc: authSvc,
		callers: map[string]matrixCaller{
			"anonymous":       {name: "anonymous"},
			"kid":             {name: "kid", userID: kid.ID},
			"member":          {name: "member", userID: member.ID},
			"member_key":      {name: "member_key", apiKey: key(member.ID, auth.ScopeRead, auth.ScopeWrite)},
			"owner_read_key":  {name: "owner_read_key", apiKey: key(owner.ID, auth.ScopeRead)},
			"owner_write_key": {name: "owner_write_key", apiKey: key(owner.ID, auth.ScopeRead, auth.ScopeWrite)},
			"owner":           {name: "owner", userID: owner.ID},
		},
	}
}

func matrixPath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	for k, v := range map[string]string{"{hash}": strings.Repeat("ab", 20), "{segment}": "seg0.ts", "{mediaType}": "movie", "{prefix}": "deadbeef", "{name}": "missing.vbk"} {
		path = strings.ReplaceAll(path, k, v)
	}
	for strings.Contains(path, "{") {
		i := strings.Index(path, "{")
		j := strings.Index(path[i:], "}")
		path = path[:i] + "1" + path[i+j+1:]
	}
	return method, path
}

// send makes one request as c. Every request comes from its own public address so per-address
// limits never change the answer, and every session is fresh so a sign-out cannot leak into the next call.
func (m *matrixHarness) send(method, path, body string, c matrixCaller) (int, string) {
	m.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	m.seq++
	req.RemoteAddr = fmt.Sprintf("203.0.%d.%d:40000", (m.seq>>8)&255, m.seq&255)
	if c.userID != 0 {
		tok, err := m.authSvc.CreateSession(context.Background(), c.userID)
		if err != nil {
			m.t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	}
	if c.apiKey != "" {
		req.Header.Set("X-Api-Key", c.apiKey)
	}
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func refused(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests
}

func TestRouteAccessMatrix(t *testing.T) {
	installOfflineTransport(t)
	m := newMatrixHarness(t)
	seen := map[string]bool{}
	for _, rt := range m.srv.Routes() {
		seen[rt.Pattern] = true
		policy, ok := routePolicy[rt.Pattern]
		if !ok {
			t.Errorf("route %q has no line in routePolicy: decide who may call it and add one", rt.Pattern)
			continue
		}
		class, letters, _ := strings.Cut(policy, ":")
		if string(rt.Access) != class && !(class == "preflight" && rt.Access == api.AccessToken) {
			t.Errorf("%s is registered as %q, policy says %q", rt.Pattern, rt.Access, class)
			continue
		}
		method, path := matrixPath(rt.Pattern)
		expect := func(caller string, wantRefused bool) {
			code, body := m.send(method, path, "{}", m.callers[caller])
			if wantRefused && !refused(code) {
				t.Errorf("%s as %s = %d, want it refused", rt.Pattern, caller, code)
			}
			if !wantRefused && refused(code) {
				t.Errorf("%s as %s = %d %s, want it let through", rt.Pattern, caller, code, strings.TrimSpace(body))
			}
		}
		switch class {
		case "public", "preflight":
		case "owner":
			if code, _ := m.send(method, path, "{}", m.callers["anonymous"]); code != http.StatusUnauthorized {
				t.Errorf("%s anonymous = %d, want 401", rt.Pattern, code)
			}
			for _, c := range []string{"kid", "member", "member_key", "owner_read_key", "owner_write_key"} {
				if code, _ := m.send(method, path, "{}", m.callers[c]); code != http.StatusForbidden {
					t.Errorf("%s as %s = %d, want 403", rt.Pattern, c, code)
				}
			}
			if method == http.MethodGet {
				if code, body := m.send(method, path, "", m.callers["owner"]); code == http.StatusUnauthorized || strings.Contains(body, "Owner permission required") {
					t.Errorf("%s as owner = %d %s", rt.Pattern, code, body)
				}
			}
		case "token", "device", "peer":
			for _, c := range []string{"anonymous", "kid", "member", "member_key", "owner_write_key", "owner"} {
				if code, _ := m.send(method, path, "", m.callers[c]); code != http.StatusUnauthorized {
					t.Errorf("%s as %s = %d, want 401 (sessions and API keys must not open it)", rt.Pattern, c, code)
				}
			}
		case "user":
			if code, _ := m.send(method, path, "{}", m.callers["anonymous"]); code != http.StatusUnauthorized {
				t.Errorf("%s anonymous = %d, want 401", rt.Pattern, code)
			}
			if len(letters) != 4 {
				t.Fatalf("%s: bad policy %q", rt.Pattern, policy)
			}
			for i, c := range []string{"kid", "member", "member_key", "owner_write_key"} {
				expect(c, letters[i] == 'D')
			}
			// MCP checks the scope of each tool itself, so a read-only key may post to it.
			readKeyWrite := method != http.MethodGet && path != "/api/v1/mcp"
			expect("owner_read_key", readKeyWrite || letters[3] == 'D')
			if method == http.MethodGet {
				expect("owner", false)
			}
		default:
			t.Errorf("%s: unknown policy %q", rt.Pattern, policy)
		}
	}
	for p := range routePolicy {
		if !seen[p] {
			t.Errorf("routePolicy lists %q but no such route is registered", p)
		}
	}
}

// TestHouseholdAccountsNeverSeeOwnerSecrets fills in every kind of stored credential and another
// member's private data, then reads every route and MCP tool open to household accounts.
func TestHouseholdAccountsNeverSeeOwnerSecrets(t *testing.T) {
	installOfflineTransport(t)
	m := newMatrixHarness(t)
	owner := m.callers["owner"]
	stage := t.TempDir() + "/stagingmark"
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	m3u := "#EXTM3U\n#EXTINF:-1 tvg-id=\"news\" group-title=\"News\",News 24\nhttp://tv.example:8080/live/iptvusermark/iptvpassmark/1.ts\n"
	member2, err := m.authSvc.CreateHouseholdUser(context.Background(), auth.CreateUserInput{Username: "member2", Password: "memberpass456", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	m2 := matrixCaller{name: "member2", userID: member2.ID}
	seeds := []struct {
		as                 matrixCaller
		method, path, body string
	}{
		{owner, "POST", "/api/v1/indexers", `{"name":"Idx","protocol":"newznab","base_url":"http://idx.example/idxurlmark","api_key":"idxsecretmark0123456789"}`},
		{owner, "POST", "/api/v1/download-clients", `{"name":"Dl","kind":"vibarr_usenet","base_url":"nntps://dlhostmark.example:563","username":"dlusermark","secret":"dlsecretmark0123456789"}`},
		{owner, "POST", "/api/v1/iptv/playlists", fmt.Sprintf(`{"name":"Home","content":%q,"filename":"home.m3u"}`, m3u)},
		{owner, "PATCH", "/api/v1/email/config", `{"enabled":true,"provider":"custom","host":"smtp.example","port":587,"tls_mode":"starttls","username":"smtpusermark","password":"smtpsecretmark0123","from_address":"noreply@example.test","from_name":"Home"}`},
		{owner, "POST", "/api/v1/webhooks", `{"name":"Hook","kind":"discord","url":"https://discord.com/api/webhooks/1/webhooktokenmark0123","events":["request.approved"]}`},
		{owner, "PATCH", "/api/v1/settings", fmt.Sprintf(`{"tmdb_api_key":"0123456789abcdef0123456789abcdef","staging_dir":%q,"module_iptv":true}`, stage)},
		{owner, "POST", "/api/v1/movies", `{"title":"Grownupmark Thriller","year":2020}`},
		{owner, "POST", "/api/v1/tv", `{"title":"Grownupmark Series","year":2021,"initial_seasons":1,"eps_per_season":2}`},
		{m2, "POST", "/api/v1/requests", `{"media_type":"movie","title":"Membertwomark Request","year":2016}`},
		{m2, "POST", "/api/v1/issues", `{"media_type":"movie","title_name":"Membertwomark Issue","rel_path":"Movies/x.mkv","category":"bad_subtitles","description":"Membertwomark detail"}`},
		{m2, "POST", "/api/v1/blacklist", `{"scope":"personal","tmdb_id":990011,"media_type":"movie","title":"Membertwomark Hidden"}`},
	}
	for _, sd := range seeds {
		if code, body := m.send(sd.method, sd.path, sd.body, sd.as); code >= 300 {
			t.Fatalf("seed %s %s = %d %s", sd.method, sd.path, code, body)
		}
	}
	secrets := []string{"idxsecretmark", "idxurlmark", "dlsecretmark", "dlhostmark", "dlusermark", "iptvusermark", "iptvpassmark",
		"smtpsecretmark", "smtpusermark", "webhooktokenmark", "0123456789abcdef0123456789abcdef", "stagingmark", "Membertwomark"}
	check := func(what, as, body string) {
		for _, s := range secrets {
			if strings.Contains(body, s) {
				t.Errorf("%s as %s shows %q", what, as, s)
			}
		}
		if as == "kid" && strings.Contains(body, "Grownupmark") {
			t.Errorf("%s shows a title outside the kid's allowlist", what)
		}
	}
	for _, rt := range m.srv.Routes() {
		if rt.Access != api.AccessUser || !strings.HasPrefix(rt.Pattern, "GET ") {
			continue
		}
		_, path := matrixPath(rt.Pattern)
		for _, as := range []string{"kid", "member", "member_key"} {
			_, body := m.send(http.MethodGet, path, "", m.callers[as])
			check(rt.Pattern, as, body)
		}
	}
	for _, tool := range m.srv.MCPHandler().RegisteredToolNames() {
		for _, as := range []string{"kid", "member", "member_key"} {
			_, body := m.send(http.MethodPost, "/api/v1/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, tool), m.callers[as])
			check("MCP "+tool, as, body)
		}
	}
}

// TestRoutesAreOnlyRegisteredThroughAccessHelpers keeps every route in Routes() with an access
// class: a route put straight on the mux would skip both the gate and TestRouteAccessMatrix.
func TestRoutesAreOnlyRegisteredThroughAccessHelpers(t *testing.T) {
	allowed := map[string]bool{"handlePublic": true, "handleToken": true, "handleAuth": true, "handleOwner": true, "handleWatchDeviceKind": true, "handlePeer": true}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
					return true
				}
				inner, ok := sel.X.(*ast.SelectorExpr)
				if !ok || inner.Sel.Name != "mux" {
					return true
				}
				if allowed[fn.Name.Name] {
					return true
				}
				if fn.Name.Name == "registerRoutes" && len(call.Args) > 0 {
					switch a := call.Args[0].(type) {
					case *ast.Ident:
						if a.Name == "unknownAPIPattern" {
							return true
						}
					case *ast.BasicLit:
						if a.Value == `"/"` {
							return true
						}
					}
				}
				t.Errorf("%s: %s registers a route straight on the mux; use handlePublic/handleAuth/handleOwner/handleToken", fset.Position(call.Pos()), fn.Name.Name)
				return true
			})
		}
	}
}
