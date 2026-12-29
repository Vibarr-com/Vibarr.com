package unpack

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"syscall"
)

// Kind classifies a failure so callers can react to it and show a plain
// explanation to the user.
type Kind int

const (
	// KindIO is an unclassified read or write failure.
	KindIO Kind = iota
	// KindPasswordRequired means the archive is encrypted and no password was given.
	KindPasswordRequired
	// KindWrongPassword means none of the supplied passwords opens the archive.
	KindWrongPassword
	// KindMissingVolume means a volume of a multi-volume set is absent.
	KindMissingVolume
	// KindCorrupt means archive data failed a checksum or could not be decoded.
	KindCorrupt
	// KindUnsupported means the archive uses a format or feature this package cannot read.
	KindUnsupported
	// KindDiskFull means there is not enough free space for the unpacked data.
	KindDiskFull
	// KindCancelled means the context was cancelled.
	KindCancelled
	// KindUnsafe means the archive holds an entry that must never be written
	// (path traversal, links, device files).
	KindUnsafe
	// KindTooLarge means a size or entry-count ceiling was exceeded.
	KindTooLarge
	// KindFake means the payload is a known fake-release pattern.
	KindFake
	// KindNoTool means the archive needs an external unpack tool and none is installed.
	KindNoTool
)

// Error is the error type returned by this package.
type Error struct {
	Kind    Kind
	Archive string // base name of the archive being processed
	Volume  string // base name of the volume involved, when known
	Entry   string // archive entry involved, when known
	Detail  string // extra plain-language detail
	Err     error  // underlying cause, when any
	// ToolMayHelp marks a KindUnsupported archive that is a recognised
	// format using a feature only an external tool can read.
	ToolMayHelp bool
}

// LocalFault reports whether the failure is caused by this installation
// rather than by the release: no tool for the format, a tool that crashed or
// timed out, a full disk, a permission or path problem, or cancellation. A
// wrong password, damage, a missing volume, an unreadable, unsafe or fake
// archive are faults of the release and return false.
func (e *Error) LocalFault() bool {
	switch e.Kind {
	case KindIO, KindDiskFull, KindCancelled, KindNoTool:
		return true
	}
	return false
}

// IsLocalFault reports whether err is the fault of this installation, as
// defined by LocalFault. A release should only be marked bad when it is false.
func IsLocalFault(err error) bool {
	if err == nil {
		return false
	}
	var ue *Error
	if errors.As(err, &ue) {
		return ue.LocalFault()
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, fs.ErrPermission) || isDiskFull(err)
}

func (e *Error) Unwrap() error { return e.Err }

// Error returns a sentence suitable for showing to the user as is.
func (e *Error) Error() string {
	name := e.Archive
	if name == "" {
		name = "the archive"
	}
	switch e.Kind {
	case KindPasswordRequired:
		return fmt.Sprintf("%s is password-protected and no password was supplied", name)
	case KindWrongPassword:
		return fmt.Sprintf("the password supplied for %s is wrong", name)
	case KindMissingVolume:
		if e.Volume != "" {
			return fmt.Sprintf("%s cannot be unpacked because volume %s is missing", name, e.Volume)
		}
		return fmt.Sprintf("%s cannot be unpacked because a volume is missing", name)
	case KindCorrupt:
		return fmt.Sprintf("%s is damaged: %s", name, e.reason("the data does not match its checksum"))
	case KindUnsupported:
		return fmt.Sprintf("%s cannot be unpacked by the built-in unpacker: %s", name, e.reason("unsupported format"))
	case KindDiskFull:
		return fmt.Sprintf("out of disk space while unpacking %s%s", name, e.suffix())
	case KindCancelled:
		return fmt.Sprintf("unpacking %s was cancelled", name)
	case KindUnsafe:
		return fmt.Sprintf("%s was rejected as unsafe: %s", name, e.reason("it holds an entry that must not be written"))
	case KindTooLarge:
		return fmt.Sprintf("%s was rejected: %s", name, e.reason("it unpacks to more data than allowed"))
	case KindFake:
		return fmt.Sprintf("%s looks like a fake release: %s", name, e.reason("it holds no usable files"))
	case KindNoTool:
		return fmt.Sprintf("%s needs an external unpack tool (unrar, 7z or unar) and none is installed: %s", name, e.reason("the built-in unpacker cannot read it"))
	}
	return fmt.Sprintf("unpacking %s failed: %s", name, e.reason("unexpected error"))
}

func (e *Error) reason(fallback string) string {
	switch {
	case e.Detail != "":
		return e.Detail
	case e.Err != nil:
		return e.Err.Error()
	}
	return fallback
}

func (e *Error) suffix() string {
	if e.Detail == "" {
		return ""
	}
	return " (" + e.Detail + ")"
}

// KindOf returns the Kind of err, or KindIO when err did not come from this package.
func KindOf(err error) Kind {
	var ue *Error
	if errors.As(err, &ue) {
		return ue.Kind
	}
	return KindIO
}

// IsKind reports whether err is an *Error of the given kind.
func IsKind(err error, kind Kind) bool {
	var ue *Error
	return errors.As(err, &ue) && ue.Kind == kind
}

// isDiskFull reports whether err is the operating system saying the disk is full.
func isDiskFull(err error) bool {
	if errors.Is(err, syscall.ENOSPC) {
		return true
	}
	var errno syscall.Errno
	if runtime.GOOS == "windows" && errors.As(err, &errno) {
		// ERROR_HANDLE_DISK_FULL and ERROR_DISK_FULL.
		return errno == 39 || errno == 112
	}
	return false
}

// classify wraps a low-level error that is not format specific.
func classify(archive string, err error) *Error {
	var ue *Error
	if errors.As(err, &ue) {
		if ue.Archive == "" {
			ue.Archive = archive
		}
		return ue
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return &Error{Kind: KindCancelled, Archive: archive, Err: err}
	case isDiskFull(err):
		return &Error{Kind: KindDiskFull, Archive: archive, Detail: "the disk filled up while writing", Err: err}
	}
	return &Error{Kind: KindIO, Archive: archive, Err: err}
}
