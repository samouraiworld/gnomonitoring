package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/stretchr/testify/assert"
)

var dummyOKHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
})

// TestCorsThenAuth_OptionsPreflight_NoAuthHeader reproduces the production bug:
// a CORS preflight OPTIONS request never carries an Authorization header, so
// the Clerk middleware alone would return 403 with no CORS
// headers, before the wrapped handler's own OPTIONS branch ever runs.
func TestCorsThenAuth_OptionsPreflight_NoAuthHeader(t *testing.T) {
	internal.Config.DevMode = false
	internal.Config.AllowedOrigins = []string{"https://app.example.com"}
	defer func() {
		internal.Config.DevMode = false
		internal.Config.AllowedOrigins = nil
	}()

	_, clerkClient := newTestClerk(t)
	protected := clerkClient.Middleware
	handler := corsThenAuth(dummyOKHandler, protected)

	req := httptest.NewRequest(http.MethodOptions, "/users", nil)
	req.Header.Set("Origin", "https://app.example.com")
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)
	res := w.Result()
	defer res.Body.Close()

	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "https://app.example.com", res.Header.Get("Access-Control-Allow-Origin"))
}

// TestCorsThenAuth_NonOptionsWithoutAuth_StillRejected verifies the fix doesn't
// bypass auth: a real request without an Authorization header is still
// rejected by the Clerk middleware, but the response still carries CORS headers.
func TestCorsThenAuth_NonOptionsWithoutAuth_StillRejected(t *testing.T) {
	internal.Config.DevMode = false
	internal.Config.AllowedOrigins = []string{"https://app.example.com"}
	defer func() {
		internal.Config.DevMode = false
		internal.Config.AllowedOrigins = nil
	}()

	_, clerkClient := newTestClerk(t)
	protected := clerkClient.Middleware
	handler := corsThenAuth(dummyOKHandler, protected)

	req := httptest.NewRequest(http.MethodGet, "/users", nil)
	req.Header.Set("Origin", "https://app.example.com")
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)
	res := w.Result()
	defer res.Body.Close()

	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	assert.Equal(t, "https://app.example.com", res.Header.Get("Access-Control-Allow-Origin"))
}

// withAllowedOrigins sets allow_origin for one test.
func withAllowedOrigins(t *testing.T, origins ...string) {
	t.Helper()
	prev := internal.Config.AllowedOrigins
	internal.Config.AllowedOrigins = origins
	t.Cleanup(func() { internal.Config.AllowedOrigins = prev })
}

func corsResponse(origin string, calls int) http.Header {
	req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	for range calls {
		EnableCORS(w, req)
	}
	return w.Header()
}

// With one configured origin, a foreign Origin used to get the configured
// origin back anyway. It must get no allow header at all.
func TestEnableCORS_SingleOriginForeignRequestGetsNoAllowHeader(t *testing.T) {
	withAllowedOrigins(t, "https://memba.club")

	h := corsResponse("https://evil.example", 1)
	assert.Empty(t, h.Values("Access-Control-Allow-Origin"))
	assert.Equal(t, []string{"Origin"}, h.Values("Vary"))
}

func TestEnableCORS_ExactMatch(t *testing.T) {
	withAllowedOrigins(t, "https://memba.club", "https://panel.example.com")

	for _, tc := range []struct {
		name, origin, want string
	}{
		{"first configured origin", "https://memba.club", "https://memba.club"},
		{"second configured origin", "https://panel.example.com", "https://panel.example.com"},
		{"foreign origin", "https://evil.example", ""},
		{"configured origin as a prefix", "https://memba.club.evil.example", ""},
		{"other scheme", "http://memba.club", ""},
		{"no Origin header", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := corsResponse(tc.origin, 1)
			assert.Equal(t, tc.want, h.Get("Access-Control-Allow-Origin"))
			assert.Equal(t, "Origin", h.Get("Vary"))
			assert.Empty(t, h.Get("Access-Control-Allow-Credentials"))
		})
	}
}

// "*" is an explicit wildcard (dev chain template), never a reflected Origin.
func TestEnableCORS_Wildcard(t *testing.T) {
	withAllowedOrigins(t, "*")

	assert.Equal(t, "*", corsResponse("https://anything.example", 1).Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "*", corsResponse("", 1).Get("Access-Control-Allow-Origin"))
}

func TestEnableCORS_NoConfiguredOrigin(t *testing.T) {
	withAllowedOrigins(t)

	h := corsResponse("https://memba.club", 1)
	assert.Empty(t, h.Values("Access-Control-Allow-Origin"))
	assert.Equal(t, "Origin", h.Get("Vary"))
}

// EnableCORS runs twice on a protected route (corsThenAuth, then the handler):
// Vary must still name Origin once, and an existing Vary value must stay.
func TestEnableCORS_VaryOriginAddedOnce(t *testing.T) {
	withAllowedOrigins(t, "https://memba.club")

	assert.Equal(t, []string{"Origin"}, corsResponse("https://memba.club", 2).Values("Vary"))

	w := httptest.NewRecorder()
	w.Header().Set("Vary", "Accept-Encoding")
	req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	EnableCORS(w, req)
	EnableCORS(w, req)
	assert.Equal(t, []string{"Accept-Encoding", "Origin"}, w.Header().Values("Vary"))
}

// A preflight from a foreign origin on a protected route still answers 200
// (corsThenAuth short-circuits OPTIONS) but carries no allow header, so the
// browser blocks the real request.
func TestCorsThenAuth_PreflightFromForeignOrigin(t *testing.T) {
	withAllowedOrigins(t, "https://app.example.com")

	_, clerkClient := newTestClerk(t)
	req := httptest.NewRequest(http.MethodOptions, "/users", nil)
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	corsThenAuth(dummyOKHandler, clerkClient.Middleware).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Values("Access-Control-Allow-Origin"))
	assert.Equal(t, "Origin", w.Header().Get("Vary"))
}
