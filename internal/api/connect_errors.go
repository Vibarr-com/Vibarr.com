package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/ratelimit"
)

// isInternalStoreErr reports whether err looks like an internal SQLite/storage failure that must
// not be returned verbatim to public or non-owner callers.
func isInternalStoreErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sql.ErrConnDone) || errors.Is(err, sql.ErrTxDone) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, needle := range []string{"sqlite_", "database is locked", "database is busy", "database is closed", "no such table", "no such column", "disk i/o error", "constraint failed", "crypto/", "encrypt"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// Stable machine-readable error codes returned by the connect and watch APIs.
const (
	errCodeInvalidRequest       = "invalid_request"
	errCodePairCodeInvalid      = "pair_code_invalid"
	errCodePairCodeExpired      = "pair_code_expired"
	errCodePairCodeClaimed      = "pair_code_claimed"
	errCodeDeviceLimit          = "device_limit"
	errCodeDeviceTokenRequired  = "device_token_required"
	errCodeDeviceUnauthorized   = "device_unauthorized"
	errCodeDeviceNotFound       = "device_not_found"
	errCodeRateLimited          = "rate_limited"
	errCodeForbidden            = "forbidden"
	errCodeOwnerRequired        = "owner_required"
	errCodeItemNotFound         = "item_not_found"
	errCodeSubtitleNotFound     = "subtitle_not_found"
	errCodeStreamLimit          = "stream_limit"
	errCodeRemuxUnavailable     = "remux_unavailable"
	errCodeRemuxBusy            = "remux_busy"
	errCodeUnsupportedContainer = "unsupported_container"
	errCodePeerUnavailable      = "peer_unavailable"
	errCodeServerURLInvalid     = "server_url_invalid"
	errCodeSignatureInvalid     = "signature_invalid"
	errCodeSignatureExpired     = "signature_expired"
	errCodeProgressStale        = "progress_stale"
	errCodeInternal             = "internal_error"
)

// writeErrorCode writes {"code": code, "detail": msg}; detail stays human-readable, code is stable.
func writeErrorCode(w http.ResponseWriter, status int, code, msg string) {
	if status == http.StatusUnauthorized && (code == errCodeDeviceUnauthorized || code == errCodeDeviceTokenRequired ||
		code == errCodeSignatureInvalid || code == errCodeSignatureExpired) {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	}
	writeJSON(w, status, map[string]string{"code": code, "detail": msg})
}

// writeRateLimited writes a 429 with Retry-After and the rate_limited code.
func writeRateLimited(w http.ResponseWriter, waitSec int, msg string) {
	if waitSec < 1 {
		waitSec = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(waitSec))
	writeErrorCode(w, http.StatusTooManyRequests, errCodeRateLimited, msg)
}

// rlKey prefixes the rate-limit key for ip after normalising it, so IPv6 addresses in one /64
// share a bucket even when the key carries a route prefix.
func rlKey(prefix, ip string) string {
	return prefix + normalizeRLIP(ip)
}

// TV pairing poll pacing: each poll secret may poll every 2s (burst 5); each address at most 2/s.
func newPairPollLimiters() (perSecret, perAddr *ratelimit.Buckets) {
	return ratelimit.New(5, 0.5, 10000), ratelimit.New(60, 2, 10000)
}
