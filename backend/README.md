# Gno Monitoring Backend

Comprehensive monitoring service for Gno blockchain validators with Discord/Slack alerts, governance monitoring, and Prometheus metrics.

## Quick Start (In local)

1. **Configure**
```bash
cp config.yaml.template config.yaml
nano config.yaml
```

Set `dev_mode: true` in `config.yaml` to bypass authentication entirely
(startup refuses it when `keycloak_issuer` or `clerk_secret_key` is set). Otherwise pick an identity provider with `auth_provider` (`clerk` or
`keycloak`) — see [docs/authentication.md](../docs/authentication.md).

2. **Run with Docker**
```bash
docker compose up -d
```

3. **Access Services**
- **API**: http://localhost:8989
- **Metrics**: http://localhost:8888/metrics

4. **Test API in local without authentication (GovDAO):**
```bash
# Create webhook (uses default "local-dev-user")
curl -X POST http://localhost:8989/webhooks/govdao \
  -H "Content-Type: application/json" \
  -d '{
    "url": "https://discord.com/api/webhooks/YOUR_WEBHOOK",
    "type": "discord",
    "description": "Test webhook"
  }'

# Or specify custom user ID
curl -X POST http://localhost:8989/webhooks/govdao \
  -H "X-Debug-UserID: alice" \
  -H "Content-Type: application/json" \
  -d '{
    "url": "https://discord.com/api/webhooks/YOUR_WEBHOOK",
    "type": "discord",
    "description": "Alice\'s webhook"
  }'

# List the available webhooks
curl http://localhost:8989/webhooks/govdao

# Delete a webhook
curl -X DELETE "http://localhost:8989/webhooks/govdao?id=1"
```

Also available for validators with the endpoint `/webhooks/validator`.

## API Reference

### 🔐 Authentication

**Production Mode**: Most endpoints require authentication by the configured
`auth_provider` (Clerk or Keycloak — see
[docs/authentication.md](../docs/authentication.md)). Include the session/access
token in the `Authorization` header:
```bash
curl -H "Authorization: Bearer YOUR_SESSION_TOKEN" \
     http://localhost:8989/endpoint
```

**Development Mode**: When `dev_mode: true` is set in config, authentication is bypassed:
```bash
# Use default dev user
curl http://localhost:8989/webhooks/govdao

# Or specify custom user ID
curl -H "X-Debug-UserID: my-test-user" \
     http://localhost:8989/webhooks/govdao
```

### 📊 Public Dashboard Endpoints

These endpoints don't require authentication:

#### Get Block Height
```bash
GET /block_height
```
```bash
curl http://localhost:8989/block_height
```

#### Get Latest Incidents
```bash
GET /latest_incidents?period=[current_week|current_month|current_year|all_time][&addr=<validator address>][&limit=<1-100>]
```
Returns rows of the chain's alert log: validator `WARNING`/`CRITICAL` alerts, `LATENCY`/`LATENCY_RESOLVED` alerts, `RESOLVED` rows, and chain-wide rows with `addr` `all` (chain stagnation) or `rpc` (RPC outage). Rows are sorted by `endHeight` descending, then `sentAt` descending; RPC rows have `endHeight` 0 and come last. Period bounds are UTC (the week starts on Monday 00:00 UTC), start included, end excluded. Without `addr` and `limit`, returns the chain's first 10 rows in that order. `addr` returns only that validator's rows; `limit` returns up to 100 rows. An `addr` containing anything other than lowercase letters and digits, or longer than 64 characters, is rejected with `400`; so are the chain-wide pseudo-addresses `all` and `rpc`, and an out-of-range `limit`. Either parameter present but empty is rejected too. An unknown address returns an empty list.
```bash
curl "http://localhost:8989/latest_incidents?period=current_month"
curl "http://localhost:8989/latest_incidents?period=all_time&addr=g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2&limit=50"
```

#### Get Validator Participation
```bash
GET /Participation?period=[current_week|current_month|current_year]
```
```bash
curl "http://localhost:8989/Participation?period=current_week"
```

#### Get Validator Health Report

Per-validator health score, tier, and alert metrics over four rolling periods (`last_24h`, `current_week`, `current_month`, `current_year`).

```bash
GET /api/reports/validators?chain=<chainID>[&addr=<validatorAddr>]
```
```bash
# All validators currently in the valset for a chain
curl "http://localhost:8989/api/reports/validators?chain=test12"

# A single validator
curl "http://localhost:8989/api/reports/validators?chain=test12&addr=g1..."
```

`chain` must be one of the enabled chains (see `config.yaml`); an unknown chain returns HTTP 400. Validators that have left the valset (no current voting power) are excluded from the report entirely, even when targeted directly via `addr`.

**How the score is calculated** (0–100):

1. **Availability base** — `100 × signed_blocks / total_blocks` for the period.
2. **Proposer reliability** — how often the validator proposed a block versus its expected share by voting power; dropped for validators with too few expected proposals to be meaningful.
3. **Presence** — a weighted blend of the two above.
4. **Incident penalties** — points deducted per CRITICAL alert, per WARNING alert, per *distinct* incident (flapping — consecutive alerts not separated by a resolution collapse into one), and per block of CRITICAL downtime, each capped.
5. **Voting-power severity** — the total penalty is scaled up for higher-stake validators, since their downtime matters more to consensus.

The final score is `clamp(presence − total_penalty, 0, 100)`, mapped to a tier: Excellent (≥85), Good (≥60), Watch (≥30), Critical (<30).

### 🎣 Webhook Management

#### GovDAO Webhooks (Governance Alerts)

**List GovDAO Webhooks**
```bash
GET /webhooks/govdao
```
```bash
curl -H "Authorization: Bearer TOKEN" \
     http://localhost:8989/webhooks/govdao
```

**Create GovDAO Webhook**
```bash
POST /webhooks/govdao
```
```bash
curl -X POST http://localhost:8989/webhooks/govdao \
  -H "Authorization: Bearer TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "url": "https://discord.com/api/webhooks/YOUR_WEBHOOK",
    "type": "discord",
    "description": "Governance alerts"
  }'
```

**Update GovDAO Webhook**
```bash
PUT /webhooks/govdao
```
```bash
curl -X PUT http://localhost:8989/webhooks/govdao \
  -H "Authorization: Bearer TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "id": 1,
    "url": "https://hooks.slack.com/YOUR_WEBHOOK",
    "type": "slack",
    "description": "Updated governance alerts"
  }'
```

**Delete GovDAO Webhook**
```bash
DELETE /webhooks/govdao?id=ID
```
```bash
curl -X DELETE "http://localhost:8989/webhooks/govdao?id=1" \
     -H "Authorization: Bearer TOKEN"
```

#### Validator Webhooks (Validator Alerts)

**List Validator Webhooks**
```bash
GET /webhooks/validator
```
```bash
curl -H "Authorization: Bearer TOKEN" \
     http://localhost:8989/webhooks/validator
```

**Create Validator Webhook**
```bash
POST /webhooks/validator
```
```bash
curl -X POST http://localhost:8989/webhooks/validator \
  -H "Authorization: Bearer TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "url": "https://discord.com/api/webhooks/YOUR_WEBHOOK",
    "type": "discord",
    "description": "Validator monitoring alerts"
  }'
```

**Update Validator Webhook**
```bash
PUT /webhooks/validator
```

**Delete Validator Webhook**
```bash
DELETE /webhooks/validator?id=ID
```
```bash
curl -X DELETE "http://localhost:8989/webhooks/validator?id=1" \
     -H "Authorization: Bearer TOKEN"
```

### 👥 User Management

**Create User**
```bash
POST /users
```
```bash
curl -X POST http://localhost:8989/users \
  -H "Authorization: Bearer TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "email": "user@example.com",
    "name": "John Doe"
  }'
```

**Get User**
```bash
GET /users
```
```bash
curl -H "Authorization: Bearer TOKEN" \
     http://localhost:8989/users
```

**Update User**
```bash
PUT /users
```

**Delete User**
```bash
DELETE /users
```

### 📧 Alert Contacts

**Create Alert Contact**
```bash
POST /alert-contacts
```
```bash
curl -X POST http://localhost:8989/alert-contacts \
  -H "Authorization: Bearer TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "moniker": "gnocore-val-01",
    "namecontact": "On-call",
    "mention_tag": "&123456789012345678",
    "id_webhook": 1
  }'
```

A contact is mentioned on WARNING and CRITICAL alerts for its validator
`moniker`, through the linked webhook only. It is also mentioned, through the
same webhook, on the WARNING and CRITICAL alerts that say a chain stops (GovDAO
halt notices and "Blockchain stuck"), but only for a chain where its validator
is currently in the valset; a person listed for several such validators is
tagged once. Cancelled and resumed halt notices tag nobody, and Telegram never
carries mentions. `mention_tag` is a Discord user ID
(`123…`), a role ID prefixed with `&` (`&123…`), a pasted `<@id>` / `<@&id>`
(normalized on write), or empty (no ping). Role mentions are Discord-only.

**List Alert Contacts**
```bash
GET /alert-contacts
```

**Update Alert Contact**
```bash
PUT /alert-contacts
```

**Delete Alert Contact**
```bash
DELETE /alert-contacts?id=ID
```

### ⏰ Report Schedule

**Get Report Schedule**
```bash
GET /usersH
```

**Update Report Schedule**
```bash
PUT /usersH
```
```bash
curl -X PUT http://localhost:8989/usersH \
  -H "Authorization: Bearer TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "hour": 10,
    "minute": 30
  }'
```

## Configuration

Edit `config.yaml`:

```yaml
interval_seconde: 1200                    # Monitoring interval
backend_port: "8989"                      # API port
allow_origin: "http://localhost:3000"    # CORS origin
rpc_endpoint: "https://rpc.test9.testnets.gno.land"
windows_size: 100                         # Block window for calculations
daily_report_hour: 10                     # Daily report hour (24h format)
daily_report_minute: 30                   # Daily report minute
metrics_port: 8888                        # Prometheus metrics port
gnoweb: "https://test9.testnets.gno.land"
graphql: "indexer.test9.testnets.gno.land/graphql/query"
auth_provider: "clerk"                    # "clerk" or "keycloak"
clerk_secret_key: "sk_test_..."           # Clerk authentication key
keycloak_issuer: ""                       # required when auth_provider: keycloak; /admin/* needs it in both modes
keycloak_audience: "gnomonitoring-api"   # required whenever keycloak_issuer is set (realm audience mapper first)
dev_mode: false                           # Set to true for local development (refused with keycloak_issuer or clerk_secret_key)
```

### Development vs Production Mode

**For Local Development:**
```yaml
dev_mode: true                            # Enable development mode
clerk_secret_key: ""                      # Must be empty in dev mode
```

**For Production (Clerk):**
```yaml
dev_mode: false                           # Disable development mode (default)
auth_provider: "clerk"
clerk_secret_key: "sk_live_your_key"      # Required
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"  # /admin/* is Keycloak-only in every mode
keycloak_audience: "gnomonitoring-api"   # required with keycloak_issuer
```

**For Production (Keycloak):**
```yaml
dev_mode: false
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"   # required with keycloak_issuer
keycloak_clerk_fallback: true             # keep accepting memba/gnolove Clerk tokens
clerk_secret_key: "sk_live_your_key"      # still required while the fallback is on
user_identity: "clerk_user_id"            # default; user routes keyed as today
```

**For Production (Keycloak, wallet identity, after the cutover):**
```yaml
dev_mode: false
auth_provider: "keycloak"
keycloak_issuer: "https://auth.samourai.app/realms/gno-world"
keycloak_audience: "gnomonitoring-api"   # user clients need this audience mapper too
keycloak_allowed_clients: ["gnomonitoring-panel"]  # /admin/* only
keycloak_clerk_fallback: false            # required with gno_address
user_identity: "gno_address"              # user routes need a wallet proof (idp adena + gno_address)
keycloak_user_clients: ["memba-web"]      # clients accepted on the user routes
```

See [docs/authentication.md](../docs/authentication.md) for the admin-role model
and the cutover/rollback procedure.

## Prometheus Metrics

Available at `http://localhost:8888/metrics`:

- `gnoland_validator_participation_rate{validator_address, moniker}` - Validator participation percentage
- `gnoland_missed_blocks{validator_address, moniker}` - Total missed blocks today
- `gnoland_consecutive_missed_blocks{validator_address, moniker}` - Current consecutive missed blocks

## Alert Types

- **CRITICAL**: 30+ missed blocks
- **WARNING**: 5+ missed blocks  
- **RESOLVED**: Validator back online
- **INFO**: General notifications (new validators, network issues)
