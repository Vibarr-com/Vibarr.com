package unpack

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

// Tool is an optional command-line program the unpacker can fall back on.
type Tool struct {
	Name    string // executable name looked for
	Purpose string // what it is used for
	Found   bool
	Path    string
	Version string
}

// Engines describes what can unpack and repair downloads on this machine.
type Engines struct {
	// Formats the built-in readers handle with nothing installed.
	NativeFormats []string
	// NativeRepair is true: PAR2 verification and repair are built in.
	NativeRepair bool
	// Tools are the optional external fallbacks and whether each was found.
	Tools []Tool
}

var reVersion = regexp.MustCompile(`\d+\.\d+(\.\d+)?`)

// DetectEngines reports the built-in capabilities and looks for the optional
// fallback tools with FindTool, reporting where each was found and its version.
func DetectEngines(ctx context.Context) Engines {
	engines := Engines{NativeFormats: []string{"RAR4", "RAR5", "7z", "ZIP", "split files"}, NativeRepair: true}
	probes := []struct {
		names   []string
		purpose string
		args    []string
	}{
		{[]string{"unrar"}, "RAR fallback", nil},
		{[]string{"7zz", "7z", "7za"}, "7z, ZIP and RAR fallback", nil},
		{[]string{"unar"}, "RAR, 7z and ZIP fallback", []string{"-version"}},
		{[]string{"par2"}, "PAR2 repair fallback", []string{"-V"}},
	}
	for _, probe := range probes {
		tool := Tool{Name: probe.names[0], Purpose: probe.purpose}
		if name, path := lookTool(probe.names); path != "" {
			tool.Name, tool.Path, tool.Found = name, path, true
			tool.Version = toolVersion(ctx, path, probe.args)
		}
		engines.Tools = append(engines.Tools, tool)
	}
	return engines
}

// toolVersion runs a tool so it prints its banner and returns the first
// version number in the output.
func toolVersion(ctx context.Context, path string, args []string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	procutil.Configure(cmd)
	defer procutil.TieToParentLifetime(cmd)()
	out, _ := cmd.CombinedOutput()
	if len(out) > 4096 {
		out = out[:4096]
	}
	return reVersion.FindString(string(out))
}

// Summary returns one plain sentence describing what is available, suitable
// for a health page.
func (e Engines) Summary() string {
	var found, missing []string
	for _, t := range e.Tools {
		if t.Found {
			found = append(found, strings.TrimSpace(t.Name+" "+t.Version))
		} else {
			missing = append(missing, t.Name)
		}
	}
	s := "Unpacking (" + strings.Join(e.NativeFormats, ", ") + ") and PAR2 repair are built in; no extra program is required."
	if len(found) > 0 {
		s += " Optional fallback tools found: " + strings.Join(found, ", ") + "."
	}
	if len(missing) > 0 {
		s += " Not installed (only needed for unusual archives): " + strings.Join(missing, ", ") + "."
	}
	return s
}
