package iptv

import (
	"testing"
	"time"
)

func TestGuideZoneNamesAreLookedUpOnce(t *testing.T) {
	calls := map[string]int{}
	prev := loadLocation
	loadLocation = func(name string) (*time.Location, error) {
		calls[name]++
		return prev(name)
	}
	defer func() { loadLocation = prev }()

	for i := 0; i < 5; i++ {
		got, err := ParseXMLTVTime("20261211120000 Europe/Paris")
		if err != nil {
			t.Fatal(err)
		}
		if want := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Fatalf("got %v want %v", got, want)
		}
		if _, err := ParseXMLTVTime("20261211120000 Nowhere/Unknown"); err == nil {
			t.Fatal("unknown zone accepted")
		}
	}
	if calls["Europe/Paris"] > 1 || calls["Nowhere/Unknown"] > 1 {
		t.Fatalf("zone database read %v times", calls)
	}
}
