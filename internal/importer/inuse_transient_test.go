package importer

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"testing"
)

func TestFileHeldOpenByAnotherProgramIsRetriedNotFailedForGood(t *testing.T) {
	code := syscall.EBUSY
	if runtime.GOOS == "windows" {
		code = syscall.Errno(32)
	}
	cases := []error{
		&os.LinkError{Op: "rename", Old: "staging/Movie.mkv", New: "media/Movie.mkv", Err: code},
		fmt.Errorf("place: %w", &os.PathError{Op: "open", Path: "staging/Movie.mkv", Err: code}),
	}
	for _, err := range cases {
		if !isTransientPlaceErr(context.Background(), err) {
			t.Errorf("%v must be retried: the other program lets go of the file by itself", err)
		}
		if !isLocalImportError(err) {
			t.Errorf("%v is a fault of this machine, never of the release", err)
		}
	}
}
