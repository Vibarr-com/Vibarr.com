package db

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// /mnt/user is a FUSE mount, and Vibarr refuses to start with its databases on one.
func TestUnraidTemplateNeverSuggestsAConfigFolderVibarrRefuses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "unraid-template.xml"))
	if err != nil {
		t.Fatal(err)
	}
	var tpl struct {
		Description string `xml:"Description"`
		Configs     []struct {
			Target      string `xml:"Target,attr"`
			Default     string `xml:"Default,attr"`
			Description string `xml:"Description,attr"`
			Required    string `xml:"Required,attr"`
			Value       string `xml:",chardata"`
		} `xml:"Config"`
	}
	if err := xml.Unmarshal(raw, &tpl); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range tpl.Configs {
		if c.Target != "/config" {
			continue
		}
		found = true
		for _, path := range []string{c.Default, c.Value} {
			if strings.HasPrefix(path, "/mnt/user/") {
				t.Errorf("the template fills in %s for /config, where Vibarr does not start", path)
			}
		}
		if c.Required != "true" {
			t.Error("the /config path must stay required, or the databases end up inside the container")
		}
		if !strings.Contains(c.Description, "does not start on a /mnt/user path") {
			t.Errorf("the /config help does not say that /mnt/user does not work: %s", c.Description)
		}
	}
	if !found {
		t.Fatal("the template has no /config path")
	}
	if !strings.Contains(tpl.Description, "not /mnt/user") {
		t.Error("the template description does not say that /config must not be on /mnt/user")
	}
}
