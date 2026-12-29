package web_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	formCtrlRe   = regexp.MustCompile(`(?s)<(input|select|textarea)\b([^>]*?)>`)
	idAttrRe     = regexp.MustCompile(`\bid\s*=`)
	nameAttrRe   = regexp.MustCompile(`\bname\s*=`)
	staticIDRe   = regexp.MustCompile(`\bid\s*=\s*"([^"{]+)"`)
	htmlCommRe   = regexp.MustCompile(`(?s)<!--.*?-->`)
	eachStaticRe = regexp.MustCompile(`\{#each\b|\{/each\}|\bid\s*=\s*"([^"{]+)"`)
)

// TestEverySvelteFormControlHasIDOrName preserves the original test symbol while enforcing BOTH id and name.
func TestEverySvelteFormControlHasIDOrName(t *testing.T) {
	TestEverySvelteFormControlHasIDAndName(t)
}

// TestEverySvelteFormControlHasIDAndName guards against regressions where form controls lack
// accessibility/autofill id or name attributes (flagged by Chrome DevTools Issues).
func TestEverySvelteFormControlHasIDAndName(t *testing.T) {
	srcDir := filepath.Join("..", "..", "frontend", "src")
	var violations []string
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".svelte") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		text := string(raw)
		for _, loc := range formCtrlRe.FindAllStringSubmatchIndex(text, -1) {
			tag := text[loc[0]:loc[1]]
			if !idAttrRe.MatchString(tag) || !nameAttrRe.MatchString(tag) {
				line := 1 + strings.Count(text[:loc[0]], "\n")
				violations = append(violations, filepath.Base(path)+":"+itoa(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("found %d Svelte form control(s) missing id or name: %s", len(violations), strings.Join(violations, ", "))
	}
}

// TestNoDuplicateStaticIDsPerFile prevents duplicate static id="..." attributes inside any Svelte component.
func TestNoDuplicateStaticIDsPerFile(t *testing.T) {
	srcDir := filepath.Join("..", "..", "frontend", "src")
	var dupes []string
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".svelte") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		text := string(raw)
		seen := map[string]int{}
		for _, m := range staticIDRe.FindAllStringSubmatchIndex(text, -1) {
			val := text[m[2]:m[3]]
			line := 1 + strings.Count(text[:m[0]], "\n")
			if prev, ok := seen[val]; ok {
				dupes = append(dupes, filepath.Base(path)+": id="+val+" (L"+itoa(prev)+" & L"+itoa(line)+")")
			} else {
				seen[val] = line
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}
	if len(dupes) > 0 {
		t.Fatalf("duplicate static DOM IDs detected: %s", strings.Join(dupes, ", "))
	}
}

func findStaticIDsInsideEach(text string) []string {
	clean := htmlCommRe.ReplaceAllString(text, "")
	depth := 0
	var bad []string
	for _, m := range eachStaticRe.FindAllStringSubmatchIndex(clean, -1) {
		tok := clean[m[0]:m[1]]
		switch {
		case strings.HasPrefix(tok, "{#each"):
			depth++
		case tok == "{/each}":
			if depth > 0 {
				depth--
			}
		case depth > 0:
			line := 1 + strings.Count(clean[:m[0]], "\n")
			bad = append(bad, "L"+itoa(line)+" id="+clean[m[2]:m[3]])
		}
	}
	return bad
}

// TestNoStaticIDInsideEach forbids literal id="..." inside {#each} blocks so iterated rows never emit duplicate DOM IDs.
func TestNoStaticIDInsideEach(t *testing.T) {
	// Self-test the scanner so the guard cannot silently pass.
	if got := findStaticIDsInsideEach(`{#each items as x}<input id="dup" name="a">{/each}`); len(got) != 1 {
		t.Fatalf("guard self-test failed: expected 1 match, got %v", got)
	}
	if got := findStaticIDsInsideEach(`{#each items as x}<input id="ok-{x.id}" name="a">{/each}`); len(got) != 0 {
		t.Fatalf("guard false-positive on dynamic id: %v", got)
	}

	srcDir := filepath.Join("..", "..", "frontend", "src")
	var violations []string
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".svelte") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for _, v := range findStaticIDsInsideEach(string(raw)) {
			violations = append(violations, filepath.Base(path)+":"+v)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("static id inside {#each} (use dynamic id=\"x-{key}\"): %s", strings.Join(violations, ", "))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
