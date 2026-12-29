package downloads

import "testing"

func FuzzNewznabXMLError(f *testing.F) {
	f.Add([]byte(`<?xml version="1.0"?><error code="100" description="Incorrect user credentials"/>`))
	f.Add([]byte(`<html><head><meta name="password" content="x"></head></html>`))
	f.Add([]byte(`<error`))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, head []byte) {
		_ = extractNewznabXMLError(head)
	})
}
