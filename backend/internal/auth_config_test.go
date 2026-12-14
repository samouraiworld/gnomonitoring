package internal

import (
	"os"
	"testing"

	"gopkg.in/yaml.v2"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadConfigFrom writes body to a config.yaml in a temp dir, runs LoadConfig
// there, and restores the working directory afterwards. It mirrors the setup
// the other config tests do by hand.
func loadConfigFrom(t *testing.T, body string) {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/config.yaml", []byte(body), 0o600))

	originalWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(originalWd) })

	// LoadConfig unmarshals into the existing Config: start from a blank one
	// so keys set by an earlier test do not leak into this one.
	Config = config{}
	LoadConfig()
}

const authTestChains = `
chains:
  test12:
    rpc_endpoint: "https://rpc.test12.testnets.gno.land"
    graphql: "https://indexer.test12.testnets.gno.land/graphql/query"
    gnoweb: "https://test12.testnets.gno.land"
    enabled: true
`

// Every currently deployed config.yaml predates the auth_provider key, so an
// absent key must keep the instance on Clerk rather than breaking startup.
func TestLoadConfig_AuthProviderDefaultsToClerk(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
clerk_secret_key: "test_key"
`+authTestChains)

	assert.Equal(t, AuthProviderClerk, Config.AuthProvider)
	assert.True(t, Config.ClerkFallbackEnabled(), "the Clerk fallback must default on")
}

func TestLoadConfig_KeycloakProvider(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
`+authTestChains)

	assert.Equal(t, AuthProviderKeycloak, Config.AuthProvider)
	assert.Equal(t, "https://auth.samourai.app/realms/gno-world", Config.KeycloakIssuer)
	assert.True(t, Config.ClerkFallbackEnabled(), "absent keycloak_clerk_fallback must mean on, not off")
}

// Dropping the Clerk fallback must be an explicit opt-out, since doing it
// before memba and gnolove cut over 401s their live traffic.
func TestLoadConfig_KeycloakClerkFallbackCanBeDisabled(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_clerk_fallback: false
`+authTestChains)

	assert.False(t, Config.ClerkFallbackEnabled())
}

// The audience boundary must exist by default: gno-world is shared, so an
// absent keycloak_allowed_clients must mean "this backend's own client", never
// "any client in the realm".
func TestLoadConfig_KeycloakAllowedClientsDefaultsToOwnClient(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
`+authTestChains)

	assert.Equal(t, []string{"gnomonitoring-panel"}, Config.KeycloakAllowedClients)
}

func TestLoadConfig_KeycloakAllowedClientsExplicit(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_allowed_clients:
  - "gnomonitoring-panel"
  - "memba-web"
`+authTestChains)

	assert.Equal(t, []string{"gnomonitoring-panel", "memba-web"}, Config.KeycloakAllowedClients)
}

// The panel default also applies in Clerk mode: /admin/* checks the list in
// every auth_provider mode.
func TestLoadConfig_KeycloakAllowedClientsDefaultsInClerkMode(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
clerk_secret_key: "test_key"
`+authTestChains)

	assert.Equal(t, []string{"gnomonitoring-panel"}, Config.KeycloakAllowedClients)
}

// validateYAML parses body as config.yaml would be and validates its auth keys.
func validateYAML(t *testing.T, body string) (config, error) {
	t.Helper()
	var c config
	require.NoError(t, yaml.Unmarshal([]byte(body), &c))
	err := validateAuthConfig(&c)
	return c, err
}

// An empty keycloak_allowed_clients used to accept every client of the shared
// realm. Startup must now refuse it, in both modes, however it is written.
func TestValidateAuthConfig_RefusesEmptyAllowedClients(t *testing.T) {
	for name, body := range map[string]string{
		"keycloak, flow []": `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_allowed_clients: []
`,
		"clerk, flow []": `
auth_provider: "clerk"
keycloak_allowed_clients: []
`,
		"keycloak, blank entry": `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_allowed_clients: ["  "]
`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validateYAML(t, body)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "keycloak_allowed_clients is empty")
		})
	}
}

func TestValidateAuthConfig_AllowedClientsTrimmed(t *testing.T) {
	c, err := validateYAML(t, `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_allowed_clients: [" gnomonitoring-panel ", ""]
`)
	require.NoError(t, err)
	assert.Equal(t, []string{"gnomonitoring-panel"}, c.KeycloakAllowedClients)
}

// dev_mode disables authentication: it must not start next to a real
// Keycloak setup.
func TestValidateAuthConfig_DevMode(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		wantErr string
	}{
		{"with keycloak_issuer in clerk mode", `
dev_mode: true
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
`, "dev_mode must not be enabled when keycloak_issuer is set"},
		{"with keycloak_issuer in keycloak mode", `
dev_mode: true
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
`, "dev_mode must not be enabled when keycloak_issuer is set"},
		{"in keycloak mode without issuer", `
dev_mode: true
auth_provider: "keycloak"
`, "dev_mode runs with auth_provider"},
		{"alone", `
dev_mode: true
`, ""},
		{"with a blank keycloak_issuer", `
dev_mode: true
keycloak_issuer: "  "
`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateYAML(t, tc.body)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestValidateAuthConfig_KeycloakModeNeedsIssuer(t *testing.T) {
	_, err := validateYAML(t, `auth_provider: "keycloak"`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "keycloak_issuer is required")
}

func TestLoadConfig_AllowOriginParsing(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
allow_origin: "https://memba.club/, https://panel.example.com ,,"
`+authTestChains)

	assert.Equal(t, []string{"https://memba.club", "https://panel.example.com"}, Config.AllowedOrigins)
}
