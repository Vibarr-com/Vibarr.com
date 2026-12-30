//go:build !windows

package api

func listDrives() (local, network []string) { return nil, nil }
