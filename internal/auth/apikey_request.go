package auth

import "net/http"

// APIKeyFromRequest returns the Vibarr API key a request carries (X-Api-Key, or Authorization:
// Bearer vbr_...), or "" when it carries none. It does not check that the key is valid.
func APIKeyFromRequest(r *http.Request) string { return extractAPIKey(r) }
