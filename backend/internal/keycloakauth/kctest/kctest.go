// Package kctest spins up a minimal stand-in for a Keycloak realm's OIDC
// endpoints (discovery document + JWKS) and mints tokens signed by the key it
// publishes. It exists so that tests in several packages can exercise the real
// keycloakauth verification path — signature, issuer and expiry checks
// included — instead of stubbing it out. It is test support only and is never
// imported by production code.
package kctest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const keyID = "kctest-key"

// Audience is the API audience the realm's audience mapper adds to the panel's
// access tokens, and the keycloak_audience tests configure.
const Audience = "gnomonitoring-api"

// Realm is a fake Keycloak realm served over HTTP.
type Realm struct {
	// Issuer is the URL to pass to keycloakauth.New.
	Issuer string

	key    *rsa.PrivateKey
	signer jose.Signer
	// down makes the discovery endpoint answer 503, standing in for an issuer
	// the backend cannot reach.
	down atomic.Bool
	// keysDown makes the JWKS endpoint answer 503 while discovery still works.
	keysDown atomic.Bool
}

// SetDown makes the realm's discovery endpoint fail (true) or answer again
// (false), to exercise the backend's behavior while the issuer is unreachable.
func (r *Realm) SetDown(down bool) {
	r.down.Store(down)
}

// SetKeysDown makes only the realm's JWKS endpoint fail (true) or answer again
// (false), for an issuer that answers discovery but not its keys.
func (r *Realm) SetKeysDown(down bool) {
	r.keysDown.Store(down)
}

// NewRealm starts the fake realm and stops it when the test ends.
func NewRealm(t *testing.T) *Realm {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("kctest: generate key: %v", err)
	}

	r := &Realm{key: key}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	r.Issuer = srv.URL

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		if r.down.Load() {
			http.Error(w, "realm down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 srv.URL,
			"authorization_endpoint": srv.URL + "/protocol/openid-connect/auth",
			"token_endpoint":         srv.URL + "/protocol/openid-connect/token",
			"jwks_uri":               srv.URL + "/protocol/openid-connect/certs",
			// A real Keycloak realm lists HMAC algorithms too; listing them
			// (and "none") proves the verifier refuses them anyway.
			"id_token_signing_alg_values_supported": []string{string(jose.RS256), string(jose.HS256), string(jose.HS512), "none"},
		})
	})

	mux.HandleFunc("/protocol/openid-connect/certs", func(w http.ResponseWriter, _ *http.Request) {
		if r.keysDown.Load() {
			http.Error(w, "keys down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{
			Keys: []jose.JSONWebKey{{
				Key:       key.Public(),
				KeyID:     keyID,
				Algorithm: string(jose.RS256),
				Use:       "sig",
			}},
		})
	})

	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), keyID),
	)
	if err != nil {
		t.Fatalf("kctest: new signer: %v", err)
	}
	r.signer = signer

	return r
}

// Token mints a token signed by the realm's key. extra is merged into the
// payload on top of the standard iss/sub/aud/exp/iat claims, so a test can add
// clerk_user_id, resource_access, and so on.
func (r *Realm) Token(t *testing.T, subject string, extra map[string]any) string {
	t.Helper()
	return r.token(t, r.signer, r.Issuer, subject, extra)
}

// TokenWithIssuer mints an otherwise-valid token claiming a different issuer,
// to prove the verifier rejects it.
func (r *Realm) TokenWithIssuer(t *testing.T, issuer, subject string) string {
	t.Helper()
	return r.token(t, r.signer, issuer, subject, nil)
}

// TokenSignedByStranger mints a token for this realm's issuer signed with a key
// the realm does not publish, to prove the signature check is real.
func (r *Realm) TokenSignedByStranger(t *testing.T, subject string) string {
	t.Helper()

	strangerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("kctest: generate stranger key: %v", err)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: strangerKey},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), keyID),
	)
	if err != nil {
		t.Fatalf("kctest: new stranger signer: %v", err)
	}
	return r.token(t, signer, r.Issuer, subject, nil)
}

// ForeignIssuerToken mints a token from another issuer signed with that
// issuer's own key (one this realm does not publish), with extra merged on top:
// e.g. the ID token an upstream identity provider gives Keycloak, presented to
// this backend directly.
func (r *Realm) ForeignIssuerToken(t *testing.T, issuer, subject string, extra map[string]any) string {
	t.Helper()
	foreignKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("kctest: generate foreign key: %v", err)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: foreignKey},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), "foreign-key"),
	)
	if err != nil {
		t.Fatalf("kctest: new foreign signer: %v", err)
	}
	return r.token(t, signer, issuer, subject, extra)
}

// HMACToken mints a token for this realm's issuer signed with HS256, keyed by
// the realm's public modulus: the algorithm-confusion attack, where a verifier
// that trusts the header's "alg" checks an HMAC with public key material.
func (r *Realm) HMACToken(t *testing.T, subject string) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.HS256, Key: r.key.N.Bytes()},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), keyID),
	)
	if err != nil {
		t.Fatalf("kctest: new HMAC signer: %v", err)
	}
	return r.token(t, signer, r.Issuer, subject, nil)
}

// UnsignedToken mints an otherwise-valid token with header alg "none" and an
// empty signature.
func (r *Realm) UnsignedToken(t *testing.T, subject string) string {
	t.Helper()
	header, err := json.Marshal(map[string]any{"alg": "none", "typ": "JWT", "kid": keyID})
	if err != nil {
		t.Fatalf("kctest: encode header: %v", err)
	}
	payload, err := json.Marshal(r.claims(r.Issuer, subject, nil))
	if err != nil {
		t.Fatalf("kctest: encode payload: %v", err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(header) + "." + enc.EncodeToString(payload) + "."
}

// ExpiredToken mints a correctly signed token that expired an hour ago.
func (r *Realm) ExpiredToken(t *testing.T, subject string) string {
	t.Helper()
	return r.token(t, r.signer, r.Issuer, subject, map[string]any{
		"exp": time.Now().Add(-time.Hour).Unix(),
	})
}

func (r *Realm) token(t *testing.T, signer jose.Signer, issuer, subject string, extra map[string]any) string {
	t.Helper()
	raw, err := jwt.Signed(signer).Claims(r.claims(issuer, subject, extra)).Serialize()
	if err != nil {
		t.Fatalf("kctest: sign token: %v", err)
	}
	return raw
}

// claims is the payload of a realm access token, with extra merged on top.
func (r *Realm) claims(issuer, subject string, extra map[string]any) map[string]any {
	now := time.Now()
	payload := map[string]any{
		"iss": issuer,
		"sub": subject,
		// Keycloak's own shape once the panel client has its audience mapper:
		// aud is "account" plus the API audience, and azp names the client the
		// token was issued to. Tests override azp and aud to exercise the checks.
		"aud": []string{"account", Audience},
		"azp": "gnomonitoring-panel",
		// Keycloak sets typ "Bearer" on an access token and "ID" on an ID token.
		"typ": "Bearer",
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Unix(),
	}
	for k, v := range extra {
		payload[k] = v
	}
	return payload
}

// AdminResourceAccess is the resource_access claim value a gnomonitoring admin
// carries: the "admin" role on the gnomonitoring-panel client.
func AdminResourceAccess() map[string]any {
	return resourceAccess("gnomonitoring-panel", "offline_access", "admin")
}

// NonAdminResourceAccess is the resource_access claim value of an
// authenticated-but-not-admin user.
func NonAdminResourceAccess() map[string]any {
	return resourceAccess("gnomonitoring-panel", "offline_access")
}

func resourceAccess(clientID string, roles ...string) map[string]any {
	return map[string]any{clientID: map[string]any{"roles": roles}}
}
