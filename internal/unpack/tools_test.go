package unpack

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// isolateTools points tool discovery at empty temporary folders and returns
// the bundled-tools folder next to the pretend executable, the one inside the
// pretend configuration folder, and a pretend system folder.
func isolateTools(t *testing.T) (bundled, config, system string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub tools are shell scripts")
	}
	root := t.TempDir()
	bundled = filepath.Join(root, "app", toolsDirName)
	configDir := filepath.Join(root, "config")
	config = filepath.Join(configDir, toolsDirName)
	system = filepath.Join(root, "system")
	for _, dir := range []string{bundled, config, system} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prevExe, prevSystem := executablePath, systemToolDirs
	executablePath = func() (string, error) { return filepath.Join(root, "app", "vibarr"), nil }
	systemToolDirs = func() []string { return []string{"", ".", "relative/bin", system} }
	SetToolsConfigDir(configDir)
	ExcludeToolDirs()
	t.Cleanup(func() {
		executablePath, systemToolDirs = prevExe, prevSystem
		SetToolsConfigDir("")
		ExcludeToolDirs()
	})
	return bundled, config, system
}

// stubTool writes an executable shell script named name into dir.
func stubTool(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFindToolSearchOrder(t *testing.T) {
	bundled, config, system := isolateTools(t)
	if _, found := FindTool("par2"); found {
		t.Fatal("nothing is installed yet")
	}
	inSystem := stubTool(t, system, "par2", "exit 0")
	if got, _ := FindTool("par2"); got != inSystem {
		t.Fatalf("expected the system copy, got %q", got)
	}
	inConfig := stubTool(t, config, "par2", "exit 0")
	if got, _ := FindTool("par2"); got != inConfig {
		t.Fatalf("the configuration folder should come before system folders, got %q", got)
	}
	inBundle := stubTool(t, bundled, "par2", "exit 0")
	if got, _ := FindTool("par2"); got != inBundle {
		t.Fatalf("the folder next to the executable should come first, got %q", got)
	}
}

func TestFindToolAcceptsOnlyRegularExecutables(t *testing.T) {
	bundled, config, system := isolateTools(t)
	if err := os.WriteFile(filepath.Join(bundled, "unrar"), []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(config, "unrar"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, found := FindTool("unrar"); found {
		t.Fatal("a plain file and a folder must not be accepted as tools")
	}
	good := stubTool(t, system, "unrar", "exit 0")
	if got, _ := FindTool("unrar"); got != good {
		t.Fatalf("expected %q, got %q", good, got)
	}
	for _, bad := range []string{"", "../unrar", "sub/unrar", `sub\unrar`} {
		if _, found := FindTool(bad); found {
			t.Fatalf("%q must not resolve", bad)
		}
	}
}

func TestFindToolNeverUsesExcludedOrRelativeFolders(t *testing.T) {
	_, _, system := isolateTools(t)
	stubTool(t, system, "7zz", "exit 0")
	ExcludeToolDirs(filepath.Dir(system))
	if _, found := FindTool("7zz"); found {
		t.Fatal("a tool inside an excluded folder must be ignored")
	}

	cwd := t.TempDir()
	stubTool(t, cwd, "unar", "exit 0")
	t.Chdir(cwd)
	if _, found := FindTool("unar"); found {
		t.Fatal("the current folder must never be searched")
	}
}

func TestDetectEnginesReportsPathAndVersion(t *testing.T) {
	_, config, _ := isolateTools(t)
	par2 := stubTool(t, config, "par2", `echo "par2 version 0.8.1"`)
	engines := DetectEngines(context.Background())
	if !engines.NativeRepair || len(engines.NativeFormats) == 0 {
		t.Fatalf("built-in capabilities missing: %+v", engines)
	}
	var found *Tool
	missing := 0
	for i := range engines.Tools {
		if engines.Tools[i].Found {
			found = &engines.Tools[i]
		} else {
			missing++
		}
	}
	if found == nil || found.Name != "par2" || found.Path != par2 || found.Version != "0.8.1" || missing != 3 {
		t.Fatalf("unexpected tools: %+v", engines.Tools)
	}
	summary := engines.Summary()
	for _, want := range []string{"built in", "par2 0.8.1", "unrar"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary %q should mention %q", summary, want)
		}
	}
}
