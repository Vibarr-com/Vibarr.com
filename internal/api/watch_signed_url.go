package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/connect"
)

const (
	watchSignedPrefix     = "vbrws1."
	watchSignedParam      = "st"
	watchSignedDefaultTTL = 3 * time.Hour
	watchSignedMaxTTL     = 6 * time.Hour
	watchSignedMinTTL     = time.Minute
	watchSignedKeyLabel   = "watch-device-signed-url-v1"
)

const (
	watchKindStream   = "stream"
	watchKindRemux    = "remux"
	watchKindSubtitle = "subtitle"
	watchKindHLS      = "hls"
)

var (
	errWatchSignedInvalid = errors.New("playback link is invalid")
	errWatchSignedExpired = errors.New("playback link has expired")
)

// watchSignedClaims binds a playback link to one device token generation, one user, one item and one route.
type watchSignedClaims struct {
	DeviceID int64  `json:"d"`
	UserID   int64  `json:"u"`
	TP       string `json:"tp,omitempty"`
	Item     string `json:"i"`
	Kind     string `json:"k"`
	Sub      int    `json:"s,omitempty"`
	Exp      int64  `json:"e"`
}

type watchSignedContextKey struct{}

func watchRequestIsSigned(ctx context.Context) bool {
	v, _ := ctx.Value(watchSignedContextKey{}).(bool)
	return v
}

// watchSignedKey derives a key used only for device playback links from the server's cast key.
func (s *Server) watchSignedKey(ctx context.Context) ([]byte, error) {
	base, err := s.castHMACKey(ctx)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, base)
	_, _ = mac.Write([]byte(watchSignedKeyLabel))
	return mac.Sum(nil), nil
}

func (s *Server) signWatchClaims(ctx context.Context, c watchSignedClaims) (string, error) {
	key, err := s.watchSignedKey(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(watchSignedPrefix + payload))
	return watchSignedPrefix + payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *Server) verifyWatchClaims(ctx context.Context, raw string, now time.Time) (watchSignedClaims, error) {
	tok := strings.TrimSpace(raw)
	if !strings.HasPrefix(tok, watchSignedPrefix) || len(tok) > 1024 {
		return watchSignedClaims{}, errWatchSignedInvalid
	}
	rest := strings.TrimPrefix(tok, watchSignedPrefix)
	dot := strings.IndexByte(rest, '.')
	if dot <= 0 || dot >= len(rest)-1 {
		return watchSignedClaims{}, errWatchSignedInvalid
	}
	payload, sigStr := rest[:dot], rest[dot+1:]
	key, err := s.watchSignedKey(ctx)
	if err != nil {
		return watchSignedClaims{}, err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(watchSignedPrefix + payload))
	got, err := base64.RawURLEncoding.DecodeString(sigStr)
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return watchSignedClaims{}, errWatchSignedInvalid
	}
	rawJSON, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return watchSignedClaims{}, errWatchSignedInvalid
	}
	var c watchSignedClaims
	if json.Unmarshal(rawJSON, &c) != nil || c.DeviceID <= 0 || c.UserID <= 0 || c.Item == "" {
		return watchSignedClaims{}, errWatchSignedInvalid
	}
	if c.Exp <= now.Unix() {
		return watchSignedClaims{}, errWatchSignedExpired
	}
	return c, nil
}

// authenticateSignedWatch accepts a signed playback link on the route of kind. The link must match
// the requested item (and subtitle), and the device and account are re-checked on every request.
func (s *Server) authenticateSignedWatch(r *http.Request, kind, raw string) (*connect.AuthenticatedDevice, string, error) {
	c, err := s.verifyWatchClaims(r.Context(), raw, time.Now())
	if err != nil {
		if errors.Is(err, errWatchSignedExpired) {
			return nil, errCodeSignatureExpired, err
		}
		return nil, errCodeSignatureInvalid, errWatchSignedInvalid
	}
	q := r.URL.Query()
	expectedItem := strings.TrimSpace(q.Get("item"))
	if kind == watchKindHLS {
		expectedItem = strings.TrimSpace(r.PathValue("id"))
	}
	if c.Kind != kind || expectedItem == "" || c.Item != expectedItem || q.Get("peer_id") != "" {
		return nil, errCodeSignatureInvalid, errWatchSignedInvalid
	}
	if kind == watchKindSubtitle {
		if sub, perr := strconv.Atoi(q.Get("sub")); perr != nil || sub != c.Sub {
			return nil, errCodeSignatureInvalid, errWatchSignedInvalid
		}
	}
	authed, err := s.connect.LookupDevice(r.Context(), c.DeviceID, c.UserID)
	if err != nil {
		return nil, errCodeDeviceUnauthorized, connect.ErrDeviceUnauthorized
	}
	if c.TP != "" && subtle.ConstantTimeCompare([]byte(authed.Device.TokenPrefix), []byte(c.TP)) != 1 {
		return nil, errCodeDeviceUnauthorized, connect.ErrDeviceUnauthorized
	}
	return authed, "", nil
}

func watchKindPath(kind string) string {
	switch kind {
	case watchKindRemux:
		return "/api/v1/watch/v1/remux"
	case watchKindSubtitle:
		return "/api/v1/watch/v1/subtitle"
	default:
		return "/api/v1/watch/v1/stream"
	}
}

// handleWatchV1SignedURL mints a short-lived playback link (for AirPlay and other players that
// cannot send the device token header) bound to this device, its user and one item.
func (s *Server) handleWatchV1SignedURL(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	if watchRequestIsSigned(r.Context()) {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "a playback link cannot mint other links")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Item   string `json:"item"`
		ItemID string `json:"item_id"`
		Kind   string `json:"kind"`
		Sub    *int   `json:"sub"`
		TTLSec int64  `json:"ttl_s"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid JSON payload")
		return
	}
	item := strings.TrimSpace(body.Item)
	if item == "" {
		item = strings.TrimSpace(body.ItemID)
	}
	if item == "" || len(item) > 256 {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "item is required")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(body.Kind))
	if kind == "" {
		kind = watchKindStream
	}
	if kind != watchKindStream && kind != watchKindRemux && kind != watchKindSubtitle {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "kind must be stream, remux or subtitle")
		return
	}
	sub := 0
	if kind == watchKindSubtitle {
		if body.Sub == nil || *body.Sub < 0 {
			writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "sub is required for subtitle links")
			return
		}
		sub = *body.Sub
	}
	if kind == watchKindRemux && !hasFFmpegBinary() {
		writeErrorCode(w, http.StatusNotImplemented, errCodeRemuxUnavailable, "remuxing is not available on this server")
		return
	}
	ttl := watchSignedDefaultTTL
	if body.TTLSec > 0 {
		ttl = time.Duration(body.TTLSec) * time.Second
		if ttl < watchSignedMinTTL {
			ttl = watchSignedMinTTL
		}
		if ttl > watchSignedMaxTTL {
			ttl = watchSignedMaxTTL
		}
	}

	_, subs, ok, err := s.resolveLocalWatchV1Target(r.Context(), r, authed.User, item)
	if err != nil {
		logInternalWatchError("signed-url resolve", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not prepare playback link")
		return
	}
	if !ok {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media item not found")
		return
	}
	if kind == watchKindSubtitle && sub >= len(subs) {
		writeErrorCode(w, http.StatusNotFound, errCodeSubtitleNotFound, "subtitle track not found")
		return
	}

	exp := time.Now().Add(ttl).UTC()
	tok, err := s.signWatchClaims(r.Context(), watchSignedClaims{
		DeviceID: authed.Device.ID,
		UserID:   authed.User.ID,
		TP:       authed.Device.TokenPrefix,
		Item:     item,
		Kind:     kind,
		Sub:      sub,
		Exp:      exp.Unix(),
	})
	if err != nil {
		logInternalWatchError("signed-url sign", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not prepare playback link")
		return
	}
	q := url.Values{}
	q.Set("item", item)
	if kind == watchKindSubtitle {
		q.Set("sub", strconv.Itoa(sub))
	}
	q.Set(watchSignedParam, tok)
	writeJSON(w, http.StatusOK, map[string]any{
		"url":        watchKindPath(kind) + "?" + q.Encode(),
		"kind":       kind,
		"expires_at": exp.Format(time.RFC3339),
		"ttl_s":      int64(ttl / time.Second),
	})
}
