package iptv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
)

// maxLogoBytes caps a relayed channel logo.
const maxLogoBytes = 1 << 20

// logoTypes are the image formats relayed to viewers (SVG is left out: it can carry script).
var logoTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// LogoPath is the same-origin address of a channel's logo, for viewers who must not learn where the
// provider hosts it.
func LogoPath(channelID int64) string {
	return "/api/v1/player/iptv/logo/" + strconv.FormatInt(channelID, 10)
}

// ServeLogo relays a channel's logo so the viewer's browser never contacts (or learns) the logo host.
// Only real images are relayed, by sniffed type; every failure is a bare 404.
func (s *Service) ServeLogo(w http.ResponseWriter, r *http.Request, channelID int64, kidsOnly bool) {
	body, ctype, err := s.fetchLogo(r.Context(), channelID, kidsOnly)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Service) fetchLogo(ctx context.Context, channelID int64, kidsOnly bool) ([]byte, string, error) {
	c, err := s.GetChannel(ctx, channelID, ChannelFilter{KidsOnly: kidsOnly})
	if err != nil {
		return nil, "", err
	}
	logo := safeLogoURL(c.LogoURL)
	if logo == "" {
		return nil, "", ErrNotFound
	}
	// A public provider's logo may not point at this machine or the home network.
	ctx = withStreamGuardForTarget(ctx, c.streamURL, s.playlistIsPublic(ctx, c.PlaylistID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, logo, nil)
	if err != nil {
		return nil, "", err
	}
	if err := checkStreamTarget(ctx, req.URL); err != nil {
		return nil, "", ErrNotFound
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.logoClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", ErrNotFound
	}
	body, err := io.ReadAll(newCapReader(resp.Body, maxLogoBytes))
	if err != nil {
		return nil, "", err
	}
	ctype := http.DetectContentType(body)
	if !logoTypes[ctype] {
		return nil, "", errors.New("logo is not a supported image")
	}
	return body, ctype, nil
}
