package config

import (
	"strings"
	"testing"
)

func TestLoadRejectsAnUnreadableFeatureLock(t *testing.T) {
	dir := t.TempDir()
	keys := []string{
		"VIBARR_DISABLE_DESKTOP", "VIBARR_DISABLE_PINNED_APPS", "VIBARR_DISABLE_CLOUD_DRIVES",
		"VIBARR_DISABLE_MCP", "VIBARR_DISABLE_IPTV", "VIBARR_DISABLE_EXCHANGE",
	}
	for _, key := range keys {
		t.Setenv(key, "")
	}
	for _, key := range keys {
		t.Setenv(key, "ture")
		_, err := Load("", 0, dir)
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s=ture: err = %v, want an error naming the variable", key, err)
		}
		t.Setenv(key, "")
	}

	for _, on := range []string{"1", "TRUE", "Yes", " on "} {
		t.Setenv("VIBARR_DISABLE_MCP", on)
		cfg, err := Load("", 0, dir)
		if err != nil || !cfg.Features.DisableMCP {
			t.Fatalf("VIBARR_DISABLE_MCP=%q: locked=%v err=%v, want locked", on, cfg != nil && cfg.Features.DisableMCP, err)
		}
	}
	for _, off := range []string{"", "0", "False", "no", "OFF"} {
		t.Setenv("VIBARR_DISABLE_MCP", off)
		cfg, err := Load("", 0, dir)
		if err != nil || cfg.Features.DisableMCP {
			t.Fatalf("VIBARR_DISABLE_MCP=%q: locked=%v err=%v, want not locked", off, cfg != nil && cfg.Features.DisableMCP, err)
		}
	}
}
