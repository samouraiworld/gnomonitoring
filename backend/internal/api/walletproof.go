package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/gnolang/gno/tm2/pkg/bech32"

	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth"
)

// Wallet proof on the user routes (user_identity: gno_address).
//
// A Keycloak access token proves a wallet when two claims agree: "idp" is
// "adena" (the current login session went through the Adena identity
// provider, so a wallet signed for it) and "gno_address" holds a canonical
// gno address (the user attribute only that provider's mapper writes). Neither
// claim is enough alone: a Google session of a user who linked a wallet carries
// gno_address, and idp names a provider, not an identity. The rows of the user
// routes are then keyed by that address, never by the Keycloak sub.

// walletIdentityProvider is the "idp" claim value of a wallet login session.
const walletIdentityProvider = "adena"

// gnoAddressHRP is the bech32 prefix of a gno address. Literal rather than
// crypto.Bech32AddrPrefix(), which a process may change globally.
const gnoAddressHRP = "g"

// gnoAddressSize is the length in bytes of a gno address.
const gnoAddressSize = 20

// errWalletProofRequired is the reason requireWalletProof refuses a token.
var errWalletProofRequired = errors.New("wallet_proof_required")

// walletIdentityMode is user_identity == gno_address, set once by
// buildAuthSetup. authUserIDFromContext reads it to fail closed: in that mode a
// request that did not pass walletProofMiddleware has no user id.
var walletIdentityMode atomic.Bool

// requireWalletProof returns the gno address a Keycloak access token proves,
// or errWalletProofRequired. It is the only place that decides what a wallet
// proof is: every route that keys data by a wallet, the alerts routes and any
// later validator-ownership route, must call it (through
// walletProofMiddleware or directly) and use the address it returns.
//
// claims must come from a verifier that already checked signature, issuer,
// expiry, typ, azp and audience.
func requireWalletProof(claims *keycloakauth.Claims) (string, error) {
	if claims == nil {
		return "", errWalletProofRequired
	}
	if string(claims.IdentityProvider) != walletIdentityProvider {
		return "", errWalletProofRequired
	}
	addr := string(claims.GnoAddress)
	if !isCanonicalGnoAddress(addr) {
		return "", errWalletProofRequired
	}
	return addr, nil
}

// isCanonicalGnoAddress reports whether s is a gno address in its one
// canonical spelling: bech32 with prefix "g", a 20-byte payload, lower case,
// and equal to its own re-encoding. Any other spelling of the same bytes is
// refused, so one address can never key rows under two strings.
func isCanonicalGnoAddress(s string) bool {
	if s == "" {
		return false
	}
	hrp, data, err := bech32.DecodeAndConvert(s)
	if err != nil || hrp != gnoAddressHRP || len(data) != gnoAddressSize {
		return false
	}
	reencoded, err := bech32.ConvertAndEncode(gnoAddressHRP, data)
	return err == nil && reencoded == s
}

type walletAddressKey struct{}

// walletAddressFromContext returns the address walletProofMiddleware proved.
func walletAddressFromContext(ctx context.Context) (string, bool) {
	addr, ok := ctx.Value(walletAddressKey{}).(string)
	return addr, ok && addr != ""
}

// walletProofMiddleware admits a request only when the Keycloak claims on its
// context prove a wallet (requireWalletProof), and puts the proven address on
// the context for authUserIDFromContext. Must be chained after a Keycloak
// verifier middleware. Without Keycloak claims it answers 401 (nothing was
// authenticated); with claims that prove no wallet, 403
// {"error":"wallet_proof_required"}, which tells the app to run a wallet
// login rather than to sign in again.
func walletProofMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := keycloakauth.ClaimsFromContext(r.Context())
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		addr, err := requireWalletProof(claims)
		if err != nil {
			writeWalletProofRequired(w)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), walletAddressKey{}, addr)))
	})
}

// writeWalletProofRequired answers 403 {"error":"wallet_proof_required"}.
func writeWalletProofRequired(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": errWalletProofRequired.Error()})
}
