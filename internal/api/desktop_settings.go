package api

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	hexColorRe         = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	allowedDesktopIcon = map[string]bool{
		"globe": true, "server": true, "film": true, "tv": true, "chat": true,
		"cloud": true, "shield": true, "home": true, "harddrive": true,
		"code": true, "music": true, "download": true, "folder": true,
	}
	allowedDesktopWidgets = map[string]bool{
		"search": true, "continue_watching": true, "watchers": true, "notes": true,
		"downloads": true, "drives": true, "pinned": true, "upcoming": true, "health": true,
		"clock": true, "icons": true,
	}
)

func jsonUnmarshalFloat(raw string, dst *float64) error {
	return json.Unmarshal([]byte(raw), dst)
}

func stripControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func validateDesktopNotes(raw any) (string, string) {
	s, ok := raw.(string)
	if !ok {
		return "", "desktop_notes must be a string"
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
	if utf8.RuneCountInString(cleaned) > 4000 {
		return "", "desktop_notes must be 4000 characters or fewer"
	}
	return cleaned, ""
}

func validateDesktopPinnedApps(raw any) ([]map[string]string, string) {
	items, ok := raw.([]any)
	if !ok {
		return nil, "desktop_pinned_apps must be an array"
	}
	if len(items) > 16 {
		return nil, "desktop_pinned_apps supports at most 16 shortcuts"
	}
	out := make([]map[string]string, 0, len(items))
	seenIDs := map[string]bool{}
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, "each desktop pinned app must be an object"
		}
		idRaw, _ := m["id"].(string)
		id := stripControlChars(idRaw)
		if id == "" || len(id) > 64 || seenIDs[id] {
			return nil, "each desktop pinned app must have a unique id"
		}
		seenIDs[id] = true

		lblRaw, _ := m["label"].(string)
		lbl := stripControlChars(lblRaw)
		if lbl == "" || utf8.RuneCountInString(lbl) > 40 {
			return nil, "pinned app label must be 1 to 40 characters"
		}

		urlRaw, _ := m["url"].(string)
		uStr := strings.TrimSpace(urlRaw)
		if uStr == "" || len(uStr) > 512 || strings.ContainsAny(uStr, " \t\r\n") {
			return nil, "pinned app URL must be a valid http:// or https:// URL (512 characters or fewer)"
		}
		parsed, err := url.Parse(uStr)
		if err != nil || (!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) || parsed.Host == "" || parsed.User != nil {
			return nil, "pinned app URL must use http:// or https:// with a valid host and no embedded credentials"
		}

		iconRaw, _ := m["icon"].(string)
		icon := strings.ToLower(strings.TrimSpace(iconRaw))
		if !allowedDesktopIcon[icon] {
			icon = "globe"
		}
		out = append(out, map[string]string{
			"id":    id,
			"label": lbl,
			"url":   uStr,
			"icon":  icon,
		})
	}
	return out, ""
}

func validateDesktopPrefs(raw any) (map[string]any, string) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, "desktop_prefs must be an object"
	}
	out := map[string]any{}
	if v, ok := m["wallpaper_mode"]; ok {
		s, ok := v.(string)
		s = strings.ToLower(strings.TrimSpace(s))
		if !ok || (s != "fanart" && s != "gradient" && s != "solid" && s != "custom") {
			return nil, "wallpaper_mode must be fanart, gradient, solid, or custom"
		}
		out["wallpaper_mode"] = s
	}
	if v, ok := m["wallpaper_preset"]; ok {
		s, ok := v.(string)
		s = stripControlChars(s)
		if !ok || len(s) > 40 {
			return nil, "wallpaper_preset must be 40 characters or fewer"
		}
		out["wallpaper_preset"] = s
	}
	if v, ok := m["wallpaper_color"]; ok {
		s, ok := v.(string)
		s = strings.TrimSpace(s)
		if !ok || !hexColorRe.MatchString(s) {
			return nil, "wallpaper_color must be a 6-digit hex color like #0b1220"
		}
		out["wallpaper_color"] = s
	}
	if v, ok := m["wallpaper_blur"]; ok {
		f, ok := v.(float64)
		if !ok || f < 0 || f > 24 {
			return nil, "wallpaper_blur must be between 0 and 24"
		}
		out["wallpaper_blur"] = int(f)
	}
	if v, ok := m["wallpaper_dim"]; ok {
		f, ok := v.(float64)
		if !ok || f < 20 || f > 90 {
			return nil, "wallpaper_dim must be between 20 and 90"
		}
		out["wallpaper_dim"] = int(f)
	}
	if v, ok := m["auto_hide_dock"]; ok {
		b, ok := v.(bool)
		if !ok {
			return nil, "auto_hide_dock must be a boolean"
		}
		out["auto_hide_dock"] = b
	}
	if v, ok := m["zen_mode"]; ok {
		b, ok := v.(bool)
		if !ok {
			return nil, "zen_mode must be a boolean"
		}
		out["zen_mode"] = b
	}
	if v, ok := m["floating_windows"]; ok {
		b, ok := v.(bool)
		if !ok {
			return nil, "floating_windows must be a boolean"
		}
		out["floating_windows"] = b
	}
	if v, ok := m["inactivity_lock_min"]; ok {
		f, ok := v.(float64)
		if !ok || f < 0 || f > 120 {
			return nil, "inactivity_lock_min must be between 0 and 120"
		}
		out["inactivity_lock_min"] = int(f)
	}
	if v, ok := m["widgets"]; ok {
		wm, ok := v.(map[string]any)
		if !ok {
			return nil, "widgets must be an object"
		}
		cleanW := map[string]bool{}
		for wk, wv := range wm {
			if !allowedDesktopWidgets[wk] {
				continue
			}
			wb, ok := wv.(bool)
			if !ok {
				return nil, "widget visibility values must be booleans"
			}
			cleanW[wk] = wb
		}
		out["widgets"] = cleanW
	}
	return out, ""
}
