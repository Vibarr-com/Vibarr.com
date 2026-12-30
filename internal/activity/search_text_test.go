package activity_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/activity"
)

func TestSearchFindsTitlesWithSymbolsAndAccents(t *testing.T) {
	_, bus, svc := openTestActivity(t)
	ctx := context.Background()
	for id, title := range map[string]string{
		"law":    "Law & Order",
		"elite":  "Élite",
		"moscow": "Москва",
		"quote":  `The "Burbs" <Uncut>`,
		"slash":  `Face\Off`,
		"glob":   "M*A*S*H [1972]?",
	} {
		if _, err := bus.Publish(ctx, "movie.added", map[string]any{"title": title}, "movie", id); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct{ q, want string }{
		{"Law & Order", "law"},
		{"law & ORDER", "law"},
		{"Élite", "elite"},
		{"élite", "elite"},
		{"ÉLITE", "elite"},
		{"Москва", "moscow"},
		{"москва", "moscow"},
		{"МОСКВА", "moscow"},
		{`"burbs"`, "quote"},
		{"<uncut>", "quote"},
		{`face\off`, "slash"},
		{"m*a*s*h [1972]?", "glob"},
		{"*", "glob"},
		{"?", "glob"},
		{"[", "glob"},
		{"]", "glob"},
		{`"title":"law`, "law"},
		{"l*order", ""},
		{"[a-z]", ""},
		{"elite & co", ""},
	} {
		p, err := svc.Search(ctx, activity.Query{Q: tc.q})
		if err != nil {
			t.Fatalf("q=%q: %v", tc.q, err)
		}
		if tc.want == "" {
			if len(p.Items) != 0 {
				t.Errorf("q=%q should match nothing, got %+v", tc.q, p.Items)
			}
			continue
		}
		if len(p.Items) != 1 || p.Items[0].Entity["id"] != tc.want {
			t.Errorf("q=%q: want only %q, got %+v", tc.q, tc.want, p.Items)
		}
	}

	var buf bytes.Buffer
	if n, err := svc.Export(ctx, activity.Query{Q: "Law & Order"}, &buf, "csv", 0); err != nil || n != 1 {
		t.Errorf("export: want 1 row, got %d err=%v", n, err)
	}
}
