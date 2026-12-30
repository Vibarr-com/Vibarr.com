package unpack

import (
	"slices"
	"testing"
)

func TestExternalToolsNeverCreateLinks(t *testing.T) {
	want := map[string]string{"unrar": "-ol-", "7zz": "-snl-"}
	for _, tool := range externalTools {
		flag, ok := want[tool.names[0]]
		if !ok {
			continue
		}
		args := tool.args("a.rar", "/stage", "")
		end := slices.Index(args, "--")
		if end < 0 || !slices.Contains(args[:end], flag) {
			t.Errorf("%s args %v lack %s before --", tool.names[0], args, flag)
		}
	}
}
