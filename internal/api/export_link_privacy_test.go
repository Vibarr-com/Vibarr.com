package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExportLinkTakeForUserPreservesLinkOnForbiddenAccount(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "test.vbrbak")
	if err := os.WriteFile(archivePath, []byte("encrypted-payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	var st exportLinkStore
	tok, err := st.add(&exportLink{
		path:     archivePath,
		filename: "vibarr-backup.vbrbak",
		size:     17,
		userID:   10,
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	// Wrong account gets forbidden=true, link=nil, and the file + token remain intact for the real owner.
	link, forbidden := st.takeForUser(tok, 20)
	if !forbidden || link != nil {
		t.Fatalf("wrong user takeForUser = (%v, %v), want (nil, true)", link, forbidden)
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("archive file was deleted after forbidden attempt: %v", err)
	}

	// Real owner can still claim the link cleanly.
	link, forbidden = st.takeForUser(tok, 10)
	if forbidden || link == nil || link.path != archivePath {
		t.Fatalf("owner takeForUser = (%+v, %v), want valid link", link, forbidden)
	}

	// Second claim by owner returns (nil, false) since the link is single-use.
	link2, forbidden2 := st.takeForUser(tok, 10)
	if forbidden2 || link2 != nil {
		t.Fatalf("second owner takeForUser = (%+v, %v), want (nil, false)", link2, forbidden2)
	}
}
