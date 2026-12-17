// Package keycloakauth validates bearer JWTs issued by the Keycloak
// `gno-world` realm and exposes the claims this backend cares about. It is
// the replacement for the Clerk verification (internal/clerkauth), and
// runs alongside it while `auth_provider` can still be flipped back to
// "clerk" (see internal/api/auth.go).
//
// EffectiveUserID() preserves backward compatibility with every user_id
// already stored in this service's database: those rows were keyed by
// Clerk's `sub` claim. The Keycloak realm carries that original value
// forward as a `clerk_user_id` custom claim (set by the migration sync tool
// on import — see the `keycloak` repo's sync system plan) for every user
// migrated from Clerk. Users created directly in Keycloak *after* full
// cutover won't have that claim, so EffectiveUserID falls back to Keycloak's
// own `sub` for them — which is fine, since no legacy rows reference them
// under a Clerk id.
package keycloakauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

// PanelClientID is this backend's own Keycloak client. Admin authorization is
// scoped to it specifically — a client role, not a realm role — because
// gno-world is shared with memba and gnolove, and being admin on one must not
// imply admin on the others. See
// docs/2026-09-02-samourai-lasuite-realm-naming.md §4 in the keycloak repo.
const PanelClientID = "gnomonitoring-panel"

// adminRole is the client role name that grants access to /admin/*.
const adminRole = "admin"

// ClientRoles mirrors one entry of the standard OIDC "resource_access" claim
// (and the shape of "realm_access"): the roles the token bearer holds in one
// specific scope.
type ClientRoles struct {
	Roles []string `json:"roles"`
}

// Claims is the subset of a Keycloak access token this backend reads.
type Claims struct {
	Subject     string `json:"sub"`
	ClerkUserID string `json:"clerk_user_id"`
	Email       string `json:"email"`
	// Type is Keycloak's "typ" claim: "Bearer" on an access token, "ID" on an
	// ID token, "Refresh" on a refresh token. Only access tokens are accepted.
	Type string `json:"typ"`
	// AuthorizedParty is the OIDC "azp" claim: the client the token was
	// actually issued to. Keycloak always sets it on an access token.
	AuthorizedParty string `json:"azp"`
	// IdentityProvider is the "idp" claim: the identity provider of the
	// current Keycloak login session (user session note identity_provider),
	// "adena" after a wallet login. Empty for a password session.
	IdentityProvider LenientString `json:"idp"`
	// GnoAddress is the "gno_address" claim: the user attribute only the
	// Adena identity provider mapper writes. Alone it is never a proof: a
	// Google session of a linked user carries it too (see api.requireWalletProof).
	GnoAddress LenientString `json:"gno_address"`
	// Audience is the "aud" claim: the services the token is meant for.
	// Keycloak sets "account" unless an audience mapper adds more; it is
	// checked only against keycloak_audience (Policy.Audience).
	Audience audience `json:"aud"`
	// RealmAccess is decoded for logging/debugging only. It is deliberately
	// NOT consulted by IsAdmin: see PanelClientID.
	RealmAccess    ClientRoles            `json:"realm_access"`
	ResourceAccess map[string]ClientRoles `json:"resource_access"`
}

// LenientString decodes a claim that should be a JSON string. Any other JSON
// value (array, number, object, null) decodes to "" instead of failing: the
// wallet claims are read on every token, /admin/* included, so a realm mapper
// set to multivalued or JSON must make the wallet proof fail (403), not every
// token of the realm (401).
type LenientString string

func (s *LenientString) UnmarshalJSON(data []byte) error {
	var v string
	if json.Unmarshal(data, &v) != nil {
		*s = ""
		return nil
	}
	*s = LenientString(v)
	return nil
}

// audience decodes the "aud" claim, which JWT permits to be either a single
// string or an array of strings.
type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*a = audience{single}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("keycloakauth: decode aud claim: %w", err)
	}
	*a = many
	return nil
}

// IsAdmin reports whether the token carries the `admin` role on the
// gnomonitoring-panel client. A realm-wide `admin` role, or an `admin` role on
// another client in the same realm, does not count.
func (c *Claims) IsAdmin() bool {
	for _, r := range c.ResourceAccess[PanelClientID].Roles {
		if r == adminRole {
			return true
		}
	}
	return false
}

// EffectiveUserID returns the id this backend's database rows are keyed by:
// the original Clerk user id when the token carries one, else Keycloak's sub.
func (c *Claims) EffectiveUserID() string {
	if c.ClerkUserID != "" {
		return c.ClerkUserID
	}
	return c.Subject
}

// accessTokenType is the "typ" claim of a Keycloak access token.
const accessTokenType = "Bearer"

// Policy names the tokens this backend accepts from the realm.
type Policy struct {
	// AllowedClients names the realm clients whose tokens are accepted, checked
	// against the "azp" claim. Must hold at least one non-blank entry.
	AllowedClients []string
	// Audience must be one of the token's "aud" values. An audience mapper on
	// the client in Keycloak adds it, and it marks the token as meant for this
	// API rather than for another service of the realm. Must not be blank.
	Audience string
}

// Verifier validates access tokens against the realm's published JWKS.
type Verifier struct {
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	// allowedClients restricts which realm clients' tokens this backend
	// accepts. Never empty: New refuses an empty list.
	allowedClients []string
	// audience must be in the token's "aud" claim. Never empty: New refuses it.
	audience string
}

// New fetches the realm's OIDC discovery document (JWKS included) and returns
// a Verifier. issuerURL is e.g. "https://auth.samourai.app/realms/gno-world".
//
// policy.AllowedClients names the realm clients whose tokens this backend accepts. The
// gno-world realm is shared with memba and gnolove, so without this every
// present and future client in the realm could authenticate here — the
// client-scoped admin role limits what such a token can *do*, but an audience
// boundary is what stops it being presented at all. An empty list (or one
// holding only blank entries) is an error: accepting every client of a shared
// realm is never a safe default. A blank policy.Audience is an error too
// (ErrNoAudience): see Policy.
func New(ctx context.Context, issuerURL string, policy Policy) (*Verifier, error) {
	issuerURL = strings.TrimSpace(issuerURL)
	if issuerURL == "" {
		return nil, fmt.Errorf("keycloakauth: keycloak_issuer is empty")
	}
	allowedClients, err := normalizeAllowedClients(policy.AllowedClients)
	if err != nil {
		return nil, err
	}
	audience := strings.TrimSpace(policy.Audience)
	if audience == "" {
		return nil, ErrNoAudience
	}
	provider, err := oidc.NewProvider(ctx, issuerURL)
	if err != nil {
		return nil, fmt.Errorf("keycloakauth: discover issuer %s: %w", issuerURL, err)
	}
	// SkipClientIDCheck: go-oidc's own audience check compares "aud" against a
	// single expected client id, which does not fit Keycloak — its access
	// tokens carry aud "account", and this backend legitimately serves several
	// clients. The audience boundary is enforced by checkAllowedClient below,
	// against "azp", instead, and by checkAudience when an audience is set.
	//
	// SupportedSigningAlgs is left empty on purpose: go-oidc then accepts only
	// the algorithms the issuer's discovery document lists that are also
	// asymmetric (RS, ES, PS, EdDSA), so "none" and HMAC (HS256, ...) are
	// refused even when the realm lists them (TestVerifyToken_Rejects).
	verifier := provider.Verifier(&oidc.Config{SkipClientIDCheck: true})
	return &Verifier{
		provider:       provider,
		verifier:       verifier,
		allowedClients: allowedClients,
		audience:       audience,
	}, nil
}

// checkAllowedClient enforces the client boundary New documents. Keycloak sets
// "azp" to the client that obtained the token, on every access token. "aud"
// names the services the token is meant for, not the client that obtained it,
// so it never stands in for a missing azp: such a token is refused.
//
// clients is the list to check against: the Verifier's own allowedClients, or
// the list of a ClientView (LazyVerifier.WithClients).
func checkAllowedClient(c *Claims, clients []string) error {
	if len(clients) == 0 {
		// Unreachable through New and WithClients; fail closed if a zero
		// Verifier or view is ever used.
		return fmt.Errorf("keycloakauth: no allowed clients configured")
	}
	if c.AuthorizedParty == "" {
		return fmt.Errorf("keycloakauth: token has no azp claim")
	}
	if slices.Contains(clients, c.AuthorizedParty) {
		return nil
	}
	return fmt.Errorf("keycloakauth: token issued to client %q, which is not in the accepted clients %q", c.AuthorizedParty, clients)
}

// checkAudience requires the configured audience among the token's "aud"
// values.
func (v *Verifier) checkAudience(c *Claims) error {
	if v.audience == "" {
		// Unreachable through New; fail closed if a zero Verifier is ever used.
		return fmt.Errorf("keycloakauth: no audience configured")
	}
	if slices.Contains(c.Audience, v.audience) {
		return nil
	}
	return fmt.Errorf("keycloakauth: token audience %q does not include %q", []string(c.Audience), v.audience)
}

// ErrNoAudience is returned by New and Discover when keycloak_audience is blank.
var ErrNoAudience = errors.New("keycloakauth: keycloak_audience is empty; " +
	"set the API audience the realm adds to the panel's access tokens, e.g. \"gnomonitoring-api\"")

// ErrNoAllowedClients is returned by New and Discover when keycloak_allowed_clients
// is empty.
var ErrNoAllowedClients = errors.New("keycloakauth: keycloak_allowed_clients is empty; " +
	"list the realm clients whose tokens are accepted, e.g. [\"gnomonitoring-panel\"]")

// normalizeAllowedClients trims the entries, drops blank ones and refuses an
// empty result.
func normalizeAllowedClients(clients []string) ([]string, error) {
	out := make([]string, 0, len(clients))
	for _, c := range clients {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoAllowedClients
	}
	return out, nil
}

// VerifyToken validates a raw bearer token's signature algorithm and
// signature, issuer, expiry and not-before time, then requires an access token
// ("typ" Bearer) from an allowed client, carrying the configured audience.
// It returns the decoded claims. It writes nothing and is the primitive the
// dual-accept middleware needs in order to fall back to Clerk on failure.
func (v *Verifier) VerifyToken(ctx context.Context, rawToken string) (*Claims, error) {
	return v.verifyFor(ctx, rawToken, v.allowedClients)
}

// verifyFor is VerifyToken with the accepted clients given by the caller.
func (v *Verifier) verifyFor(ctx context.Context, rawToken string, clients []string) (*Claims, error) {
	idToken, err := v.verifier.Verify(ctx, rawToken)
	if err != nil {
		return nil, fmt.Errorf("keycloakauth: verify token: %w", err)
	}
	var claims Claims
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("keycloakauth: decode claims: %w", err)
	}
	// An ID token is signed by the same realm key and carries the same azp, so
	// without this check it would pass as an access token.
	if claims.Type != accessTokenType {
		return nil, fmt.Errorf("keycloakauth: token typ %q is not %q", claims.Type, accessTokenType)
	}
	if err := checkAllowedClient(&claims, clients); err != nil {
		return nil, err
	}
	if err := v.checkAudience(&claims); err != nil {
		return nil, err
	}
	return &claims, nil
}

type contextKey struct{}

// Middleware validates the Authorization: Bearer <token> header and, on
// success, stores the parsed Claims on the request context for downstream
// handlers (ClaimsFromContext). On failure it writes 401 itself and does not
// call next — mirroring the Clerk middleware (clerkauth.Client.Middleware) so
// the existing corsThenAuth wrapping in api.go/api-admin.go needs no
// structural change, only a different `protect` function.
func (v *Verifier) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.authenticate(w, r, next, v.allowedClients)
	})
}

// authenticate is the body of Middleware, shared with LazyVerifier. clients
// are the accepted clients (see verifyFor).
func (v *Verifier) authenticate(w http.ResponseWriter, r *http.Request, next http.Handler, clients []string) {
	rawToken, ok := BearerToken(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	claims, err := v.verifyFor(r.Context(), rawToken, clients)
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	next.ServeHTTP(w, r.WithContext(NewClaimsContext(r.Context(), claims)))
}

// BearerToken extracts the raw token from an "Authorization: Bearer <token>"
// header. The scheme match is case-insensitive, as RFC 7235 requires.
func BearerToken(r *http.Request) (string, bool) {
	const prefix = "bearer "
	authHeader := r.Header.Get("Authorization")
	if len(authHeader) < len(prefix) || !strings.EqualFold(authHeader[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(authHeader[len(prefix):])
	if token == "" {
		return "", false
	}
	return token, true
}

// NewClaimsContext stores claims on ctx. Exported so that tests in other
// packages — and any future middleware — can simulate an already-authenticated
// request without a real token.
func NewClaimsContext(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, contextKey{}, c)
}

// ClaimsFromContext returns the Claims stored by Middleware, if any.
func ClaimsFromContext(ctx context.Context) (*Claims, bool) {
	c, ok := ctx.Value(contextKey{}).(*Claims)
	return c, ok
}
