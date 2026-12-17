package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const checkConfigChains = `
chains:
  test12:
    rpc_endpoint: "https://rpc.test12.testnets.gno.land"
    graphql: "https://indexer.test12.testnets.gno.land/graphql/query"
    gnoweb: "https://test12.testnets.gno.land"
    enabled: true
`

// TestCheckConfigProcess is not a test on its own: TestCheckConfig runs the
// test binary again with CHECK_CONFIG_DIR set, and this function then runs
// main with -check-config in that directory, as the server binary would.
func TestCheckConfigProcess(t *testing.T) {
	dir := os.Getenv("CHECK_CONFIG_DIR")
	if dir == "" {
		t.Skip("helper process for TestCheckConfig")
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	os.Args = []string{"server", "-check-config"}
	main()
}

// -check-config exits 0 for a config the server would start with and 1 for
// one it would refuse, without opening the database: neither config below has
// a reachable one.
func TestCheckConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		body     string
		wantExit int
		wantOut  string
	}{
		"valid production shape": {`
backend_port: "8989"
allow_origin: "https://memba.club,https://monitoring.example.org"
clerk_secret_key: "sk_live_dummy"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
database:
  host: "127.0.0.1"
  port: 1
` + checkConfigChains, 0, "config.yaml is valid"},
		"wildcard origin outside dev_mode": {`
backend_port: "8989"
allow_origin: "*"
` + checkConfigChains, 1, "Config error: allow_origin"},
		"dev_mode next to a Clerk secret": {`
backend_port: "8989"
dev_mode: true
clerk_secret_key: "sk_test...."
` + checkConfigChains, 1, "Config error: dev_mode"},
		"http issuer": {`
backend_port: "8989"
keycloak_issuer: "http://auth.samourai.app/realms/gno-world"
` + checkConfigChains, 1, "Config error: keycloak_issuer"},
		"issuer without audience": {`
backend_port: "8989"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
` + checkConfigChains, 1, "Config error: keycloak_audience is required"},
		"wallet identity after the cutover": {`
backend_port: "8989"
allow_origin: "https://memba.club"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
keycloak_clerk_fallback: false
user_identity: "gno_address"
keycloak_user_clients: ["memba-web"]
database:
  host: "127.0.0.1"
  port: 1
` + checkConfigChains, 0, "config.yaml is valid"},
		"wallet identity with the Clerk fallback on": {`
backend_port: "8989"
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"
user_identity: "gno_address"
` + checkConfigChains, 1, "Config error: user_identity \"gno_address\" requires keycloak_clerk_fallback: false"},
		"panel client in keycloak_user_clients": {`
backend_port: "8989"
keycloak_user_clients: ["memba-web", "gnomonitoring-panel"]
` + checkConfigChains, 1, "Config error: keycloak_user_clients must not contain"},
		"unknown user_identity": {`
backend_port: "8989"
user_identity: "sub"
` + checkConfigChains, 1, "Config error: user_identity must be"},
		"default_chain with no enabled chain": {`
backend_port: "8989"
default_chain: "test12"
chains:
  test12:
    rpc_endpoint: "https://rpc.test12.testnets.gno.land"
    enabled: false
`, 1, "Config error: default_chain"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestCheckConfigProcess$")
			cmd.Env = append(os.Environ(), "CHECK_CONFIG_DIR="+dir)
			out, err := cmd.CombinedOutput()
			exit := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exit = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("run helper: %v", err)
			}
			// The output check also tells a refused config from a helper
			// process that failed on its own (t.Fatal exits 1 too).
			if exit != tc.wantExit || !strings.Contains(string(out), tc.wantOut) {
				t.Fatalf("exit = %d, want %d with %q in the output:\n%s", exit, tc.wantExit, tc.wantOut, out)
			}
		})
	}
}
