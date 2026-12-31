package api

import (
	"net/http"

	"github.com/vibarr/vibarr/internal/auth"
)

// discardResponse swallows whatever an auth gate writes while a stream is being re-checked.
type discardResponse struct{ h http.Header }

func (d discardResponse) Header() http.Header       { return d.h }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}

// streamStillAuthorized re-runs the route's own auth gate for a long-lived stream. Authentication is
// otherwise only checked when the stream opens, so a signed-out, disabled, demoted or key-revoked
// caller would keep receiving events for as long as the socket stays up. The role must also be the
// one the stream was opened with, because event filtering is decided per role at connect time.
func (s *Server) streamStillAuthorized(r *http.Request, ownerOnly bool, role string) bool {
	ok := false
	check := func(_ http.ResponseWriter, rr *http.Request) {
		u, has := auth.UserFromContext(rr.Context())
		ok = has && u != nil && u.Role == role && (ownerOnly || u.IsOwner() || !s.isLockdownEnabled(rr.Context()))
	}
	gate := s.auth.Require
	if ownerOnly {
		gate = s.auth.RequireOwner
	}
	gate(check)(discardResponse{h: http.Header{}}, r)
	return ok
}
