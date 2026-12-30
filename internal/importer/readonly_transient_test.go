package importer

import (
	"context"
	"os"
	"syscall"
	"testing"
)

func TestReadOnlyFilesystemErrorIsTransient(t *testing.T) {
	cases := []error{
		syscall.EROFS,
		&os.PathError{Op: "open", Path: "/mnt/media/Movie.mkv", Err: syscall.EROFS},
	}
	for _, err := range cases {
		if !isTransientPlaceErr(context.Background(), err) {
			t.Fatalf("expected read-only error %v to be treated as transient", err)
		}
	}
}
