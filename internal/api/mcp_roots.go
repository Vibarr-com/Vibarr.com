package api

import (
	"context"

	"github.com/vibarr/vibarr/internal/mcp"
)

// mcpLibraryRoots lists the library folders MCP scans may walk; the main folder uses the
// configured media directory.
func (s *Server) mcpLibraryRoots(ctx context.Context) []mcp.LibraryRoot {
	if s.library == nil {
		return nil
	}
	roots, err := s.library.ListRoots(ctx)
	if err != nil {
		return nil
	}
	out := make([]mcp.LibraryRoot, 0, len(roots))
	for _, r := range roots {
		path := r.Path
		if r.IsMain {
			path = s.configuredMediaDirCtx(ctx)
		}
		out = append(out, mcp.LibraryRoot{ID: string(r.ID), Label: r.Label, Path: path, IsMain: r.IsMain})
	}
	return out
}
