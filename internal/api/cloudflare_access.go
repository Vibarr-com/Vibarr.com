package api

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Cloudflare Access puts a signed sign-in token on every request it lets through. The verifier
// below checks that token with the standard library only: RS256 and nothing else, keys from the
// team's own published endpoint, issuer, audience and time window all enforced.
const (
	accessTokenHeader   = "Cf-Access-Jwt-Assertion"
	accessTeamDomain    = ".cloudflareaccess.com"
	accessCertsPath     = "/cdn-cgi/access/certs"
	maxAccessTokenBytes = 16 << 10
	accessCertsMaxBytes = 64 << 10
	accessMaxKeys       = 16
	accessMinKeyBits    = 2048
	accessClockSkew     = 60 * time.Second
	accessKeySoftTTL    = time.Hour
	accessKeyHardTTL    = 7 * 24 * time.Hour
	accessKeyRefreshGap = time.Minute
	accessFetchTimeout  = 6 * time.Second
)

var (
	accessTeamRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	accessAudienceRe = regexp.MustCompile(`^[0-9a-f]{32,128}$`)
)

// accessError carries a stable code so the settings screen can name the likely cause.
type accessError struct {
	code   string
	detail string
}

func (e *accessError) Error() string { return "cloudflare sign-in token: " + e.detail }

func accessErr(code, detail string) error { return &accessError{code: code, detail: detail} }

func accessErrorCode(err error) string {
	var ae *accessError
	if errors.As(err, &ae) {
		return ae.code
	}
	return "invalid"
}

type accessClaims struct {
	Email      string
	Subject    string
	CommonName string
}

// normalizeTeamName accepts the bare team name, the team domain, or a pasted URL of the team
// domain, and returns the lower-case team name. Anything that is not a single DNS label under
// cloudflareaccess.com is refused, so the key endpoint host can never be steered elsewhere.
func normalizeTeamName(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	rest, pastedURL := strings.CutPrefix(s, "https://")
	if host, _, hasPath := strings.Cut(rest, "/"); pastedURL || hasPath {
		if !strings.HasSuffix(host, accessTeamDomain) {
			return "", errors.New("that address is not a Cloudflare team domain (it should end in .cloudflareaccess.com)")
		}
		s = host
	}
	s = strings.TrimSuffix(s, accessTeamDomain)
	if !accessTeamRe.MatchString(s) {
		return "", errors.New("team name may only contain letters, digits and dashes (the part before .cloudflareaccess.com)")
	}
	return s, nil
}

// normalizeAudience accepts the application audience tag with stray spaces, line breaks or capitals.
func normalizeAudience(raw string) (string, error) {
	s := strings.ToLower(strings.Join(strings.Fields(raw), ""))
	if !accessAudienceRe.MatchString(s) {
		return "", errors.New("the audience tag is a long code of digits and the letters a-f (64 characters)")
	}
	return s, nil
}

func accessIssuer(team string) string { return "https://" + team + accessTeamDomain }

func accessCertsURL(team string) string { return accessIssuer(team) + accessCertsPath }

type accessVerifier struct {
	team     string
	audience string
	issuer   string
	certsURL string
	client   *http.Client
	now      func() time.Time
	onFetch  func()

	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time
	refreshing  chan struct{}
}

// newAccessVerifier builds a verifier for one team and application. certsBase overrides the
// scheme and host of the key endpoint and is only ever set by tests; production passes "".
func newAccessVerifier(team, audience string, client *http.Client, certsBase string) *accessVerifier {
	certs := accessCertsURL(team)
	if certsBase != "" {
		certs = strings.TrimRight(certsBase, "/") + accessCertsPath
	}
	return &accessVerifier{
		team:     team,
		audience: audience,
		issuer:   accessIssuer(team),
		certsURL: certs,
		client:   client,
		now:      time.Now,
	}
}

type accessTokenHeaderFields struct {
	Alg  string   `json:"alg"`
	Kid  string   `json:"kid"`
	Crit []string `json:"crit"`
}

type accessTokenPayload struct {
	Iss        string          `json:"iss"`
	Aud        json.RawMessage `json:"aud"`
	Exp        *float64        `json:"exp"`
	Nbf        *float64        `json:"nbf"`
	Type       string          `json:"type"`
	Email      string          `json:"email"`
	Sub        string          `json:"sub"`
	CommonName string          `json:"common_name"`
}

func splitAccessToken(raw string) (header, payload, signature string, err error) {
	if raw == "" {
		return "", "", "", accessErr("missing", "no token on the request")
	}
	if len(raw) > maxAccessTokenBytes {
		return "", "", "", accessErr("too_large", "token is larger than any real sign-in token")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", "", "", accessErr("malformed", "token does not have three parts")
	}
	return parts[0], parts[1], parts[2], nil
}

func parseAudiences(raw json.RawMessage) []string {
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	return nil
}

// verify checks one raw token and returns its identity claims. Every failure is an *accessError.
func (v *accessVerifier) verify(ctx context.Context, raw string) (*accessClaims, error) {
	h64, p64, s64, err := splitAccessToken(raw)
	if err != nil {
		return nil, err
	}
	hdrRaw, err := base64.RawURLEncoding.Strict().DecodeString(h64)
	if err != nil {
		return nil, accessErr("malformed", "token header is not valid base64url")
	}
	var hdr accessTokenHeaderFields
	if json.Unmarshal(hdrRaw, &hdr) != nil {
		return nil, accessErr("malformed", "token header is not valid JSON")
	}
	// The algorithm is fixed here and never taken from the token: "none" and HMAC variants stop at this line.
	if hdr.Alg != "RS256" {
		return nil, accessErr("algorithm", "token is not signed with RS256")
	}
	if len(hdr.Crit) > 0 {
		return nil, accessErr("malformed", "token uses unsupported critical header fields")
	}
	if hdr.Kid == "" || len(hdr.Kid) > 128 {
		return nil, accessErr("malformed", "token has no usable key id")
	}
	payloadRaw, err := base64.RawURLEncoding.Strict().DecodeString(p64)
	if err != nil {
		return nil, accessErr("malformed", "token payload is not valid base64url")
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(s64)
	if err != nil || len(sig) == 0 {
		return nil, accessErr("malformed", "token signature is not valid base64url")
	}

	key, err := v.keyFor(ctx, hdr.Kid)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(h64 + "." + p64))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return nil, accessErr("signature", "token signature does not match the team's signing key")
	}

	var p accessTokenPayload
	if json.Unmarshal(payloadRaw, &p) != nil {
		return nil, accessErr("malformed", "token payload is not valid JSON")
	}
	if p.Iss != v.issuer {
		return nil, accessErr("issuer", "token was issued by a different team")
	}
	audOK := false
	for _, a := range parseAudiences(p.Aud) {
		if a == v.audience {
			audOK = true
			break
		}
	}
	if !audOK {
		return nil, accessErr("audience", "token was issued for a different application")
	}
	if p.Type != "" && p.Type != "app" {
		return nil, accessErr("type", "token is not an application token")
	}
	now := v.now()
	if p.Exp == nil || now.After(time.Unix(int64(*p.Exp), 0).Add(accessClockSkew)) {
		return nil, accessErr("expired", "token has expired")
	}
	if p.Nbf != nil && now.Add(accessClockSkew).Before(time.Unix(int64(*p.Nbf), 0)) {
		return nil, accessErr("not_yet", "token is not valid yet")
	}
	return &accessClaims{Email: p.Email, Subject: p.Sub, CommonName: p.CommonName}, nil
}

// keyFor returns the signing key for kid. Keys are cached; a stale cache or an unknown key id
// triggers at most one download per accessKeyRefreshGap, and when no usable cache exists and
// the download fails the request is refused. The download runs outside the lock and only once
// at a time: while it is running, a token whose key is already cached is answered from the
// cache, and the others wait for that one download instead of starting their own.
func (v *accessVerifier) keyFor(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	now := v.now()
	age := now.Sub(v.fetchedAt)
	usable := len(v.keys) > 0 && age < accessKeyHardTTL
	cached, known := v.keys[kid]
	needRefresh := !usable || age >= accessKeySoftTTL || !known
	var done chan struct{}
	start := false
	switch {
	case !needRefresh:
	case v.refreshing != nil:
		done = v.refreshing
	case v.lastAttempt.IsZero() || now.Sub(v.lastAttempt) >= accessKeyRefreshGap:
		v.lastAttempt = now
		done = make(chan struct{})
		v.refreshing = done
		start = true
	}
	v.mu.Unlock()

	if start {
		v.refreshKeys(ctx, now, done)
	} else if done != nil {
		if usable && known {
			return cached, nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return nil, accessErr("keys_unavailable", "the team's signing keys could not be downloaded")
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.keys) == 0 || v.now().Sub(v.fetchedAt) >= accessKeyHardTTL {
		return nil, accessErr("keys_unavailable", "the team's signing keys could not be downloaded")
	}
	if key, ok := v.keys[kid]; ok {
		return key, nil
	}
	return nil, accessErr("unknown_key", "token was signed with a key the team does not publish")
}

// refreshKeys downloads the key set once and stores it; the cached keys stay in place when the
// download fails. The caller's cancellation does not cut the shared download short.
func (v *accessVerifier) refreshKeys(ctx context.Context, startedAt time.Time, done chan struct{}) {
	if v.onFetch != nil {
		v.onFetch()
	}
	keys, err := v.fetchKeys(context.WithoutCancel(ctx))
	v.mu.Lock()
	if err == nil {
		v.keys = keys
		v.fetchedAt = startedAt
	}
	v.refreshing = nil
	v.mu.Unlock()
	close(done)
}

func (v *accessVerifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, accessFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("key endpoint answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, accessCertsMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > accessCertsMaxBytes {
		return nil, errors.New("key endpoint answer is too large")
	}
	return parseAccessKeySet(body)
}

func parseAccessKeySet(body []byte) (map[string]*rsa.PublicKey, error) {
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			Alg string `json:"alg"`
			E   string `json:"e"`
			N   string `json:"n"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, errors.New("key endpoint answer is not a key set")
	}
	out := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if len(out) >= accessMaxKeys {
			break
		}
		if k.Kty != "RSA" || (k.Alg != "" && k.Alg != "RS256") || k.Kid == "" || len(k.Kid) > 128 {
			continue
		}
		nb, errN := base64.RawURLEncoding.DecodeString(strings.TrimRight(k.N, "="))
		eb, errE := base64.RawURLEncoding.DecodeString(strings.TrimRight(k.E, "="))
		if errN != nil || errE != nil || len(eb) == 0 || len(eb) > 4 {
			continue
		}
		n := new(big.Int).SetBytes(nb)
		e := int(new(big.Int).SetBytes(eb).Int64())
		if n.BitLen() < accessMinKeyBits || e < 3 || e%2 == 0 {
			continue
		}
		out[k.Kid] = &rsa.PublicKey{N: n, E: e}
	}
	if len(out) == 0 {
		return nil, errors.New("key endpoint published no usable RS256 key")
	}
	return out, nil
}

// peekAccessToken reads the team name and audience tags out of a token WITHOUT verifying it.
// The result only pre-fills the owner's form; it is never used for a decision, and values that
// are not a well-formed team name or audience tag are dropped.
func peekAccessToken(raw string) (team string, audiences []string) {
	_, p64, _, err := splitAccessToken(raw)
	if err != nil {
		return "", nil
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return "", nil
	}
	var p accessTokenPayload
	if json.Unmarshal(payloadRaw, &p) != nil {
		return "", nil
	}
	if host, ok := strings.CutPrefix(p.Iss, "https://"); ok && strings.HasSuffix(host, accessTeamDomain) {
		if t := strings.TrimSuffix(host, accessTeamDomain); accessTeamRe.MatchString(t) {
			team = t
		}
	}
	for _, a := range parseAudiences(p.Aud) {
		if accessAudienceRe.MatchString(a) {
			audiences = append(audiences, a)
		}
	}
	return team, audiences
}
