package api

import (
	"embed"
	"net/http"
	"strconv"
)

// The HTTP API is versioned by its major version, 1. Within it the contract
// only grows: breaking changes require a new major version. The checked-in
// OpenAPI 3.1 document in openapi.json is the machine-readable contract;
// openapi_test.go keeps it in step with every route registered in server.go.

//go:embed openapi.json openapi_docs.html
var openAPIFS embed.FS

// apiMajorVersion is the version sent in X-API-Version and documented under
// "Versioning and compatibility" in docs/contracts/api.md.
const apiMajorVersion = 1

// handleOpenAPI serves the checked-in OpenAPI 3.1 description. It is public
// (see publicAPIPath) so clients and code generators can read it before they
// hold a credential.
func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	doc, err := openAPIFS.ReadFile("openapi.json")
	if err != nil {
		s.writeErrorCode(w, http.StatusInternalServerError, "internal_error", "the embedded OpenAPI document is unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(doc)
	}
}

// handleOpenAPIDocs serves a self-contained, browsable HTML reference that
// fetches /api/openapi.json. It makes no requests to third-party origins.
func (s *Server) handleOpenAPIDocs(w http.ResponseWriter, r *http.Request) {
	page, err := openAPIFS.ReadFile("openapi_docs.html")
	if err != nil {
		s.writeErrorCode(w, http.StatusInternalServerError, "internal_error", "the embedded API reference is unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-API-Version", strconv.Itoa(apiMajorVersion))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(page)
	}
}
