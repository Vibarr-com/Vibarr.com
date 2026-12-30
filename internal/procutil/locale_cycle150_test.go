package procutil

import (
	"os/exec"
	"strings"
	"testing"
)

func TestCycle150WithCNumericLocaleStripsLCAllPreservesUTF8AndCustomVars(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"LANG=tr_TR.UTF-8",
		"LC_CTYPE=tr_TR.UTF-8",
		"LC_ALL=tr_TR.UTF-8",
		"LC_NUMERIC=de_DE.UTF-8",
		"CUDA_DEVICE_ORDER=PCI_BUS_ID",
	}
	got := WithCNumericLocale(in)
	vals := map[string]string{}
	for _, kv := range got {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			vals[k] = v
		}
	}
	if _, hasLCAll := vals["LC_ALL"]; hasLCAll {
		t.Fatalf("expected LC_ALL to be stripped, got %v", vals)
	}
	if vals["LC_NUMERIC"] != "C" {
		t.Fatalf("expected LC_NUMERIC=C, got %q", vals["LC_NUMERIC"])
	}
	if vals["LANG"] != "tr_TR.UTF-8" || vals["LC_CTYPE"] != "tr_TR.UTF-8" {
		t.Fatalf("expected UTF-8 LANG/LC_CTYPE preserved, got LANG=%q LC_CTYPE=%q", vals["LANG"], vals["LC_CTYPE"])
	}
	if vals["CUDA_DEVICE_ORDER"] != "PCI_BUS_ID" {
		t.Fatalf("expected custom env var preserved, got %v", vals)
	}

	cmd := exec.Command("true")
	cmd.Env = in
	Configure(cmd)
	found := false
	for _, kv := range cmd.Env {
		if kv == "LC_NUMERIC=C" {
			found = true
		}
		if strings.HasPrefix(kv, "LC_ALL=") {
			t.Fatalf("Configure left LC_ALL in cmd.Env: %s", kv)
		}
	}
	if !found {
		t.Fatalf("expected Configure to set LC_NUMERIC=C on cmd.Env")
	}
}
