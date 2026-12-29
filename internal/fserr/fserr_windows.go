//go:build windows

package fserr

var (
	diskFullCodes    = windowsDiskFull
	crossDeviceCodes = windowsCrossDevice
	readOnlyCodes    = windowsReadOnly
	unsupportedCodes = windowsUnsupported
	inUseCodes       = windowsInUse
)
