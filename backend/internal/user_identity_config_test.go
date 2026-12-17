package internal

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keycloakBase is a Keycloak-mode config with the Clerk fallback off: the
// shape user_identity gno_address requires.
const keycloakBase = `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
keycloak_clerk_fallback: false
`

func TestValidateAuthConfig_UserIdentityDefaults(t *testing.T) {
	for name, body := range map[string]string{
		"clerk, keys absent":    `auth_provider: "clerk"`,
		"keycloak, keys absent": keycloakBase,
		"user clients []":       keycloakBase + "keycloak_user_clients: []\n",
	} {
		t.Run(name, func(t *testing.T) {
			c, err := validateYAML(t, body)
			require.NoError(t, err)
			assert.Equal(t, UserIdentityClerkUserID, c.UserIdentity)
			assert.False(t, c.WalletIdentity())
			assert.Equal(t, []string{"memba-web"}, c.KeycloakUserClients)
		})
	}
}

func TestValidateAuthConfig_WalletIdentityAccepted(t *testing.T) {
	c, err := validateYAML(t, keycloakBase+`
user_identity: " gno_address "
keycloak_user_clients: [" memba-web ", "", "vaas-web"]
`)
	require.NoError(t, err)
	assert.True(t, c.WalletIdentity())
	assert.Equal(t, []string{"memba-web", "vaas-web"}, c.KeycloakUserClients)
	assert.Equal(t, []string{"gnomonitoring-panel"}, c.KeycloakAllowedClients)
}

// Every combination that would make the user routes accept something other
// than a wallet-proof Keycloak token from a user client stops startup (and
// -check-config).
func TestValidateAuthConfig_UserIdentityRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"unknown user_identity": {
			keycloakBase + `user_identity: "sub"` + "\n", "user_identity must be"},
		"gno_address in clerk mode": {
			`auth_provider: "clerk"` + "\n" + `user_identity: "gno_address"` + "\n",
			`requires auth_provider "keycloak"`},
		"gno_address with the fallback left at its default (on)": {`
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
user_identity: "gno_address"
`, "requires keycloak_clerk_fallback: false"},
		"gno_address with the fallback explicitly on": {`
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
keycloak_clerk_fallback: true
user_identity: "gno_address"
`, "requires keycloak_clerk_fallback: false"},
		"blank-only user clients": {
			keycloakBase + `keycloak_user_clients: ["  ", ""]` + "\n", "keycloak_user_clients holds only blank entries"},
		"panel client in user clients, clerk mode": {
			`auth_provider: "clerk"` + "\n" + `keycloak_user_clients: ["memba-web", "gnomonitoring-panel"]` + "\n",
			"must not contain \"gnomonitoring-panel\""},
		"panel client in user clients, wallet mode": {
			keycloakBase + `user_identity: "gno_address"` + "\n" + `keycloak_user_clients: ["gnomonitoring-panel"]` + "\n",
			"must not contain \"gnomonitoring-panel\""},
		"user client also an admin client": {
			keycloakBase + `user_identity: "gno_address"
keycloak_allowed_clients: ["gnomonitoring-panel", "memba-web"]
keycloak_user_clients: ["memba-web"]
`, "is in both keycloak_allowed_clients and keycloak_user_clients"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validateYAML(t, tc.body)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// Before the cutover a config may still list memba-web as an admin client
// (it was there until 2026-12-17): in clerk_user_id mode the user clients are
// not used, so the overlap is not an error.
func TestValidateAuthConfig_OverlapAllowedInClerkUserIDMode(t *testing.T) {
	c, err := validateYAML(t, keycloakBase+`keycloak_allowed_clients: ["gnomonitoring-panel", "memba-web"]`+"\n")
	require.NoError(t, err)
	assert.False(t, c.WalletIdentity())
}

func TestReloadConfig_UserIdentityKeys(t *testing.T) {
	loadConfigFrom(t, reloadBase+authTestChains)

	t.Run("defaults are not a change", func(t *testing.T) {
		require.NoError(t, reloadFrom(t, reloadBase+"user_identity: clerk_user_id\nkeycloak_user_clients: [memba-web]\n"+authTestChains))
	})
	t.Run("user_identity changed is refused", func(t *testing.T) {
		err := reloadFrom(t, reloadBase+"keycloak_clerk_fallback: false\nuser_identity: gno_address\n"+authTestChains)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restart")
		assert.Equal(t, UserIdentityClerkUserID, Config.UserIdentity)
	})
	t.Run("user clients changed is refused", func(t *testing.T) {
		err := reloadFrom(t, reloadBase+"keycloak_user_clients: [vaas-web]\n"+authTestChains)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restart")
	})
}
