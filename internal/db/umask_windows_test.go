//go:build windows

package db

func setUmaskForTest(mask int) int { return mask }
