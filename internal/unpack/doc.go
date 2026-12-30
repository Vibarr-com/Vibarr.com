// Package unpack extracts and repairs downloaded release payloads without any
// external program. It reads RAR (v4 and v5), 7z and ZIP archives, joins plain
// split files, and verifies and repairs PAR2 recovery sets.
//
// Every archive is treated as hostile input: entry names are sanitised, links
// and special files are refused, size and entry-count ceilings are enforced,
// and output is staged in a private directory that only replaces nothing and
// is committed once the whole archive has been read successfully.
package unpack
