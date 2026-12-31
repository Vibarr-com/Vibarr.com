//go:build !unix

package main

import "io"

func restoreConfigDirOwnership(string, io.Writer) {}
