package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// When the media drive is offline, every file looks unreadable. That must not file issues
// that lead to replacing good files.
func TestHealthScanSkipsFilesThatAreNotThere(t *testing.T) {
	installStubFFprobe(t)
	e := newMediaHealthTestEnv(t)
	seedHealthMovie(t, e, "Offline Film", "Movies/Offline Film/Offline.mkv")

	rec := e.do(http.MethodPost, "/api/v1/issues/scan", "", e.owner)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan = %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Scanned  int                  `json:"scanned"`
		Missing  int                  `json:"missing"`
		Findings []mediaHealthFinding `json:"findings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 || res.Scanned != 0 || res.Missing != 1 {
		t.Errorf("scan of a missing file = %+v, want no findings and one missing file", res)
	}
	var issues int
	if err := e.s.db.Main.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM media_issues").Scan(&issues); err != nil {
		t.Fatal(err)
	}
	if issues != 0 {
		t.Errorf("%d issues filed for a file that is not there", issues)
	}
}

// Each scan carries on after the previous one, then starts over once everything was checked.
func TestHealthScanCoversTheWholeLibrary(t *testing.T) {
	installStubFFprobe(t)
	e := newMediaHealthTestEnv(t)
	const files = 10
	for i := range files {
		rel := fmt.Sprintf("Movies/Film %d/Film.mkv", i)
		seedHealthMovie(t, e, fmt.Sprintf("Film %d", i), rel)
		e.writeFile(rel, []byte("CORRUPT"))
	}
	scan := func() (rels []string, remaining int) {
		t.Helper()
		rec := e.do(http.MethodPost, "/api/v1/issues/scan", `{"limit":4}`, e.owner)
		if rec.Code != http.StatusOK {
			t.Fatalf("scan = %d: %s", rec.Code, rec.Body.String())
		}
		var res struct {
			Remaining int                  `json:"remaining"`
			Findings  []mediaHealthFinding `json:"findings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		for _, f := range res.Findings {
			rels = append(rels, f.RelPath)
		}
		return rels, res.Remaining
	}
	seen := map[string]bool{}
	for _, want := range []int{6, 2, 0} {
		rels, remaining := scan()
		if remaining != want {
			t.Errorf("remaining = %d, want %d", remaining, want)
		}
		for _, rel := range rels {
			seen[rel] = true
		}
	}
	if len(seen) != files {
		t.Errorf("three scans of four covered %d of %d files", len(seen), files)
	}
	if rels, remaining := scan(); len(rels) != 4 || remaining != 6 {
		t.Errorf("scan after full cover checked %d files with %d left, want it to start over", len(rels), remaining)
	}
}
