package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Every VIBARR_* variable the program reads must be explained in README.md.
func TestReadmeListsEveryEnvironmentVariable(t *testing.T) {
	root := filepath.Join("..", "..")
	nameRe := regexp.MustCompile(`VIBARR_[A-Z0-9]+(?:_[A-Z0-9]+)*`)
	documented := map[string]bool{}
	for _, docFile := range []string{"README.md", filepath.Join("docs", "CONFIGURATION.md")} {
		data, rerr := os.ReadFile(filepath.Join(root, docFile))
		if rerr != nil {
			if docFile == "README.md" {
				t.Fatalf("read %s: %v", docFile, rerr)
			}
			continue
		}
		for _, name := range nameRe.FindAllString(string(data), -1) {
			documented[name] = true
		}
	}

	used := map[string]string{}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, loc := range nameRe.FindAllIndex(src, -1) {
				// "__VIBARR_BASE__" is a name inside the web page, not an environment variable.
				if loc[0] > 0 && src[loc[0]-1] == '_' {
					continue
				}
				name := string(src[loc[0]:loc[1]])
				if _, seen := used[name]; !seen {
					used[name] = path
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
	}
	if len(used) < 20 {
		t.Fatalf("found only %d variables in the source; the scan is broken", len(used))
	}

	var missing []string
	for name, path := range used {
		if !documented[name] {
			missing = append(missing, name+" (first seen in "+path+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("README.md does not explain these environment variables:\n  %s", strings.Join(missing, "\n  "))
	}
}
