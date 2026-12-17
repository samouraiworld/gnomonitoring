package api

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/clerkauth"
	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth"
)

// middleware is the shape both Clerk's and Keycloak's request protection take:
// a wrapper that either writes 401 itself or calls next with authenticated
// claims on the request context.
type middleware func(http.Handler) http.Handler

// authSetup holds the middlewares the route registration functions need. It is
// built once at startup by buildAuthSetup, from internal.Config.
type authSetup struct {
	// general protects the non-admin routes (/webhooks/*, /users,
	// /alert-contacts, /usersH). In Keycloak mode with the Clerk fallback on,
	// this accepts either token type — see buildAuthSetup. With user_identity
	// gno_address it accepts only wallet-proof Keycloak tokens from
	// keycloak_user_clients.
	general middleware
	// admin protects /admin/*. It accepts Keycloak tokens only, in every
	// auth_provider mode: the panel is the only caller and it signs in with
	// Keycloak. A Clerk token never reaches an admin handler.
	admin middleware
	// adminRole gates on the admin role, after admin has authenticated.
	adminRole middleware
}

// clerkAPIURL is Clerk's Backend API; tests point it at a clerktest.API.
var clerkAPIURL = clerkauth.DefaultAPIURL

// buildAuthSetup wires the middlewares for the configured auth_provider.
//
// The asymmetry between `general` and `admin` is deliberate, and is the whole
// point of this function. /admin/* is called only by this repo's own panel,
// which signs in with Keycloak, so it is Keycloak-only whatever auth_provider
// says, and only for the clients in keycloak_allowed_clients. The general
// routes are also called by memba's /alerts page with tokens from memba's own
// Clerk session, so auth_provider picks their provider, and in Keycloak mode
// they may keep accepting Clerk tokens too.
func buildAuthSetup(ctx context.Context) (*authSetup, error) {
	walletIdentityMode.Store(internal.Config.WalletIdentity())

	// Clerk is needed whenever any Clerk path can still run: in Clerk mode, and
	// in Keycloak mode while the general-route fallback is on. Built
	// unconditionally; it makes no request before the first Clerk token.
	clerkClient, err := clerkauth.New(clerkAPIURL, internal.Config.ClerkSecretKey)
	if err != nil {
		return nil, err
	}

	// An unreachable issuer does not fail startup: monitoring and alerting
	// must keep running. Discover retries in the background, and until it
	// succeeds the Keycloak-protected routes answer 503. An empty
	// keycloak_allowed_clients is an error here as in LoadConfig.
	var verifier *keycloakauth.LazyVerifier
	if internal.Config.KeycloakIssuer != "" {
		verifier, err = keycloakauth.Discover(ctx, internal.Config.KeycloakIssuer, keycloakauth.Policy{
			AllowedClients: internal.Config.KeycloakAllowedClients,
			Audience:       internal.Config.KeycloakAudience,
		}, keycloakauth.DefaultBackoff)
		if err != nil {
			return nil, err
		}
	}

	admin := adminUnavailable
	if verifier != nil {
		admin = verifier.Middleware
	}
	setup := &authSetup{admin: admin, adminRole: keycloakAdminRoleMiddleware}

	if internal.Config.AuthProvider != internal.AuthProviderKeycloak {
		setup.general = clerkClient.Middleware
		return setup, nil
	}
	if verifier == nil {
		return nil, errors.New("keycloak_issuer is required when auth_provider is keycloak")
	}

	if internal.Config.WalletIdentity() {
		general, err := walletUserRoutes(verifier, internal.Config.KeycloakUserClients)
		if err != nil {
			return nil, err
		}
		setup.general = general
		log.Printf("[auth] user routes accept wallet-proof Keycloak tokens only (user_identity %q, clients %q)",
			internal.Config.UserIdentity, internal.Config.KeycloakUserClients)
		return setup, nil
	}

	setup.general = verifier.Middleware
	if internal.Config.ClerkFallbackEnabled() {
		if internal.Config.ClerkSecretKey == "" {
			log.Printf("[auth] WARNING: keycloak_clerk_fallback is on but clerk_secret_key is empty; " +
				"memba callers presenting Clerk tokens will get 401")
		}
		setup.general = dualAccept(verifier, clerkClient.Middleware)
		log.Printf("[auth] general routes accept Keycloak tokens, falling back to Clerk")
	} else {
		log.Printf("[auth] general routes accept Keycloak tokens only (Clerk fallback disabled)")
	}
	return setup, nil
}

// walletUserRoutes builds the user-route protection of user_identity
// gno_address: a per-IP rate limit, a Keycloak token from one of userClients
// (same discovery and checks as /admin/*, another client list), then the
// wallet proof, then the per-address rate limit. No Clerk fallback: a Clerk token cannot carry a
// wallet proof.
//
// A per-client-IP limit (the public routes' settings) runs first: an address
// costs only a wallet, so the per-address limit alone does not bound one
// client holding many addresses, nor requests whose token is refused.
func walletUserRoutes(verifier *keycloakauth.LazyVerifier, userClients []string) (middleware, error) {
	userVerifier, err := verifier.WithClients(userClients)
	if err != nil {
		return nil, err
	}
	ipLimiter := newIPRateLimiter(internal.Config.RateLimitPerSecond, internal.Config.RateLimitBurst, internal.Config.TrustedProxyHeader)
	ipLimiter.startCleanup(rateLimitCleanupInterval)
	addrLimiter := newUserRateLimiter()
	addrLimiter.startCleanup(rateLimitCleanupInterval)
	return func(next http.Handler) http.Handler {
		return ipLimiter.middleware(userVerifier.Middleware(walletProofMiddleware(addrLimiter.middleware(next))))
	}, nil
}

// adminUnavailable guards /admin/* when no keycloak_issuer is configured: the
// admin routes accept Keycloak tokens only, so without an issuer nothing can
// pass. It answers 503, as while the issuer is unreachable.
func adminUnavailable(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		keycloakauth.WriteUnavailable(w)
	})
}

// tokenVerifier is the part of keycloakauth.Verifier and LazyVerifier that
// dualAccept needs.
type tokenVerifier interface {
	VerifyToken(ctx context.Context, rawToken string) (*keycloakauth.Claims, error)
}

// dualAccept tries Keycloak verification first and delegates to Clerk's
// middleware when the bearer token is absent or is not a valid Keycloak token.
// Clerk's middleware is the last link, so it — not this wrapper — writes the
// 401 when neither provider accepts the request, preserving the exact response
// the general routes returned before the cutover.
//
// A Keycloak token that verifies never reaches Clerk, so the fallback costs a
// Keycloak-authenticated request nothing. While the Keycloak issuer has not
// been discovered yet, a token issued by it gets 503 and every other token
// goes to Clerk, so Clerk callers keep working.
func dualAccept(verifier tokenVerifier, clerkProtect func(http.Handler) http.Handler) middleware {
	return func(next http.Handler) http.Handler {
		clerkChain := clerkProtect(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rawToken, ok := keycloakauth.BearerToken(r); ok {
				claims, err := verifier.VerifyToken(r.Context(), rawToken)
				if err == nil {
					next.ServeHTTP(w, r.WithContext(keycloakauth.NewClaimsContext(r.Context(), claims)))
					return
				}
				// A Keycloak token that cannot be checked yet is neither valid
				// nor invalid: Clerk would answer 401, and a Keycloak client
				// would take that for a bad session.
				if errors.Is(err, keycloakauth.ErrNotReady) {
					keycloakauth.WriteUnavailable(w)
					return
				}
			}
			clerkChain.ServeHTTP(w, r)
		})
	}
}

// keycloakAdminRoleMiddleware admits a request only when its token was issued
// to the panel client itself (azp, no aud fallback) and carries the admin
// role on that client. The verifier already limited azp to
// keycloak_allowed_clients; this is stricter on purpose: a token obtained by
// another allowed client also carries the user's panel roles (Keycloak's full
// scope), so without the azp check a flaw in that other app would reach
// /admin. Must be chained after a middleware that put Keycloak claims on the
// context.
func keycloakAdminRoleMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := keycloakauth.ClaimsFromContext(r.Context())
		if !ok || claims.AuthorizedParty != keycloakauth.PanelClientID {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if !claims.IsAdmin() {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
