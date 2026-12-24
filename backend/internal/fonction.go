package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/telegram"
	"gopkg.in/yaml.v2"
	"gorm.io/gorm"
)

// ConfigMu protects mutations to Config and EnabledChains from the admin API.
// Existing readers (monitoring goroutines) do not hold this lock; mutations are
// infrequent enough that eventual consistency is acceptable.
var ConfigMu sync.Mutex

type ChainConfig struct {
	RPCEndpoints     []string `yaml:"rpc_endpoints"`
	GraphqlEndpoints []string `yaml:"graphqls"`
	GnowebEndpoints  []string `yaml:"gnowebs"`
	Enabled          bool     `yaml:"enabled"`
}

func (c *ChainConfig) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		RPCEndpoint      string   `yaml:"rpc_endpoint"`
		RPCEndpoints     []string `yaml:"rpc_endpoints"`
		GraphqlEndpoint  string   `yaml:"graphql"`
		GraphqlEndpoints []string `yaml:"graphqls"`
		GnowebEndpoint   string   `yaml:"gnoweb"`
		GnowebEndpoints  []string `yaml:"gnowebs"`
		Enabled          bool     `yaml:"enabled"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	c.Enabled = raw.Enabled
	if len(raw.RPCEndpoints) > 0 {
		c.RPCEndpoints = raw.RPCEndpoints
	} else if raw.RPCEndpoint != "" {
		c.RPCEndpoints = []string{raw.RPCEndpoint}
	}
	if len(raw.GraphqlEndpoints) > 0 {
		c.GraphqlEndpoints = raw.GraphqlEndpoints
	} else if raw.GraphqlEndpoint != "" {
		c.GraphqlEndpoints = []string{raw.GraphqlEndpoint}
	}
	if len(raw.GnowebEndpoints) > 0 {
		c.GnowebEndpoints = raw.GnowebEndpoints
	} else if raw.GnowebEndpoint != "" {
		c.GnowebEndpoints = []string{raw.GnowebEndpoint}
	}
	return nil
}

func (c *ChainConfig) RPCEndpoint() string {
	if len(c.RPCEndpoints) == 0 {
		return ""
	}
	return c.RPCEndpoints[0]
}

func (c *ChainConfig) GraphqlEndpoint() string {
	if len(c.GraphqlEndpoints) == 0 {
		return ""
	}
	return c.GraphqlEndpoints[0]
}

func (c *ChainConfig) GnowebEndpoint() string {
	if len(c.GnowebEndpoints) == 0 {
		return ""
	}
	return c.GnowebEndpoints[0]
}

type DatabaseConfig struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	DBName   string `yaml:"dbname"`
	SSLMode  string `yaml:"sslmode"` // "disable" for local docker-compose, "require" for managed PG
}

func (c DatabaseConfig) DSN() string {
	sslmode := c.SSLMode
	if sslmode == "" {
		sslmode = "disable"
	}
	return fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		c.Host, c.Port, c.User, c.Password, c.DBName, sslmode)
}

type config struct {
	BackendPort    string `yaml:"backend_port"`
	AllowOrigin    string `yaml:"allow_origin"`
	MetricsPort    int    `yaml:"metrics_port"`
	ClerkSecretKey string `yaml:"clerk_secret_key"`
	// AuthProvider selects which identity provider protects the API:
	// "clerk" (default, back-compat) or "keycloak". See internal/api/auth.go.
	AuthProvider string `yaml:"auth_provider"`
	// KeycloakIssuer is the realm's OIDC issuer URL, e.g.
	// "https://auth.samourai.app/realms/gno-world". Required when
	// AuthProvider is "keycloak". /admin/* accepts Keycloak tokens only, in
	// every mode, so without it /admin/* answers 503. Refused with DevMode.
	KeycloakIssuer string `yaml:"keycloak_issuer"`
	// KeycloakClerkFallback keeps the general (non-/admin) routes accepting
	// Clerk tokens in addition to Keycloak ones while AuthProvider is
	// "keycloak". Those routes are called by memba's /alerts page and
	// gnolove's leaderboard-webhooks route with tokens from *their* Clerk
	// sessions; turning this off before those two apps have cut over to
	// Keycloak breaks them with 401s. Defaults to true.
	KeycloakClerkFallback *bool `yaml:"keycloak_clerk_fallback"`
	// KeycloakAllowedClients names the realm clients whose tokens this backend
	// accepts (checked against the token's azp). The realm is shared with other
	// apps; without this any client in the realm could authenticate here.
	// Absent or []: ["gnomonitoring-panel"]. Only blank entries: startup stops.
	KeycloakAllowedClients []string `yaml:"keycloak_allowed_clients"`
	// KeycloakAudience must be one of the "aud" values of every Keycloak token
	// (e.g. "gnomonitoring-api", added by an audience mapper on the
	// gnomonitoring-panel client). Required whenever keycloak_issuer is set.
	KeycloakAudience string `yaml:"keycloak_audience"`
	// UserIdentity says what the user routes (/webhooks/*, /users, /usersH,
	// /alert-contacts) key their rows by: "clerk_user_id" (default, today's
	// behaviour) or "gno_address" (after the cutover: Keycloak tokens with a
	// wallet proof only, rows keyed by the proven gno address). Read once at
	// startup; see internal/api/walletproof.go.
	UserIdentity string `yaml:"user_identity"`
	// KeycloakUserClients names the realm clients whose tokens the user routes
	// accept when UserIdentity is "gno_address" (checked against azp). Ignored
	// in "clerk_user_id" mode. Absent or []: ["memba-web"]. Never holds the
	// panel client: /admin/* is the panel's, user routes are the apps'.
	KeycloakUserClients    []string                `yaml:"keycloak_user_clients"`
	DevMode                bool                    `yaml:"dev_mode"`
	TokenTelegramValidator string                  `yaml:"token_telegram_validator"`
	TokenTelegramGovdao    string                  `yaml:"token_telegram_govdao"`
	Chains                 map[string]*ChainConfig `yaml:"chains"`
	DefaultChain           string                  `yaml:"default_chain"`
	Database               DatabaseConfig          `yaml:"database"`

	// TrustedProxyHeader names the header a trusted reverse proxy sets to the
	// real client IP (e.g. "X-Real-IP"), used by the public API rate limiter.
	// Empty (default) means r.RemoteAddr is used. Only set it when the API
	// port is reachable through that proxy alone, otherwise clients can forge
	// the header to bypass the limit.
	TrustedProxyHeader string `yaml:"trusted_proxy_header"`
	// RateLimitPerSecond and RateLimitBurst size the per-IP token bucket on
	// the public API routes. Values <= 0 fall back to the defaults in
	// internal/api/ratelimit.go. Read once at startup.
	RateLimitPerSecond float64 `yaml:"rate_limit_per_second"`
	RateLimitBurst     int     `yaml:"rate_limit_burst"`

	// Parsed at load time from AllowOrigin (comma-separated).
	AllowedOrigins []string `yaml:"-"`
}

// Supported user_identity values.
const (
	UserIdentityClerkUserID = "clerk_user_id"
	UserIdentityGnoAddress  = "gno_address"
)

// WalletIdentity reports whether the user routes require a wallet proof and
// key rows by the proven gno address (user_identity: gno_address).
func (c *config) WalletIdentity() bool {
	return c.UserIdentity == UserIdentityGnoAddress
}

// Supported auth_provider values.
const (
	AuthProviderClerk    = "clerk"
	AuthProviderKeycloak = "keycloak"
)

var Config config

// ClerkFallbackEnabled reports whether the general (non-/admin) routes should
// still accept Clerk tokens while running in Keycloak mode.
func (c *config) ClerkFallbackEnabled() bool {
	return c.KeycloakClerkFallback == nil || *c.KeycloakClerkFallback
}

// defaultKeycloakAllowedClients is used when keycloak_allowed_clients is absent.
// Literal rather than keycloakauth.PanelClientID: this package is the config
// root and must not depend on a consumer of its config.
var defaultKeycloakAllowedClients = []string{"gnomonitoring-panel"}

// defaultKeycloakUserClients is used when keycloak_user_clients is absent.
var defaultKeycloakUserClients = []string{"memba-web"}

// trimClients trims the entries of clients and drops blank ones.
func trimClients(clients []string) []string {
	out := make([]string, 0, len(clients))
	for _, id := range clients {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// validateAuthConfig checks the authentication keys of c and fills their
// defaults. It returns an error for any setting that must stop startup.
func validateAuthConfig(c *config) error {
	// Default auth_provider to "clerk" so config files predating this key
	// keep working unchanged until the cutover is deliberately flipped.
	if c.AuthProvider == "" {
		c.AuthProvider = AuthProviderClerk
	}
	switch c.AuthProvider {
	case AuthProviderClerk, AuthProviderKeycloak:
	default:
		return fmt.Errorf("auth_provider must be %q or %q, got %q",
			AuthProviderClerk, AuthProviderKeycloak, c.AuthProvider)
	}
	c.KeycloakIssuer = strings.TrimSpace(c.KeycloakIssuer)
	c.KeycloakAudience = strings.TrimSpace(c.KeycloakAudience)

	// dev_mode opens every authenticated route and lets X-Debug-UserID act as
	// any user. It may only run where no real authentication is configured,
	// so a production config that also turns it on fails here instead of
	// serving its admin routes to anyone.
	if c.DevMode && c.KeycloakIssuer != "" {
		return fmt.Errorf("dev_mode must not be enabled when keycloak_issuer is set: " +
			"dev_mode disables authentication; remove one of the two")
	}
	if c.DevMode && strings.TrimSpace(c.ClerkSecretKey) != "" {
		return fmt.Errorf("dev_mode must not be enabled when clerk_secret_key is set: " +
			"dev_mode disables authentication; remove one of the two")
	}
	if c.DevMode && c.AuthProvider == AuthProviderKeycloak {
		return fmt.Errorf("dev_mode runs with auth_provider %q and no keycloak_issuer, got auth_provider %q",
			AuthProviderClerk, c.AuthProvider)
	}
	if c.AuthProvider == AuthProviderKeycloak && c.KeycloakIssuer == "" {
		return fmt.Errorf("keycloak_issuer is required when auth_provider is %q", AuthProviderKeycloak)
	}
	if c.KeycloakIssuer != "" {
		if err := validateIssuerURL(c.KeycloakIssuer); err != nil {
			return err
		}
		// Without an audience, a token the panel obtained for another service
		// of the realm would open this API, /admin/* included.
		if c.KeycloakAudience == "" {
			return fmt.Errorf("keycloak_audience is required when keycloak_issuer is set: " +
				"add an audience mapper to the gnomonitoring-panel client in the realm, " +
				"then set it to that audience, e.g. \"gnomonitoring-api\" (see docs/authentication.md)")
		}
	}

	// /admin/* checks keycloak_allowed_clients in every auth_provider mode.
	// Absent or [] means only this backend's own panel client, never "accept
	// every client of the realm". [] is treated as absent because earlier
	// versions wrote it back into config.yaml (WriteConfig) whenever the list
	// was unset; refusing it would stop those deployments from restarting.
	if len(c.KeycloakAllowedClients) == 0 {
		if c.KeycloakAllowedClients != nil {
			log.Printf("Config warning: keycloak_allowed_clients is [], using the default %q", defaultKeycloakAllowedClients)
		}
		c.KeycloakAllowedClients = slices.Clone(defaultKeycloakAllowedClients)
	}
	clients := trimClients(c.KeycloakAllowedClients)
	if len(clients) == 0 {
		return fmt.Errorf("keycloak_allowed_clients holds only blank entries: list the realm clients "+
			"whose tokens are accepted, e.g. %q, or remove the key to use that default", defaultKeycloakAllowedClients)
	}
	c.KeycloakAllowedClients = clients

	if c.KeycloakClerkFallback == nil {
		// Default on: see the field comment — dropping it early is an outage
		// for memba, so it must be an explicit opt-out.
		enabled := true
		c.KeycloakClerkFallback = &enabled
	}
	return validateUserIdentity(c)
}

// validateUserIdentity checks user_identity and keycloak_user_clients and fills
// their defaults. Called by validateAuthConfig after the other auth keys are
// normalized.
func validateUserIdentity(c *config) error {
	c.UserIdentity = strings.TrimSpace(c.UserIdentity)
	if c.UserIdentity == "" {
		c.UserIdentity = UserIdentityClerkUserID
	}
	switch c.UserIdentity {
	case UserIdentityClerkUserID, UserIdentityGnoAddress:
	default:
		return fmt.Errorf("user_identity must be %q or %q, got %q",
			UserIdentityClerkUserID, UserIdentityGnoAddress, c.UserIdentity)
	}

	// Same rule as keycloak_allowed_clients: absent or [] is the default,
	// blank-only is a mistake. Checked in both modes so a bad list is found
	// before the cutover flips the flag, not during it.
	if len(c.KeycloakUserClients) == 0 {
		c.KeycloakUserClients = slices.Clone(defaultKeycloakUserClients)
	}
	userClients := trimClients(c.KeycloakUserClients)
	if len(userClients) == 0 {
		return fmt.Errorf("keycloak_user_clients holds only blank entries: list the realm clients "+
			"whose tokens the user routes accept, e.g. %q, or remove the key to use that default", defaultKeycloakUserClients)
	}
	c.KeycloakUserClients = userClients
	// The panel signs in admins: its tokens carry the panel's admin role and
	// must never open the user routes, which key rows by a wallet address.
	for _, panel := range defaultKeycloakAllowedClients {
		if slices.Contains(c.KeycloakUserClients, panel) {
			return fmt.Errorf("keycloak_user_clients must not contain %q: that client is for /admin/* only", panel)
		}
	}

	if !c.WalletIdentity() {
		return nil
	}
	if c.AuthProvider != AuthProviderKeycloak {
		return fmt.Errorf("user_identity %q requires auth_provider %q, got %q",
			UserIdentityGnoAddress, AuthProviderKeycloak, c.AuthProvider)
	}
	// A wallet proof is a Keycloak claim; a Clerk token cannot carry one, so
	// the fallback would only let non-wallet sessions in. Default on, so it
	// must be turned off explicitly.
	if c.ClerkFallbackEnabled() {
		return fmt.Errorf("user_identity %q requires keycloak_clerk_fallback: false "+
			"(the user routes then accept wallet-proof Keycloak tokens only)", UserIdentityGnoAddress)
	}
	for _, id := range c.KeycloakUserClients {
		if slices.Contains(c.KeycloakAllowedClients, id) {
			return fmt.Errorf("client %q is in both keycloak_allowed_clients and keycloak_user_clients: "+
				"with user_identity %q, list admin clients and user clients apart", id, UserIdentityGnoAddress)
		}
	}
	return nil
}

// validateIssuerURL requires an https issuer: the signing keys are fetched from
// it, so over plain http anyone on the path could serve their own keys and mint
// admin tokens. http is accepted for a loopback host only (local Keycloak).
func validateIssuerURL(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return fmt.Errorf("keycloak_issuer %q is not a URL", issuer)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" || net.ParseIP(host).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("keycloak_issuer %q must be an https URL (http only for a loopback host)", issuer)
}

// AllowedOriginsSnapshot returns the configured CORS origins. It reads under
// ConfigMu because ReloadConfig replaces Config while requests are served; the
// slice itself is never modified after it is built.
func AllowedOriginsSnapshot() []string {
	ConfigMu.Lock()
	defer ConfigMu.Unlock()
	return Config.AllowedOrigins
}

// parseAllowedOrigins splits allow_origin (comma-separated) into exact origins.
// A browser's Origin header never ends with "/", so a trailing slash in the
// config is dropped rather than making that origin never match.
func parseAllowedOrigins(raw string) []string {
	var origins []string
	for _, part := range strings.Split(raw, ",") {
		if origin := strings.TrimRight(strings.TrimSpace(part), "/"); origin != "" {
			origins = append(origins, origin)
		}
	}
	return origins
}

// validateAllowedOrigins refuses the "*" wildcard outside dev_mode: production
// lists exact origins.
func validateAllowedOrigins(c *config) error {
	if slices.Contains(c.AllowedOrigins, "*") && !c.DevMode {
		return fmt.Errorf("allow_origin must list exact origins outside dev_mode, got %q", c.AllowOrigin)
	}
	return nil
}

// authKeys are the config keys read once at startup to build the auth
// middlewares (internal/api/auth.go) or read on every request against them
// (dev_mode). ReloadConfig refuses to change them: that needs a restart.
type authKeys struct {
	devMode        bool
	authProvider   string
	keycloakIssuer string
	allowedClients string
	audience       string
	clerkFallback  bool
	clerkSecretKey string
	userIdentity   string
	userClients    string
}

func authKeysOf(c *config) authKeys {
	return authKeys{
		devMode:        c.DevMode,
		authProvider:   c.AuthProvider,
		keycloakIssuer: c.KeycloakIssuer,
		allowedClients: listKey(c.KeycloakAllowedClients),
		audience:       c.KeycloakAudience,
		clerkFallback:  c.ClerkFallbackEnabled(),
		clerkSecretKey: c.ClerkSecretKey,
		userIdentity:   c.UserIdentity,
		userClients:    listKey(c.KeycloakUserClients),
	}
}

// listKey encodes a list of config values for comparison without losing
// information: strings.Join(list, ",") would make ["a,b"] equal ["a", "b"].
func listKey(list []string) string {
	return fmt.Sprintf("%q", list)
}

// startupAuth holds the auth keys LoadConfig validated.
var startupAuth authKeys

// EnabledChains holds the IDs of all chains with Enabled: true, sorted alphabetically.
var EnabledChains []string

// isPublicUnicastIP reports whether ip is safe to connect to for an
// outbound webhook: not loopback, not link-local (this also blocks the
// 169.254.169.254 cloud metadata endpoint), not a private (RFC1918/RFC4193)
// range, not unspecified, and not multicast.
func isPublicUnicastIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	return true
}

// errRefusedAddress marks a dial guardedDialContext refused; its message
// names the host and address only.
var errRefusedAddress = errors.New("webhook address refused")

// guardedDialContext resolves the target address and refuses to connect if
// any resolved IP is not a public unicast address. This closes the
// DNS-rebinding gap left by registration-time-only URL validation
// (validateWebhookURL in internal/api/api.go): the allowlisted hostname
// (discord.com, hooks.slack.com, ...) could in principle later resolve to an
// internal address, and this check re-validates on every connection attempt,
// not just once at webhook-registration time.
func guardedDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses found for %s: %w", host, errRefusedAddress)
	}
	for _, ip := range ips {
		if !isPublicUnicastIP(ip) {
			return nil, fmt.Errorf("refusing to dial non-public address %s (resolved from %s): %w", ip, host, errRefusedAddress)
		}
	}
	// Try every validated address in order rather than only ips[0]: a
	// transient issue reaching the first resolved address (e.g. an IPv6
	// address during a partial network/IPv6 outage) shouldn't fail the whole
	// dial when another already-validated address would have worked.
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// alertHTTPClient is reused across all webhook dispatches to enable TCP
// connection pooling. Its transport re-validates the resolved IP on every
// connection (see guardedDialContext) so a webhook host that later resolves
// to a private/loopback address (DNS rebinding) is refused at send time, not
// just at registration time.
var alertHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		DialContext: guardedDialContext,
	},
}

// LoadConfig reads config.yaml, validates chains, and initialises EnabledChains.
func LoadConfig() {
	data, err := os.ReadFile("config.yaml")
	if err != nil {
		log.Fatalf("Error reading config file: %v", err)
	}

	err = yaml.Unmarshal(data, &Config)
	if err != nil {
		log.Fatalf("Error parsing config file: %v", err)
	}

	if len(Config.Chains) == 0 {
		log.Fatalf("Config error: no chains defined under 'chains:'")
	}

	if err := validateAuthConfig(&Config); err != nil {
		log.Fatalf("Config error: %v", err)
	}
	startupAuth = authKeysOf(&Config)
	log.Printf("Auth provider: %s (keycloak clerk fallback: %v, allowed clients: %v, audience: %q)",
		Config.AuthProvider, *Config.KeycloakClerkFallback, Config.KeycloakAllowedClients, Config.KeycloakAudience)
	if Config.KeycloakIssuer == "" && !Config.DevMode {
		log.Printf("[auth] WARNING: keycloak_issuer is empty: /admin/* answers 503 until it is set " +
			"(admin routes accept Keycloak tokens only, in every auth_provider mode)")
	}

	// Build EnabledChains sorted alphabetically. Reset first: LoadConfig
	// appends, so without this a second call in the same process (only tests
	// do it today) accumulates duplicates and corrupts DefaultChain.
	EnabledChains = nil
	for id, chain := range Config.Chains {
		if chain.Enabled {
			EnabledChains = append(EnabledChains, id)
		}
	}
	sort.Strings(EnabledChains)
	log.Printf("Enabled chains: %v", EnabledChains)

	// Validate default_chain: it must exist in Chains and be enabled.
	// Fall back to EnabledChains[0] if not set or invalid.
	if Config.DefaultChain != "" {
		chain, ok := Config.Chains[Config.DefaultChain]
		if (!ok || !chain.Enabled) && len(EnabledChains) == 0 {
			// No chain to fall back to: stop with the reason instead of the
			// index-out-of-range panic below.
			log.Fatalf("Config error: default_chain %q is not an enabled chain, and no chain is enabled", Config.DefaultChain)
		}
		if !ok {
			log.Printf("Config warning: default_chain %q not found in chains, falling back to %q", Config.DefaultChain, EnabledChains[0])
			Config.DefaultChain = EnabledChains[0]
		} else if !chain.Enabled {
			log.Printf("Config warning: default_chain %q is not enabled, falling back to %q", Config.DefaultChain, EnabledChains[0])
			Config.DefaultChain = EnabledChains[0]
		}
	} else if len(EnabledChains) > 0 {
		Config.DefaultChain = EnabledChains[0]
	}
	log.Printf("Default chain: %v", Config.DefaultChain)

	Config.AllowedOrigins = parseAllowedOrigins(Config.AllowOrigin)
	if err := validateAllowedOrigins(&Config); err != nil {
		log.Fatalf("Config error: %v", err)
	}

	log.Printf("DevMode value: %v", Config.DevMode)
	log.Printf("Allowed CORS origins: %v", Config.AllowedOrigins)
}

// GetChainConfig returns the ChainConfig for chainID, or an error if not found.
func (c *config) GetChainConfig(chainID string) (*ChainConfig, error) {
	chain, ok := c.Chains[chainID]
	if !ok {
		return nil, fmt.Errorf("unknown chain ID: %q", chainID)
	}
	return chain, nil
}

// ValidateChainID returns an error if chainID is not present in Chains.
func (c *config) ValidateChainID(chainID string) error {
	if _, ok := c.Chains[chainID]; !ok {
		return fmt.Errorf("invalid chain ID: %q", chainID)
	}
	return nil
}

// ReloadConfig re-reads config.yaml and replaces Config + EnabledChains in memory.
func ReloadConfig() error {
	data, err := os.ReadFile("config.yaml")
	if err != nil {
		return fmt.Errorf("ReloadConfig: %w", err)
	}
	var newCfg config
	if err := yaml.Unmarshal(data, &newCfg); err != nil {
		return fmt.Errorf("ReloadConfig: %w", err)
	}
	// Same checks and defaults as LoadConfig: an unvalidated reload could turn
	// dev_mode on next to real auth, and would leave keycloak_allowed_clients
	// nil, which WriteConfig then saves as [] and the next start refuses.
	if err := validateAuthConfig(&newCfg); err != nil {
		return fmt.Errorf("ReloadConfig: %w", err)
	}
	if authKeysOf(&newCfg) != startupAuth {
		return fmt.Errorf("ReloadConfig: dev_mode, auth_provider, keycloak_*, clerk_secret_key, " +
			"user_identity or keycloak_user_clients changed; they apply only at startup: restart the backend instead")
	}
	newCfg.AllowedOrigins = parseAllowedOrigins(newCfg.AllowOrigin)
	if err := validateAllowedOrigins(&newCfg); err != nil {
		return fmt.Errorf("ReloadConfig: %w", err)
	}
	ConfigMu.Lock()
	defer ConfigMu.Unlock()
	Config = newCfg
	EnabledChains = nil
	for id, chain := range Config.Chains {
		if chain.Enabled {
			EnabledChains = append(EnabledChains, id)
		}
	}
	sort.Strings(EnabledChains)
	log.Printf("[config] reloaded: enabled chains=%v", EnabledChains)
	return nil
}

// WriteConfig serializes the current in-memory Config to config.yaml.
// Note: the written file will not preserve comments from the original template.
func WriteConfig() error {
	ConfigMu.Lock()
	data, err := yaml.Marshal(Config)
	ConfigMu.Unlock()
	if err != nil {
		return fmt.Errorf("WriteConfig: %w", err)
	}
	return os.WriteFile("config.yaml", data, 0644)
}

// AddChain adds a new chain to Config and, if enabled, to EnabledChains.
// Returns an error if the chain ID already exists.
func AddChain(id string, cfg *ChainConfig) error {
	ConfigMu.Lock()
	defer ConfigMu.Unlock()
	if _, exists := Config.Chains[id]; exists {
		return fmt.Errorf("chain %q already exists", id)
	}
	if Config.Chains == nil {
		Config.Chains = make(map[string]*ChainConfig)
	}
	Config.Chains[id] = cfg
	if cfg.Enabled {
		EnabledChains = append(EnabledChains, id)
		sort.Strings(EnabledChains)
	}
	return nil
}

// RemoveChain removes a chain from Config and EnabledChains.
func RemoveChain(id string) {
	ConfigMu.Lock()
	defer ConfigMu.Unlock()
	delete(Config.Chains, id)
	for i, c := range EnabledChains {
		if c == id {
			EnabledChains = append(EnabledChains[:i], EnabledChains[i+1:]...)
			break
		}
	}
}

// SetChainEnabled updates the Enabled flag for a chain and rebuilds EnabledChains.
func SetChainEnabled(id string, enabled bool) error {
	ConfigMu.Lock()
	defer ConfigMu.Unlock()
	chain, ok := Config.Chains[id]
	if !ok {
		return fmt.Errorf("unknown chain %q", id)
	}
	chain.Enabled = enabled
	EnabledChains = nil
	for cid, c := range Config.Chains {
		if c.Enabled {
			EnabledChains = append(EnabledChains, cid)
		}
	}
	sort.Strings(EnabledChains)
	return nil
}

// EnabledChainsSnapshot returns a copy of EnabledChains taken under ConfigMu,
// safe to call while the admin API adds, removes or toggles chains.
func EnabledChainsSnapshot() []string {
	ConfigMu.Lock()
	defer ConfigMu.Unlock()
	return append([]string(nil), EnabledChains...)
}

// GetEnabledChainIDs returns a sorted slice of all enabled chain IDs.
func (c *config) GetEnabledChainIDs() []string {
	var ids []string
	for id, chain := range c.Chains {
		if chain.Enabled {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// DiscordEmbed mirrors the subset of Discord's embed object this project
// uses. See https://discord.com/developers/docs/resources/channel#embed-object
// for the full schema.
type DiscordEmbed struct {
	Title       string              `json:"title,omitempty"`
	URL         string              `json:"url,omitempty"`
	Description string              `json:"description,omitempty"`
	Color       int                 `json:"color,omitempty"`
	Fields      []DiscordEmbedField `json:"fields,omitempty"`
	Footer      *DiscordEmbedFooter `json:"footer,omitempty"`
}

type DiscordEmbedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

type DiscordEmbedFooter struct {
	Text string `json:"text"`
}

// SendDiscordEmbed posts a single rich embed to a Discord webhook, used by
// the daily report for a channel-appropriate rendering instead of a plain
// text message (see SendDiscordAlert for the plain-text incident-alert path,
// unchanged).
func SendDiscordEmbed(embed DiscordEmbed, webhookURL string) error {
	payload := map[string]any{"embeds": []DiscordEmbed{embed}}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal discord embed: %w", err)
	}

	resp, err := alertHTTPClient.Post(webhookURL, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("error sending Discord embed: %w", scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord webhook HTTP status: %d", resp.StatusCode)
	}
	return nil
}

// SendDiscordAlertEmbed posts a single rich embed alongside a plain-text
// content string to a Discord webhook. content carries @mentions, which
// Discord does not parse when written inside an embed (see
// RenderAlertDiscordEmbed); an empty content is omitted from the payload
// entirely rather than sent as "". allowed restricts which of those
// mentions actually ping (see DiscordAllowedMentionsFor).
func SendDiscordAlertEmbed(content string, allowed DiscordAllowedMentions, embed DiscordEmbed, webhookURL string) error {
	if allowed.Parse == nil {
		allowed.Parse = []string{}
	}
	payload := map[string]any{"embeds": []DiscordEmbed{embed}, "allowed_mentions": allowed}
	if content != "" {
		payload["content"] = content
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal discord alert embed: %w", err)
	}

	resp, err := alertHTTPClient.Post(webhookURL, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("error sending Discord alert embed: %w", scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord webhook HTTP status: %d", resp.StatusCode)
	}
	return nil
}

func SendDiscordAlert(msg string, webhookURL string) error {
	payload := map[string]string{"content": msg}
	body, _ := json.Marshal(payload)

	resp, err := alertHTTPClient.Post(webhookURL, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("error sending Discord alert: %w", scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord webhook HTTP status: %d", resp.StatusCode)
	}
	return nil
}

func SendSlackAlert(msg string, webhookURL string) error {
	payload := map[string]string{"text": msg}
	body, _ := json.Marshal(payload)

	resp, err := alertHTTPClient.Post(webhookURL, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("error sending Slack alert: %w", scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack webhook HTTP status: %d", resp.StatusCode)
	}
	return nil
}

// SlackBlock mirrors the subset of Slack's Block Kit this project uses. See
// https://api.slack.com/block-kit for the full schema.
type SlackBlock struct {
	Type     string      `json:"type"`
	Text     *SlackText  `json:"text,omitempty"`
	Elements []SlackText `json:"elements,omitempty"`
}

type SlackText struct {
	Type string `json:"type"` // "mrkdwn" or "plain_text"
	Text string `json:"text"`
}

// SendSlackBlocks posts a Block Kit message to a Slack incoming webhook,
// used by the daily report for a channel-appropriate rendering instead of a
// plain text message (see SendSlackAlert for the plain-text incident-alert
// path, unchanged). Unlike SendSlackAlert, this returns a non-nil error on a
// non-2xx response rather than only logging it.
func SendSlackBlocks(blocks []SlackBlock, webhookURL string) error {
	payload := map[string]any{"blocks": blocks}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal slack blocks: %w", err)
	}

	resp, err := alertHTTPClient.Post(webhookURL, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("error sending Slack blocks: %w", scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack webhook HTTP status: %d", resp.StatusCode)
	}
	return nil
}

func SendAllValidatorAlerts(chainID string, missed int, today, level, addr, moniker string, start_height, end_height int64, db *gorm.DB) error {
	type Webhook struct {
		UserID  string
		URL     string
		Type    string
		ID      int
		ChainID *string
	}
	var webhooks []Webhook
	if err := db.Model(&database.WebhookValidator{}).
		Where("chain_id = ? OR chain_id IS NULL", chainID).
		Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks: %w", err)
	}

	var alertLevel AlertLevel
	var emoji string
	switch level {
	case "CRITICAL":
		alertLevel = AlertCritical
		emoji = "🚨"
	case "WARNING":
		alertLevel = AlertWarning
		emoji = "⚠️"
	}

	data := AlertData{
		ChainID: chainID,
		Level:   alertLevel,
		Emoji:   emoji,
		Title:   level,
		Date:    today,
		Fields: []AlertField{
			{Name: "addr", Value: addr},
			{Name: "moniker", Value: moniker},
			{Name: "missed blocks", Value: fmt.Sprintf("%d (%d -> %d)", missed, start_height, end_height)},
		},
	}

	for _, wh := range webhooks {
		whData := data
		mentions, err := mentionsForAlert(db, level, wh.Type, wh.UserID, moniker, wh.ID)
		if err != nil {
			return fmt.Errorf("failed to fetch mentions: %w", err)
		}
		whData.Mentions = mentions

		switch wh.Type {
		case "discord":
			content, embed := RenderAlertDiscordEmbed(whData)
			if err := SendDiscordAlertEmbed(content, DiscordAllowedMentionsFor(whData.Mentions), embed, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		case "slack":
			blocks := RenderAlertSlackBlocks(whData)
			if err := SendSlackBlocks(blocks, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		default:
			continue
		}
	}

	text := RenderAlertTelegramHTML(data)
	if err := telegram.MsgTelegramAlert(text, addr, chainID, Config.TokenTelegramValidator, "validator", db); err != nil {
		log.Printf("❌ MsgTelegramAlert: %v", err)
	}

	return nil
}

func SendUserReportAlert(userID, chainID, msg string, db *gorm.DB) error {
	type Webhook struct {
		URL  string
		Type string
	}

	var webhooks []Webhook
	if err := db.Model(&database.WebhookValidator{}).
		Select("url", "type").
		Where("user_id = ? AND chain_id = ?", userID, chainID).
		Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks for user %s: %w", userID, err)
	}

	// One failing webhook must not cost the user's other webhooks the
	// report: every send is tried and the failures are returned together.
	var errs []error
	for _, wh := range webhooks {
		switch wh.Type {
		case "discord":
			if err := SendDiscordAlert(msg, wh.URL); err != nil {
				errs = append(errs, fmt.Errorf("failed to send Discord alert to %s: %w", RedactWebhookURL(wh.URL), err))
			}
		case "slack":
			if err := SendSlackAlert(msg, wh.URL); err != nil {
				errs = append(errs, fmt.Errorf("failed to send Slack alert to %s: %w", RedactWebhookURL(wh.URL), err))
			}
		default:
			log.Printf("⚠️ Unknown webhook type for user %s: %s", userID, wh.Type)
		}
	}

	return errors.Join(errs...)
}
func SendResolveValidator(chainID, addr, moniker string, resumeHeight int64, db *gorm.DB) error {
	type Webhook struct {
		UserID  string
		URL     string
		Type    string
		ID      int
		ChainID *string
	}

	var webhooks []Webhook
	if err := db.Model(&database.WebhookValidator{}).
		Where("chain_id = ? OR chain_id IS NULL", chainID).
		Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks: %w", err)
	}

	data := AlertData{
		ChainID: chainID,
		Level:   AlertResolved,
		Emoji:   "✅",
		Title:   "RESOLVED",
		Fields: []AlertField{
			{Name: "validator", Value: fmt.Sprintf("%s (%s)", moniker, addr)},
			{Name: "resolved at block", Value: fmt.Sprintf("%d", resumeHeight)},
		},
	}

	for _, wh := range webhooks {
		switch wh.Type {
		case "discord":
			content, embed := RenderAlertDiscordEmbed(data)
			if err := SendDiscordAlertEmbed(content, DiscordAllowedMentionsFor(data.Mentions), embed, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		case "slack":
			blocks := RenderAlertSlackBlocks(data)
			if err := SendSlackBlocks(blocks, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		}
	}
	text := RenderAlertTelegramHTML(data)
	if err := telegram.MsgTelegramAlert(text, addr, chainID, Config.TokenTelegramValidator, "validator", db); err != nil {
		log.Printf("❌ MsgTelegramAlert: %v", err)
	}

	return nil
}

// SendLatencyValidator fans a latency notice out to the chain's webhooks and
// to the Telegram subscribers of that validator. Unlike missed-block alerts it
// never carries contact mentions: a lagging validator misses no block.
func SendLatencyValidator(chainID, addr string, data AlertData, db *gorm.DB) error {
	type Webhook struct {
		UserID  string
		URL     string
		Type    string
		ID      int
		ChainID *string
	}

	var webhooks []Webhook
	if err := db.Model(&database.WebhookValidator{}).
		Where("chain_id = ? OR chain_id IS NULL", chainID).
		Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks: %w", err)
	}

	for _, wh := range webhooks {
		switch wh.Type {
		case "discord":
			content, embed := RenderAlertDiscordEmbed(data)
			if err := SendDiscordAlertEmbed(content, DiscordAllowedMentionsFor(data.Mentions), embed, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		case "slack":
			blocks := RenderAlertSlackBlocks(data)
			if err := SendSlackBlocks(blocks, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		}
	}

	text := RenderAlertTelegramHTML(data)
	if err := telegram.MsgTelegramAlert(text, addr, chainID, Config.TokenTelegramValidator, "validator", db); err != nil {
		log.Printf("❌ MsgTelegramAlert: %v", err)
	}
	return nil
}

// SendInfoValidator sends a chain-wide alert to every validator webhook of
// chainID (or of all chains) and to the validator Telegram chats following
// chainID. It tags nobody; see SendChainAlertWithMentions.
func SendInfoValidator(chainID string, data AlertData, db *gorm.DB) error {
	return sendChainAlert(chainID, data, false, db)
}

// SendChainAlertWithMentions is SendInfoValidator for the alerts that say the
// chain itself stops (a scheduled GovDAO halt, a stalled chain): each Discord
// or Slack webhook also tags its owner's contacts for the validators that run
// on chainID (chainMentionsForAlert), the way SendAllValidatorAlerts tags the
// contacts of one validator. Telegram carries no mentions.
func SendChainAlertWithMentions(chainID string, data AlertData, db *gorm.DB) error {
	return sendChainAlert(chainID, data, true, db)
}

func sendChainAlert(chainID string, data AlertData, withMentions bool, db *gorm.DB) error {
	type Webhook struct {
		UserID  string
		URL     string
		Type    string
		ID      int
		ChainID *string
	}

	var webhooks []Webhook
	if err := db.Model(&database.WebhookValidator{}).
		Where("chain_id = ? OR chain_id IS NULL", chainID).
		Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks: %w", err)
	}
	for _, wh := range webhooks {
		whData := data
		if withMentions {
			mentions, err := chainMentionsForAlert(db, string(data.Level), wh.Type, wh.UserID, wh.ID, chainID)
			if err != nil {
				// One webhook's lookup failure must not cost every other
				// subscriber the alert: send this one untagged.
				log.Printf("❌ Failed to fetch mentions for webhook %d: %v", wh.ID, err)
				mentions = nil
			}
			whData.Mentions = mentions
		}
		switch wh.Type {
		case "discord":
			content, embed := RenderAlertDiscordEmbed(whData)
			if err := SendDiscordAlertEmbed(content, DiscordAllowedMentionsFor(whData.Mentions), embed, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		case "slack":
			blocks := RenderAlertSlackBlocks(whData)
			if err := SendSlackBlocks(blocks, wh.URL); err != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, err)
				continue
			}
		}
	}
	text := RenderAlertTelegramHTML(data)
	if err := telegram.MsgTelegramChain(text, chainID, Config.TokenTelegramValidator, "validator", db); err != nil {
		log.Printf("❌ MsgTelegramChain: %v", err)
	}
	return nil
}

func MultiSendReportGovdao(chainID string, id int, title, urlgnoweb, urltx string, db *gorm.DB) error {

	type Webhook struct {
		UserID        string
		URL           string
		Type          string
		LastCheckedID int
	}
	var webhooks []Webhook
	if err := db.Model(&database.WebhookGovDAO{}).Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks: %w", err)
	}
	for _, wh := range webhooks {
		if err := SendReportGovdao(chainID, id, title, urlgnoweb, urltx, wh.Type, wh.URL); err != nil {
			log.Printf("❌ SendReportGovdao: %v", err)
		}
	}
	// build msg for telegram and send to all chatids
	msg := telegram.FormatTelegramMsg(chainID, id, title, urlgnoweb, urltx)
	err := telegram.MsgTelegramGovdao(msg, chainID, Config.TokenTelegramGovdao, Config.DefaultChain, EnabledChains, db)
	if err != nil {
		log.Printf("error send govdao telegram  %s", err)
	}

	return nil

}

// SendReportGovdao posts proposal id of chainID to one GovDAO webhook and
// returns the send error, if any, with the webhook URL redacted.
func SendReportGovdao(chainID string, id int, title, urlgnoweb, urltx, typew string, urlwebhook string) error {

	switch typew {
	case "discord":

		msg := fmt.Sprintf("--- \n"+
			"🗳️ ** [%s] New Proposal N° %d: %s ** -  \n"+
			"🔗source: %s \n"+
			"🗒️Tx: %s \n"+
			"🖐️ Interact & Vote: %s \n"+
			" ** Make sure you're using the appropriate network on Memba **",
			chainID, id, title, urlgnoweb, urltx, telegram.MembaProposalURL(id))
		log.Println(msg)
		sendErr := SendDiscordAlert(msg, urlwebhook)
		if sendErr != nil {
			return fmt.Errorf("send to %s (%s): %w", RedactWebhookURL(urlwebhook), typew, sendErr)
		}

	case "slack":
		msg := fmt.Sprintf("--- \n"+
			"🗳️ * [%s] New Proposal N° %d: %s * -  \n"+
			"🔗source: %s \n"+
			"🗒️Tx: %s \n"+
			"🖐️ Interact & Vote: %s \n"+
			"* Make sure you're using the appropriate network on Memba *",
			chainID, id, title, urlgnoweb, urltx, telegram.MembaProposalURL(id))

		sendErr := SendSlackAlert(msg, urlwebhook)
		if sendErr != nil {
			return fmt.Errorf("send to %s (%s): %w", RedactWebhookURL(urlwebhook), typew, sendErr)
		}

	}

	return nil

}

// SendInfoGovdao sends msg about chainID to the GovDAO webhooks following that
// chain: those set to chainID, and those with no chain (every chain).
func SendInfoGovdao(chainID string, msg string, db *gorm.DB) error {
	msg = fmt.Sprintf("[%s] %s", chainID, msg)
	type Webhook struct {
		UserID        string
		URL           string
		Type          string
		LastCheckedID int
	}

	var webhooks []Webhook
	if err := db.Model(&database.WebhookGovDAO{}).
		Where("chain_id = ? OR chain_id IS NULL", chainID).
		Find(&webhooks).Error; err != nil {
		return fmt.Errorf("failed to fetch webhooks: %w", err)
	}
	for _, wh := range webhooks {
		switch wh.Type {
		case "discord":
			sendErr := SendDiscordAlert(msg, wh.URL)
			if sendErr != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, sendErr)
				continue
			}

		case "slack":
			sendErr := SendSlackAlert(msg, wh.URL)
			if sendErr != nil {
				log.Printf("❌ Failed to send alert to %s (%s): %v", RedactWebhookURL(wh.URL), wh.Type, sendErr)
				continue
			}

		}
		// database.InsertAlertlog(db, wh.addr, "moniker", level, wh.URL, 0, 0, true, msg, time.Now())

	}
	return nil
}
