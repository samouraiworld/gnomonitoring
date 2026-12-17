package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gnolang/gno/tm2/pkg/bech32"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/clerkauth/clerktest"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth"
	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth/kctest"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// Test ids G2-T* are the ones of the Keycloak hub spec, section 9.

const membaWebClient = "memba-web"

// gnoAddress returns the canonical gno address whose 20 bytes all equal b.
func gnoAddress(t *testing.T, b byte) string {
	t.Helper()
	addr, err := bech32.ConvertAndEncode(gnoAddressHRP, bytes.Repeat([]byte{b}, gnoAddressSize))
	require.NoError(t, err)
	return addr
}

// walletToken mints a memba-web access token whose session went through the
// Adena identity provider, for addr.
func walletToken(t *testing.T, realm *kctest.Realm, addr string, extra map[string]any) string {
	t.Helper()
	claims := map[string]any{"azp": membaWebClient, "idp": walletIdentityProvider, "gno_address": addr}
	for k, v := range extra {
		claims[k] = v
	}
	return realm.Token(t, "kc-wallet-user", claims)
}

// walletModeSetup configures user_identity gno_address against a test realm
// (and a fake Clerk, so a Clerk token is a real one) and builds the auth
// middlewares. Config and walletIdentityMode are restored after the test.
func walletModeSetup(t *testing.T) (*kctest.Realm, *clerktest.API, *authSetup) {
	t.Helper()
	realm := kctest.NewRealm(t)
	clerk := clerktest.NewAPI(t)
	clerk.SetUser("user_member", `{}`)

	prev, prevURL := internal.Config, clerkAPIURL
	t.Cleanup(func() {
		internal.Config, clerkAPIURL = prev, prevURL
		walletIdentityMode.Store(false)
	})
	off := false
	internal.Config.AuthProvider = internal.AuthProviderKeycloak
	internal.Config.ClerkSecretKey = clerktest.SecretKey
	internal.Config.KeycloakIssuer = realm.Issuer
	internal.Config.KeycloakAudience = kctest.Audience
	internal.Config.KeycloakAllowedClients = []string{keycloakauth.PanelClientID}
	internal.Config.KeycloakUserClients = []string{membaWebClient}
	internal.Config.KeycloakClerkFallback = &off
	internal.Config.UserIdentity = internal.UserIdentityGnoAddress
	internal.Config.DevMode = false
	clerkAPIURL = clerk.URL

	auth, err := buildAuthSetup(context.Background())
	require.NoError(t, err)
	require.True(t, walletIdentityMode.Load())
	return realm, clerk, auth
}

// userIDEcho answers 200 with the user id the request resolved to.
var userIDEcho = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	uid, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, _ = w.Write([]byte(uid))
})

func serve(h http.Handler, method, path, authorization string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func assertWalletProofRequired(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, map[string]string{"error": "wallet_proof_required"}, body)
}

func TestIsCanonicalGnoAddress(t *testing.T) {
	valid := gnoAddress(t, 0x11)
	gpub, err := bech32.ConvertAndEncode("gpub", bytes.Repeat([]byte{0x11}, gnoAddressSize))
	require.NoError(t, err)
	long, err := bech32.ConvertAndEncode(gnoAddressHRP, bytes.Repeat([]byte{0x11}, 32))
	require.NoError(t, err)
	badChecksum := valid[:len(valid)-1] + map[bool]string{true: "q", false: "p"}[valid[len(valid)-1] != 'q']

	for name, tc := range map[string]struct {
		addr string
		want bool
	}{
		"canonical":           {valid, true},
		"real-world address":  {"g1jg8mtutu9khhfwc4nxmuhcpftf0pajdhfvsqf5", true},
		"empty":               {"", false},
		"upper case":          {strings.ToUpper(valid), false},
		"surrounding space":   {" " + valid, false},
		"other prefix":        {gpub, false},
		"32-byte payload":     {long, false},
		"bad checksum":        {badChecksum, false},
		"not bech32":          {"0x1111111111111111111111111111111111111111", false},
		"keycloak sub (uuid)": {"8d0c8e1a-3a8b-4bb4-9d4f-2b8f7c0e5e11", false},
		"clerk user id":       {"user_2abcdefghijklmnop", false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, isCanonicalGnoAddress(tc.addr))
		})
	}
}

func TestRequireWalletProof(t *testing.T) {
	addr := gnoAddress(t, 0x22)
	for name, tc := range map[string]struct {
		claims *keycloakauth.Claims
		want   string
	}{
		"adena session with an address":          {&keycloakauth.Claims{IdentityProvider: "adena", GnoAddress: keycloakauth.LenientString(addr)}, addr},
		"G2-T1 google session with an address":   {&keycloakauth.Claims{IdentityProvider: "google", GnoAddress: keycloakauth.LenientString(addr)}, ""},
		"password session (no idp) with address": {&keycloakauth.Claims{GnoAddress: keycloakauth.LenientString(addr)}, ""},
		"G2-T2 adena session without an address": {&keycloakauth.Claims{IdentityProvider: "adena"}, ""},
		"adena session, non-canonical address":   {&keycloakauth.Claims{IdentityProvider: "adena", GnoAddress: keycloakauth.LenientString(strings.ToUpper(addr))}, ""},
		"idp case differs":                       {&keycloakauth.Claims{IdentityProvider: "Adena", GnoAddress: keycloakauth.LenientString(addr)}, ""},
		"no claims":                              {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := requireWalletProof(tc.claims)
			if tc.want == "" {
				assert.ErrorIs(t, err, errWalletProofRequired)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// The user routes with user_identity gno_address, end to end through the
// middlewares buildAuthSetup builds.
func TestWalletUserRoutes(t *testing.T) {
	realm, clerk, auth := walletModeSetup(t)
	general := auth.general(userIDEcho)
	addr := gnoAddress(t, 0x33)

	t.Run("wallet proof: user id is the gno address", func(t *testing.T) {
		w := serve(general, http.MethodGet, "/users", "Bearer "+walletToken(t, realm, addr, nil), nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, addr, w.Body.String())
	})
	t.Run("a clerk_user_id claim does not change the user id", func(t *testing.T) {
		w := serve(general, http.MethodGet, "/users", "Bearer "+walletToken(t, realm, addr, map[string]any{"clerk_user_id": "user_2abc"}), nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, addr, w.Body.String())
	})

	forbidden := map[string]map[string]any{
		"G2-T1 idp google with gno_address":   {"idp": "google"},
		"password session with gno_address":   {"idp": nil},
		"G2-T2 idp adena without gno_address": {"gno_address": nil},
		"non-canonical gno_address":           {"gno_address": strings.ToUpper(addr)},
	}
	for name, extra := range forbidden {
		t.Run(name+" gets 403 wallet_proof_required", func(t *testing.T) {
			claims := map[string]any{"azp": membaWebClient, "idp": walletIdentityProvider, "gno_address": addr}
			for k, v := range extra {
				if v == nil {
					delete(claims, k)
				} else {
					claims[k] = v
				}
			}
			w := serve(general, http.MethodGet, "/users", "Bearer "+realm.Token(t, "kc-user", claims), nil)
			assertWalletProofRequired(t, w)
		})
	}

	unauthorized := map[string]string{
		// The ID token the micro-IdP gives Keycloak, replayed here: another
		// issuer, another key.
		"G2-T5 micro-IdP ID token": realm.ForeignIssuerToken(t, "https://memba.club/idp", addr, map[string]any{
			"aud": "keycloak-broker", "typ": "ID", "azp": membaWebClient,
			"idp": walletIdentityProvider, "gno_address": addr,
		}),
		"G2-T6 Keycloak ID token (typ ID)": walletToken(t, realm, addr, map[string]any{"typ": "ID"}),
		"G2-T7 panel token with a wallet proof": walletToken(t, realm, addr, map[string]any{
			"azp": keycloakauth.PanelClientID, "resource_access": kctest.AdminResourceAccess(),
		}),
		"token of another realm client":     walletToken(t, realm, addr, map[string]any{"azp": "gnolove-web"}),
		"token without the API audience":    walletToken(t, realm, addr, map[string]any{"aud": "account"}),
		"refresh token":                     walletToken(t, realm, addr, map[string]any{"typ": "Refresh"}),
		"expired wallet token":              walletToken(t, realm, addr, map[string]any{"exp": 1}),
		"Clerk session token (no fallback)": clerk.Token(t, "user_member"),
	}
	for name, token := range unauthorized {
		t.Run(name+" gets 401", func(t *testing.T) {
			w := serve(general, http.MethodGet, "/users", "Bearer "+token, nil)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
		})
	}
	t.Run("no token gets 401", func(t *testing.T) {
		assert.Equal(t, http.StatusUnauthorized, serve(general, http.MethodGet, "/users", "", nil).Code)
	})
}

// Admin routes are untouched by user_identity: panel only, wallet tokens out.
func TestWalletMode_AdminRoutesUnchanged(t *testing.T) {
	realm, _, auth := walletModeSetup(t)
	admin := auth.admin(auth.adminRole(dummyOKHandler))
	addr := gnoAddress(t, 0x44)

	assert.Equal(t, http.StatusOK, serve(admin, http.MethodGet, "/admin/status", "Bearer "+keycloakAdminToken(t, realm, keycloakauth.PanelClientID), nil).Code)
	assert.Equal(t, http.StatusUnauthorized, serve(admin, http.MethodGet, "/admin/status",
		"Bearer "+walletToken(t, realm, addr, map[string]any{"resource_access": kctest.AdminResourceAccess()}), nil).Code)

	// A wallet claim of an unexpected JSON type (e.g. a multivalued mapper)
	// neither breaks the panel's tokens nor passes as a wallet proof.
	odd := map[string]any{"idp": []string{"adena"}, "gno_address": []string{addr}}
	panelToken := realm.Token(t, "kc-admin", map[string]any{
		"azp": keycloakauth.PanelClientID, "resource_access": kctest.AdminResourceAccess(),
		"idp": odd["idp"], "gno_address": odd["gno_address"],
	})
	assert.Equal(t, http.StatusOK, serve(admin, http.MethodGet, "/admin/status", "Bearer "+panelToken, nil).Code)
	assertWalletProofRequired(t, serve(auth.general(userIDEcho), http.MethodGet, "/users",
		"Bearer "+walletToken(t, realm, addr, odd), nil))
}

// G2-T3: every route that keys rows by a user goes through the wallet proof
// guard. userRoutePaths is the list registerUserRoutes registers and checks;
// any later ownership route joins it (or calls requireWalletProof itself).
func TestWalletMode_EveryUserRouteRequiresWalletProof(t *testing.T) {
	realm, _, auth := walletModeSetup(t)
	mux := http.NewServeMux()
	// db is never reached: the guard answers first.
	registerUserRoutes(mux, nil, auth)
	googleSession := "Bearer " + walletToken(t, realm, gnoAddress(t, 0x55), map[string]any{"idp": "google"})

	require.NotEmpty(t, userRoutePaths)
	for _, path := range userRoutePaths {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
			t.Run(method+" "+path, func(t *testing.T) {
				assertWalletProofRequired(t, serve(mux, method, path, googleSession, nil))
			})
		}
	}
}

// walletModeMux registers the user routes against a real database.
func walletModeMux(t *testing.T) (*kctest.Realm, *http.ServeMux, *gorm.DB) {
	t.Helper()
	realm, _, auth := walletModeSetup(t)
	db := testoutils.NewTestDB(t)
	mux := http.NewServeMux()
	registerUserRoutes(mux, db, auth)
	return realm, mux, db
}

// G2-T4: rows of address A are invisible to a token for address B, even when
// both come from the same Keycloak account (sub).
func TestWalletMode_RowsKeyedByAddress(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	addrA, addrB := gnoAddress(t, 0xA1), gnoAddress(t, 0xB2)
	const urlA = "https://discord.com/api/webhooks/1/owned-by-a"
	require.NoError(t, database.InsertMonitoringWebhook(addrA, urlA, "A's webhook", "discord", "test12", db))
	require.NoError(t, database.InsertAlertContact(db, addrA, "moniker-of-a", "contact-of-a", "", database.NoWebhookLinked))

	tokenA := "Bearer " + walletToken(t, realm, addrA, nil)
	tokenB := "Bearer " + walletToken(t, realm, addrB, nil)

	for _, path := range []string{"/webhooks/validator", "/alert-contacts"} {
		t.Run(path, func(t *testing.T) {
			wA := serve(mux, http.MethodGet, path, tokenA, nil)
			require.Equal(t, http.StatusOK, wA.Code, wA.Body.String())
			assert.True(t, strings.Contains(wA.Body.String(), "owned-by-a") || strings.Contains(wA.Body.String(), "moniker-of-a"))

			wB := serve(mux, http.MethodGet, path, tokenB, nil)
			require.Equal(t, http.StatusOK, wB.Code, wB.Body.String())
			assert.NotContains(t, wB.Body.String(), "owned-by-a")
			assert.NotContains(t, wB.Body.String(), "moniker-of-a")
		})
	}
}

// Wallet users have no email and no name: two of them can be created (the
// unique email index is gone), and PUT /users stores nothing.
func TestWalletMode_UsersWithoutEmail(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	addrA, addrB := gnoAddress(t, 0xC1), gnoAddress(t, 0xC2)
	body := []byte(`{"name":"Alice","email":"alice@example.com"}`)

	for _, addr := range []string{addrA, addrB} {
		w := serve(mux, http.MethodPost, "/users", "Bearer "+walletToken(t, realm, addr, nil), body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		user, err := database.GetUserById(db, addr)
		require.NoError(t, err)
		require.NotNil(t, user)
		assert.Nil(t, user.Email)
		assert.Nil(t, user.Name)
	}

	w := serve(mux, http.MethodPut, "/users", "Bearer "+walletToken(t, realm, addrA, nil), body)
	require.Equal(t, http.StatusOK, w.Code)
	user, err := database.GetUserById(db, addrA)
	require.NoError(t, err)
	assert.Nil(t, user.Email)

	// A row re-keyed at the cutover keeps its Clerk-era email and name until
	// the wallet user sends PUT /users, which erases them.
	addrC := gnoAddress(t, 0xC3)
	require.NoError(t, database.InsertUser(addrC, "old@example.com", "Old name", db))
	w = serve(mux, http.MethodPut, "/users", "Bearer "+walletToken(t, realm, addrC, nil), body)
	require.Equal(t, http.StatusOK, w.Code)
	user, err = database.GetUserById(db, addrC)
	require.NoError(t, err)
	assert.Nil(t, user.Email)
	assert.Nil(t, user.Name)

	w = serve(mux, http.MethodGet, "/users", "Bearer "+walletToken(t, realm, addrA, nil), nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, fmt.Sprintf(`{"user_id":%q,"name":null,"email":null,"created_at":"0001-01-01T00:00:00Z"}`, addrA), w.Body.String())
}

func TestWalletMode_AlertContactCap(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	addr := gnoAddress(t, 0xD1)
	for i := 0; i < maxAlertContactsPerAddress; i++ {
		require.NoError(t, database.InsertAlertContact(db, addr, fmt.Sprintf("m%d", i), "c", "", database.NoWebhookLinked))
	}
	body := []byte(`{"moniker":"one-more","namecontact":"c"}`)
	w := serve(mux, http.MethodPost, "/alert-contacts", "Bearer "+walletToken(t, realm, addr, nil), body)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "Limit reached")

	// Another address is not affected.
	w = serve(mux, http.MethodPost, "/alert-contacts", "Bearer "+walletToken(t, realm, gnoAddress(t, 0xD2), nil), body)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// fillWebhooks gives addr n webhooks, GovDAO and validator alternately.
func fillWebhooks(t *testing.T, db *gorm.DB, addr string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		url := fmt.Sprintf("https://discord.com/api/webhooks/%d/x", i)
		if i%2 == 0 {
			require.NoError(t, database.InsertMonitoringWebhook(addr, url, "d", "discord", "test12", db))
		} else {
			chain := "test12"
			require.NoError(t, database.InsertWebhook(addr, url, "d", "discord", &chain, db))
		}
	}
}

// Both webhook create routes refuse the 51st webhook of an address.
func TestWalletMode_WebhookCap(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	internal.Config.Chains = map[string]*internal.ChainConfig{"test12": {Enabled: true}}
	addr := gnoAddress(t, 0xE1)
	fillWebhooks(t, db, addr, maxWebhooksPerAddress)
	body := []byte(`{"url":"https://discord.com/api/webhooks/9/new","type":"discord","description":"d","chain_id":"test12"}`)

	for _, path := range []string{"/webhooks/validator", "/webhooks/govdao"} {
		t.Run(path, func(t *testing.T) {
			w := serve(mux, http.MethodPost, path, "Bearer "+walletToken(t, realm, addr, nil), body)
			assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "Limit reached")
		})
	}
	n, err := database.CountUserWebhooks(db, addr)
	require.NoError(t, err)
	assert.Equal(t, int64(maxWebhooksPerAddress), n)

	// Below the cap, a validator webhook is created, also when the user's
	// hour_reports row already exists (the insert runs in the cap's
	// transaction).
	other := gnoAddress(t, 0xE2)
	require.NoError(t, database.InsertWalletUser(other, db))
	w := serve(mux, http.MethodPost, "/webhooks/validator", "Bearer "+walletToken(t, realm, other, nil), body)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	n, err = database.CountUserWebhooks(db, other)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
}

// Concurrent creates of one address cannot pass the cap together.
func TestInsertWithinCap_Concurrent(t *testing.T) {
	db := testoutils.NewTestDB(t)
	addr := gnoAddress(t, 0xE3)
	fillWebhooks(t, db, addr, maxWebhooksPerAddress-1)
	walletIdentityMode.Store(true)
	t.Cleanup(func() { walletIdentityMode.Store(false) })

	const workers = 20
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			errs <- insertWithinCap(db, addr, webhookCap, func(tx *gorm.DB) error {
				url := fmt.Sprintf("https://discord.com/api/webhooks/race-%d/x", i)
				return database.InsertMonitoringWebhook(addr, url, "d", "discord", "test12", tx)
			})
		}(i)
	}
	created := 0
	for i := 0; i < workers; i++ {
		err := <-errs
		if err == nil {
			created++
			continue
		}
		require.ErrorIs(t, err, errCapReached)
	}
	assert.Equal(t, 1, created)
	n, err := database.CountUserWebhooks(db, addr)
	require.NoError(t, err)
	assert.Equal(t, int64(maxWebhooksPerAddress), n)
}

// clerk_user_id mode has no cap.
func TestInsertWithinCap_ClerkModeUnlimited(t *testing.T) {
	db := testoutils.NewTestDB(t)
	fillWebhooks(t, db, "user_2abc", maxWebhooksPerAddress)
	require.False(t, walletIdentityMode.Load())
	assert.False(t, capReached(httptest.NewRecorder(), db, "user_2abc", webhookCap))
	require.NoError(t, insertWithinCap(db, "user_2abc", webhookCap, func(tx *gorm.DB) error {
		return database.InsertMonitoringWebhook("user_2abc", "https://discord.com/api/webhooks/x/y", "d", "discord", "test12", tx)
	}))
}

// Each address has its own budget on the user routes.
func TestWalletMode_RateLimitPerAddress(t *testing.T) {
	realm, _, auth := walletModeSetup(t)
	general := auth.general(dummyOKHandler)
	tokenA := "Bearer " + walletToken(t, realm, gnoAddress(t, 0xF1), nil)
	tokenB := "Bearer " + walletToken(t, realm, gnoAddress(t, 0xF2), nil)

	limited := false
	for i := 0; i < userRateLimitBurst*3 && !limited; i++ {
		limited = serve(general, http.MethodGet, "/users", tokenA, nil).Code == http.StatusTooManyRequests
	}
	require.True(t, limited, "address A never hit its limit")
	assert.Equal(t, http.StatusOK, serve(general, http.MethodGet, "/users", tokenB, nil).Code)
}

// In wallet mode a request that did not pass the guard has no user id, even
// with valid Keycloak claims on its context.
func TestAuthUserIDFromContext_WalletModeFailsClosed(t *testing.T) {
	prevDevMode := internal.Config.DevMode
	internal.Config.DevMode = false
	t.Cleanup(func() {
		internal.Config.DevMode = prevDevMode
		walletIdentityMode.Store(false)
	})
	walletIdentityMode.Store(true)

	ctx := keycloakauth.NewClaimsContext(context.Background(), &keycloakauth.Claims{
		Subject: "kc-sub", ClerkUserID: "user_2abc", IdentityProvider: "adena", GnoAddress: keycloakauth.LenientString(gnoAddress(t, 0x66)),
	})
	_, err := authUserIDFromContext(httptest.NewRequest(http.MethodGet, "/users", nil).WithContext(ctx))
	require.Error(t, err)
}

// user_identity clerk_user_id (the default, and prod until the cutover) keeps
// today's behaviour: keycloak_user_clients is ignored, so a memba-web wallet
// token is still refused, a panel token still resolves through
// EffectiveUserID, and the Clerk fallback still works.
func TestClerkUserIDMode_Unchanged(t *testing.T) {
	realm := kctest.NewRealm(t)
	clerk := clerktest.NewAPI(t)
	clerk.SetUser("user_member", `{}`)
	prev, prevURL := internal.Config, clerkAPIURL
	t.Cleanup(func() { internal.Config, clerkAPIURL = prev, prevURL })
	internal.Config.AuthProvider = internal.AuthProviderKeycloak
	internal.Config.ClerkSecretKey = clerktest.SecretKey
	internal.Config.KeycloakIssuer = realm.Issuer
	internal.Config.KeycloakAudience = kctest.Audience
	internal.Config.KeycloakAllowedClients = []string{keycloakauth.PanelClientID}
	internal.Config.KeycloakUserClients = []string{membaWebClient}
	internal.Config.KeycloakClerkFallback = nil
	internal.Config.UserIdentity = internal.UserIdentityClerkUserID
	internal.Config.DevMode = false
	clerkAPIURL = clerk.URL

	auth, err := buildAuthSetup(context.Background())
	require.NoError(t, err)
	require.False(t, walletIdentityMode.Load())
	general := auth.general(userIDEcho)

	w := serve(general, http.MethodGet, "/users", "Bearer "+walletToken(t, realm, gnoAddress(t, 0x77), nil), nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "memba-web is not an allowed client in clerk_user_id mode")

	w = serve(general, http.MethodGet, "/users", "Bearer "+realm.Token(t, "kc-sub", map[string]any{"clerk_user_id": "user_2abc"}), nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "user_2abc", w.Body.String())

	w = serve(general, http.MethodGet, "/users", "Bearer "+clerk.Token(t, "user_member"), nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "user_member", w.Body.String())
}
