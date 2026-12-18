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
	// so keys set by an earlier test do not leak into this one, and put the
	// previous state back so this test does not leak into later ones.
	prevConfig, prevAuth, prevChains := Config, startupAuth, EnabledChains
	t.Cleanup(func() { Config, startupAuth, EnabledChains = prevConfig, prevAuth, prevChains })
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
keycloak_audience: "gnomonitoring-api"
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
keycloak_audience: "gnomonitoring-api"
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
keycloak_audience: "gnomonitoring-api"
`+authTestChains)

	assert.Equal(t, []string{"gnomonitoring-panel"}, Config.KeycloakAllowedClients)
}

func TestLoadConfig_KeycloakAllowedClientsExplicit(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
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
// realm. [] now means the panel default (earlier versions wrote [] back into
// config.yaml, so refusing it would stop those deployments from restarting);
// a list of blank entries stops startup.
func TestValidateAuthConfig_EmptyAllowedClients(t *testing.T) {
	for name, body := range map[string]string{
		"keycloak, flow []": `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
keycloak_allowed_clients: []
`,
		"clerk, flow []": `
auth_provider: "clerk"
keycloak_allowed_clients: []
`,
		"clerk, null": `
auth_provider: "clerk"
keycloak_allowed_clients:
`,
	} {
		t.Run(name, func(t *testing.T) {
			c, err := validateYAML(t, body)
			require.NoError(t, err)
			assert.Equal(t, []string{"gnomonitoring-panel"}, c.KeycloakAllowedClients)
		})
	}

	_, err := validateYAML(t, `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
keycloak_allowed_clients: ["  ", ""]
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only blank entries")
}

func TestValidateAuthConfig_AllowedClientsTrimmed(t *testing.T) {
	c, err := validateYAML(t, `
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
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
keycloak_audience: "gnomonitoring-api"
`, "dev_mode must not be enabled when keycloak_issuer is set"},
		{"with keycloak_issuer in keycloak mode", `
dev_mode: true
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
`, "dev_mode must not be enabled when keycloak_issuer is set"},
		{"in keycloak mode without issuer", `
dev_mode: true
auth_provider: "keycloak"
`, "dev_mode runs with auth_provider"},
		{"with clerk_secret_key", `
dev_mode: true
clerk_secret_key: "sk_live_abc"
`, "dev_mode must not be enabled when clerk_secret_key is set"},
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

func TestValidateAllowedOrigins_WildcardOnlyInDevMode(t *testing.T) {
	for _, tc := range []struct {
		name    string
		c       config
		wantErr bool
	}{
		{"wildcard outside dev_mode", config{AllowOrigin: "*", AllowedOrigins: []string{"*"}}, true},
		{"wildcard among exact origins", config{AllowOrigin: "https://memba.club,*", AllowedOrigins: []string{"https://memba.club", "*"}}, true},
		{"wildcard in dev_mode", config{DevMode: true, AllowOrigin: "*", AllowedOrigins: []string{"*"}}, false},
		{"exact origins", config{AllowedOrigins: []string{"https://memba.club"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAllowedOrigins(&tc.c)
			assert.Equal(t, tc.wantErr, err != nil, "err = %v", err)
		})
	}
}

// reloadFrom writes body over the config.yaml of the current test directory
// and runs ReloadConfig.
func reloadFrom(t *testing.T, body string) error {
	t.Helper()
	require.NoError(t, os.WriteFile("config.yaml", []byte(body), 0o600))
	return ReloadConfig()
}

const reloadBase = `
backend_port: "8989"
allow_origin: "https://memba.club/"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
`

// A reload runs the startup checks and defaults, and refuses to change the
// keys the auth middlewares were built from.
func TestReloadConfig(t *testing.T) {
	loadConfigFrom(t, reloadBase+authTestChains)

	t.Run("same auth keys: defaults and origins as at startup", func(t *testing.T) {
		require.NoError(t, reloadFrom(t, reloadBase+authTestChains))
		assert.Equal(t, []string{"gnomonitoring-panel"}, Config.KeycloakAllowedClients)
		assert.Equal(t, []string{"https://memba.club"}, Config.AllowedOrigins)
	})
	t.Run("dev_mode turned on is refused", func(t *testing.T) {
		require.Error(t, reloadFrom(t, reloadBase+"dev_mode: true\n"+authTestChains))
		assert.False(t, Config.DevMode)
	})
	t.Run("allowed clients changed is refused", func(t *testing.T) {
		err := reloadFrom(t, reloadBase+`keycloak_allowed_clients: ["gnomonitoring-panel", "memba-web"]`+"\n"+authTestChains)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restart")
	})
	t.Run("[] is the default, so it is not a change", func(t *testing.T) {
		require.NoError(t, reloadFrom(t, reloadBase+"keycloak_allowed_clients: []\n"+authTestChains))
		assert.Equal(t, []string{"gnomonitoring-panel"}, Config.KeycloakAllowedClients)
	})
	t.Run("audience changed is refused", func(t *testing.T) {
		err := reloadFrom(t, reloadBase+`keycloak_audience: "other-api"`+"\n"+authTestChains)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restart")
		assert.Equal(t, "gnomonitoring-api", Config.KeycloakAudience)
	})
	t.Run("blank allowed clients is refused", func(t *testing.T) {
		require.Error(t, reloadFrom(t, reloadBase+`keycloak_allowed_clients: [""]`+"\n"+authTestChains))
	})
	t.Run("wildcard origin is refused", func(t *testing.T) {
		require.Error(t, reloadFrom(t, `
backend_port: "8989"
allow_origin: "*"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
`+authTestChains))
		assert.Equal(t, []string{"https://memba.club"}, Config.AllowedOrigins)
	})
}

// WriteConfig after a reload must save a config the next start accepts.
func TestReloadThenWriteConfig_RestartsCleanly(t *testing.T) {
	loadConfigFrom(t, reloadBase+authTestChains)
	require.NoError(t, reloadFrom(t, reloadBase+authTestChains))
	require.NoError(t, WriteConfig())

	data, err := os.ReadFile("config.yaml")
	require.NoError(t, err)
	var c config
	require.NoError(t, yaml.Unmarshal(data, &c))
	require.NoError(t, validateAuthConfig(&c))
	assert.Equal(t, []string{"gnomonitoring-panel"}, c.KeycloakAllowedClients)
}

func TestValidateAuthConfig_IssuerMustBeHTTPS(t *testing.T) {
	for issuer, ok := range map[string]bool{
		"https://auth.samourai.app/realms/gno-world": true,
		"http://localhost:8080/realms/dev":           true,
		"http://127.0.0.1:8080/realms/dev":           true,
		"http://[::1]:8080/realms/dev":               true,
		"http://auth.samourai.app/realms/gno-world":  false,
		"ftp://auth.samourai.app/realms/gno-world":   false,
		"auth.samourai.app/realms/gno-world":         false,
	} {
		t.Run(issuer, func(t *testing.T) {
			c := config{AuthProvider: AuthProviderClerk, KeycloakIssuer: issuer, KeycloakAudience: "gnomonitoring-api"}
			err := validateAuthConfig(&c)
			assert.Equal(t, ok, err == nil, "err = %v", err)
		})
	}
}

// A config file that an earlier version rewrote with keycloak_allowed_clients:
// [] (clerk mode) must still start, and be written back with the default.
func TestLoadConfig_LegacyEmptyAllowedClientsRoundTrip(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
auth_provider: "clerk"
keycloak_allowed_clients: []
`+authTestChains)
	assert.Equal(t, []string{"gnomonitoring-panel"}, Config.KeycloakAllowedClients)

	require.NoError(t, WriteConfig())
	data, err := os.ReadFile("config.yaml")
	require.NoError(t, err)
	var c config
	require.NoError(t, yaml.Unmarshal(data, &c))
	require.NoError(t, validateAuthConfig(&c))
	assert.Equal(t, []string{"gnomonitoring-panel"}, c.KeycloakAllowedClients)
}

// keycloak_audience is optional and trimmed; it is checked by the verifier.
func TestLoadConfig_KeycloakAudience(t *testing.T) {
	loadConfigFrom(t, `
backend_port: "8989"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: " gnomonitoring-api "
`+authTestChains)
	assert.Equal(t, "gnomonitoring-api", Config.KeycloakAudience)
}

// keycloak_audience is required whenever keycloak_issuer is set, in both
// modes: without it a panel token meant for another service opens this API.
func TestValidateAuthConfig_AudienceRequiredWithIssuer(t *testing.T) {
	for _, mode := range []string{AuthProviderClerk, AuthProviderKeycloak} {
		for _, audience := range []string{"", "  "} {
			c := config{AuthProvider: mode, KeycloakIssuer: "https://auth.samourai.app/realms/gno-world", KeycloakAudience: audience}
			err := validateAuthConfig(&c)
			require.Error(t, err, "mode %s, audience %q", mode, audience)
			assert.Contains(t, err.Error(), "keycloak_audience is required")
		}
	}
	// No issuer: Keycloak is not used, so no audience is needed.
	c := config{AuthProvider: AuthProviderClerk}
	assert.NoError(t, validateAuthConfig(&c))
}

// authKeysOf compares client lists without losing information: a single
// client id holding a comma is not the same list as two client ids.
func TestAuthKeysOf_ListsLossless(t *testing.T) {
	joined := config{KeycloakAllowedClients: []string{"a,b"}, KeycloakUserClients: []string{"c,d"}}
	split := config{KeycloakAllowedClients: []string{"a", "b"}, KeycloakUserClients: []string{"c", "d"}}
	if authKeysOf(&joined) == authKeysOf(&split) {
		t.Fatal(`authKeysOf treats ["a,b"] and ["a","b"] as the same list`)
	}
	same := config{KeycloakAllowedClients: []string{"a", "b"}, KeycloakUserClients: []string{"c", "d"}}
	if authKeysOf(&same) != authKeysOf(&split) {
		t.Fatal("authKeysOf differs for equal lists")
	}
}
