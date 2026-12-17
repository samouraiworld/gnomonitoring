package keycloakauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth"
	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth/kctest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fastBackoff keeps the background retries of these tests short.
var fastBackoff = keycloakauth.Backoff{Initial: 10 * time.Millisecond, Max: 40 * time.Millisecond}

func discover(t *testing.T, issuer string) *keycloakauth.LazyVerifier {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	l, err := keycloakauth.Discover(ctx, issuer, keycloakauth.Policy{AllowedClients: []string{keycloakauth.PanelClientID}, Audience: kctest.Audience}, fastBackoff)
	require.NoError(t, err)
	return l
}

func serve(l *keycloakauth.LazyVerifier, token string) *httptest.ResponseRecorder {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/users", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	l.Middleware(next).ServeHTTP(w, req)
	return w
}

func TestDiscover_ReachableIssuerIsReadyAtOnce(t *testing.T) {
	realm := kctest.NewRealm(t)

	l := discover(t, realm.Issuer)

	assert.True(t, l.Ready())
	assert.Equal(t, http.StatusOK, serve(l, realm.Token(t, "kc-sub-1", nil)).Code)
	assert.Equal(t, http.StatusUnauthorized, serve(l, "").Code)
	assert.Equal(t, http.StatusUnauthorized, serve(l, realm.TokenSignedByStranger(t, "kc-sub-1")).Code)
}

// An unreachable issuer must not fail Discover: the backend keeps running,
// answers 503 on authenticated routes, and enables them once a background
// retry reaches the issuer.
func TestDiscover_UnreachableIssuerDegradesThenRecovers(t *testing.T) {
	realm := kctest.NewRealm(t)
	token := realm.Token(t, "kc-sub-1", nil)
	realm.SetDown(true)

	l := discover(t, realm.Issuer)

	require.False(t, l.Ready())
	w := serve(l, token)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "an unchecked token is not an invalid one: 503, not 401")
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	_, err := l.VerifyToken(context.Background(), token)
	assert.True(t, errors.Is(err, keycloakauth.ErrNotReady), "a token from the issuer cannot be checked yet")
	_, err = l.VerifyToken(context.Background(), realm.TokenWithIssuer(t, "https://clerk.example.com", "user_1"))
	require.Error(t, err)
	assert.False(t, errors.Is(err, keycloakauth.ErrNotReady), "a token from another issuer can be handed on at once")
	_, err = l.VerifyToken(context.Background(), "not-a-jwt")
	require.Error(t, err)
	assert.False(t, errors.Is(err, keycloakauth.ErrNotReady))

	realm.SetDown(false)

	require.Eventually(t, l.Ready, 5*time.Second, 5*time.Millisecond, "background retry must reach the issuer")
	assert.Equal(t, http.StatusOK, serve(l, token).Code)
	claims, err := l.VerifyToken(context.Background(), token)
	require.NoError(t, err)
	assert.Equal(t, "kc-sub-1", claims.Subject)
}

// An issuer that answers discovery but not its JWKS is not ready: publishing
// the verifier would turn every token into a 401 instead of a 503.
func TestDiscover_UnreachableKeysAreNotReady(t *testing.T) {
	realm := kctest.NewRealm(t)
	token := realm.Token(t, "kc-sub-1", nil)
	realm.SetKeysDown(true)

	l := discover(t, realm.Issuer)

	require.False(t, l.Ready())
	assert.Equal(t, http.StatusServiceUnavailable, serve(l, token).Code)

	realm.SetKeysDown(false)

	require.Eventually(t, l.Ready, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, http.StatusOK, serve(l, token).Code)
}

// An empty or malformed issuer is a configuration mistake no retry can fix.
func TestDiscover_InvalidIssuerIsAnError(t *testing.T) {
	for _, issuer := range []string{"  ", "auth.example.com/realms/gno-world", "ftp://auth.example.com", "https://"} {
		_, err := keycloakauth.Discover(context.Background(), issuer, keycloakauth.Policy{AllowedClients: []string{keycloakauth.PanelClientID}, Audience: kctest.Audience}, fastBackoff)
		assert.Error(t, err, "issuer %q", issuer)
	}
}

// An empty allowlist is a configuration mistake no retry fixes: Discover fails
// at once, even for a reachable issuer.
func TestDiscover_EmptyAllowedClientsIsAnError(t *testing.T) {
	realm := kctest.NewRealm(t)
	_, err := keycloakauth.Discover(context.Background(), realm.Issuer, keycloakauth.Policy{Audience: kctest.Audience}, fastBackoff)
	assert.ErrorIs(t, err, keycloakauth.ErrNoAllowedClients)
}

func TestDiscover_BlankAudienceIsAnError(t *testing.T) {
	realm := kctest.NewRealm(t)
	_, err := keycloakauth.Discover(context.Background(), realm.Issuer,
		keycloakauth.Policy{AllowedClients: []string{keycloakauth.PanelClientID}, Audience: " "}, fastBackoff)
	assert.ErrorIs(t, err, keycloakauth.ErrNoAudience)
}

// WithClients shares the discovery (and its readiness) of the LazyVerifier it
// comes from, but checks azp against its own list; the original keeps its own.
func TestLazyVerifier_WithClients(t *testing.T) {
	realm := kctest.NewRealm(t)
	panelToken := realm.Token(t, "kc-sub-1", nil)
	membaToken := realm.Token(t, "kc-sub-1", map[string]any{"azp": "memba-web"})
	realm.SetDown(true)

	admin := discover(t, realm.Issuer)
	users, err := admin.WithClients([]string{" memba-web ", ""})
	require.NoError(t, err)

	require.False(t, users.Ready())
	assert.Equal(t, http.StatusServiceUnavailable, serve(users, membaToken).Code)

	realm.SetDown(false)
	require.Eventually(t, admin.Ready, 5*time.Second, 5*time.Millisecond)
	assert.True(t, users.Ready(), "one discovery serves both")

	assert.Equal(t, http.StatusOK, serve(admin, panelToken).Code)
	assert.Equal(t, http.StatusUnauthorized, serve(admin, membaToken).Code)
	assert.Equal(t, http.StatusOK, serve(users, membaToken).Code)
	assert.Equal(t, http.StatusUnauthorized, serve(users, panelToken).Code)
	claims, err := users.VerifyToken(context.Background(), membaToken)
	require.NoError(t, err)
	assert.Equal(t, "memba-web", claims.AuthorizedParty)
	_, err = users.VerifyToken(context.Background(), panelToken)
	require.Error(t, err)

	for _, empty := range [][]string{nil, {}, {" ", ""}} {
		_, err := admin.WithClients(empty)
		assert.ErrorIs(t, err, keycloakauth.ErrNoAllowedClients)
	}
}
