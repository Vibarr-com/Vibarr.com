package downloads

import (
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

const maxLinkLen = 8192

var (
	ErrInvalidLink = errors.New("release link is not a valid download URL")

	blockedLinkHosts = map[string]bool{
		"metadata.google.internal": true,
		"metadata":                 true,
		"instance-data":            true,
	}
)

// ValidateReleaseLink checks that a server-cached indexer link is safe to hand off to a download client.
// Allows http/https (including LAN/loopback for Prowlarr/Jackett) and magnet:?xt=urn:btih:... for torrents only.
// Rejects control characters, credentials in URL, cloud metadata/link-local hosts, and non-http(s)/magnet schemes.
func ValidateReleaseLink(protocol, link string) error {
	if link == "" || len(link) > maxLinkLen {
		return ErrInvalidLink
	}
	for _, r := range link {
		if r < 0x20 || r == 0x7f {
			return ErrInvalidLink
		}
	}
	u, err := url.Parse(link)
	if err != nil {
		return ErrInvalidLink
	}
	switch strings.ToLower(u.Scheme) {
	case "magnet":
		if protocol != "torrent" {
			return ErrInvalidLink
		}
		if ExtractBTIHHex(link) == "" {
			return ErrInvalidLink
		}
		return nil
	case "http", "https":
	default:
		return ErrInvalidLink
	}
	if u.Host == "" || u.User != nil {
		return ErrInvalidLink
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || blockedLinkHosts[host] {
		return ErrInvalidLink
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return ErrInvalidLink
		}
	}
	return nil
}

// ExtractBTIHHex parses a magnet URI's xt=urn:btih:<hash> (preferred, supports 40-char hex and
// 32-char base32) or BitTorrent v2 xt=urn:btmh:1220<64-char-hex> (returning the 40-char truncated
// ID) into a 40-char lowercase hex info-hash.
func ExtractBTIHHex(magnetLink string) string {
	u, err := url.Parse(magnetLink)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return ""
	}
	var v2Trunc string
	for _, xt := range u.Query()["xt"] {
		low := strings.ToLower(strings.TrimSpace(xt))
		if strings.HasPrefix(low, "urn:btih:") {
			raw := strings.TrimPrefix(low, "urn:btih:")
			if len(raw) == 40 {
				if _, err := hex.DecodeString(raw); err == nil {
					return raw
				}
			}
			if len(raw) == 32 {
				dec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(raw))
				if err == nil && len(dec) == 20 {
					return hex.EncodeToString(dec)
				}
			}
		} else if strings.HasPrefix(low, "urn:btmh:1220") && v2Trunc == "" {
			raw := strings.TrimPrefix(low, "urn:btmh:1220")
			if len(raw) == 64 {
				if _, err := hex.DecodeString(raw); err == nil {
					v2Trunc = raw[:40]
				}
			}
		}
	}
	return v2Trunc
}
