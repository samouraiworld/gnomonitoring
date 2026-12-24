# 🛠️ Monitoring Gnoland Validators

This repository provides lightweight tools to monitor the [Gno.land](https://gno.land) blockchain and its validators.

🧩 Architecture Overview:

![Architecture Overview](assets/gnomonitoring_infra.png)

Two services are available:

- **GovDAO** – Detect news proposal and  status (ACCEPTED / REFUSED / IN PROGRESS).

- **Validator Alerting** – Monitors the entire validator set, calculates participation rates  and sends Discord/Slack/Telegram alerts when needed. Also exposes Prometheus metrics.
  Also alerts when a GovDAO vote schedules, moves or cancels a chain halt (upgrade), reminds 1h and 5 min before it, and confirms when the chain resumes.

---

## 📑 Summary

- [🛠️ Setup](#️-setup)
  - [Requirements](#requirements)
- [🧪 Local devnet (end-to-end testing)](#-local-devnet-end-to-end-testing)
- [🌍 Multi-Chain Support](#-multi-chain-support)
  - [Overview](#overview)
  - [Configuration](#configuration)
  - [API Endpoints with Chain Parameter](#api-endpoints-with-chain-parameter)
  - [Webhook Management with Chain Scoping](#webhook-management-with-chain-scoping)
  - [Telegram Bot Multi-Chain Support](#telegram-bot-multi-chain-support)
  - [Prometheus Metrics with Chain Labels](#prometheus-metrics-with-chain-labels)
  - [Known Limitations](#known-limitations)
  - [🔗 Webhook Management (Discord / Slack)](#-webhook-management-discord--slack)
  - [📢 ALERTING](#-alerting)
  - [📝 Expose Metrics from API REST](#-expose-metrics-from-api-rest)
    - [Participate Rate](#participate-rate)
    - [Missing Block Metrics](#missing-block-metrics)
    - [Tx Contrib Metrics](#tx-contrib-metrics)
    - [Lastest incidents](#lastest-incidents)
    - [Uptime Metrics](#uptime-metrics)
    - [Operation time Metrics](#operation-time-metrics)
    - [First Seen Metrics](#first-seen-metrics)
    - [Block Height](#block-height)
    - [Info](#info)
    - [Addr Moniker](#addr-moniker)
    - [Validator Health Report](#validator-health-report)
  - [👤 User Management (protected)](#-user-management-protected)
  - [🔔 Alert Contacts (protected)](#-alert-contacts-protected)
  - [🕘 Daily Report Schedule (protected)](#-daily-report-schedule-protected)
  - [📈 Prometheus Metrics](#-prometheus-metrics)
  - [✉️ Telegram Bot](#️-telegram-bot)

---

## 🛠️ Setup

### Requirements

- [Docker](https://www.docker.com/)
- [Docker Compose](https://docs.docker.com/compose/)

1.Copy the configuration template and edit it:

``` bash
cd backend 
cp config.yaml.template config.yaml 
nano config.yaml
```

2.Customize parameters as needed. For example:

```yaml

backend_port: "8989"
allow_origin: "http://localhost:3000"
rpc_endpoint: "https://rpc.test9.testnets.gno.land"
metrics_port: 8888
gnoweb: "https://test9.testnets.gno.land"
graphql: "indexer.test9.testnets.gno.land/graphql/query"
auth_provider: "clerk" # "clerk" or "keycloak" — see docs/authentication.md
clerk_secret_key: "sk_test...." #change me
dev_mode: false # Set to true for local development without auth
token_telegram_validator: ""
token_telegram_govdao: ""
```

3.Start the backend:

```bash
docker compose -f docker-compose-prod.yml up -d
```

---

## 🧪 Local devnet (end-to-end testing)

The local end-to-end stack ([`compose_dev_chain.yml`](compose_dev_chain.yml))
runs gnomonitoring's backend and Postgres against the Samourai devnet from
[gno-validator-tools](https://github.com/samouraiworld/gno-validator-tools)
(`devnet/`, a Docker-based 3-validator Gno.land chain). It exercises every
gnomonitoring feature (participation tracking, WARNING/CRITICAL/RESOLVED
alerts, chain-stagnation and RPC-error alerts, the GovDAO watcher, halt
notices, Prometheus metrics) end-to-end before merging. This repository keeps
no devnet of its own: it finds that one through `DEVNET_DIR`, by default
`../gno-validator-tools/devnet`.

```bash
git clone https://github.com/samouraiworld/gno-validator-tools ../gno-validator-tools
GNO_REPO_PATH=/path/to/gno make -C ../gno-validator-tools/devnet full-reinit   # once: images, keys, genesis
make -C ../gno-validator-tools/devnet down
cp .env.example .env    # if not done yet (POSTGRES_PASSWORD)
cp backend/config_dev_chain.yaml.template backend/config_dev_chain.yaml
make dev-up             # devnet + backend + Postgres, always from block 0
make scenario-halt      # gnomonitoring's own scenarios: make help
make -C ../gno-validator-tools/devnet scenario1   # devnet scenarios: make -C ... help
```

Every `make dev-up` resets the chain to block 0 and purges the `dev` chain
rows from the database (webhooks, alert contacts and Telegram subscriptions
are kept). Stop the local production stack first (`docker compose -f
docker-compose-prod.yml down`): both use the same Postgres container.

Scenarios need different gno versions (GovDAO `v3/init` before v1.8.0, chain
halt from v1.8.0), with a host `gnokey` built from the same version. See
[docs/dev-chain.md](docs/dev-chain.md) for the full guide: setup, a custom
`DEVNET_DIR`, plain `docker compose` commands, scenarios and versions.

---

## 🌍 Multi-Chain Support

Gnomonitoring now supports monitoring multiple Gno.land blockchains simultaneously from a single deployment. Each chain runs independently while sharing the same database and REST API.

### Overview

Instead of deploying separate instances per chain, you can configure multiple chains in one `config.yaml`. Each chain:

- Has its own RPC endpoint, GraphQL indexer, and Gnoweb UI
- Maintains independent validator monitoring loops
- Stores data isolated by chain ID in PostgreSQL
- Sends alerts and reports scoped to its validators
- Works seamlessly with webhooks, Telegram bots, and Prometheus metrics

### Configuration

Edit `config.yaml` to define your chains:

```yaml
backend_port: "8989"
metrics_port: 8888
dev_mode: true
clerk_secret_key: "" # must be empty with dev_mode
token_telegram_validator: ""
token_telegram_govdao: ""

# Default chain used when no ?chain= query parameter is supplied
default_chain: "test12"

# Multi-chain configuration
chains:
  test12:
    rpc_endpoint: "https://rpc.test12.testnets.gno.land"
    graphql: "https://indexer.test12.testnets.gno.land/graphql/query"
    gnoweb: "https://test12.testnets.gno.land"
    enabled: true

  gnoland1:
    rpc_endpoint: "https://rpc.betanet.testnets.gno.land"
    graphql: "https://indexer.betanet.testnets.gno.land/graphql/query"
    gnoweb: "https://betanet.testnets.gno.land"
    enabled: true

  test11:
    rpc_endpoint: "https://rpc.test11.testnets.gno.land"
    graphql: "https://indexer.test11.testnets.gno.land/graphql/query"
    gnoweb: "https://test11.testnets.gno.land"
    enabled: false  # Disable by setting to false
```

**Key points:**

- Each chain gets a unique identifier (e.g., `test12`, `gnoland1`)
- Set `enabled: true` to monitor a chain
- Set `enabled: false` to disable a chain without removing it
- `default_chain` is used when clients don't specify a chain parameter
- All disabled chains are ignored during startup

### API Endpoints with Chain Parameter

Most API endpoints accept an optional `?chain=<chain_id>` query parameter to scope results to a specific chain. If omitted, the default chain is used.

**Examples:**

```bash
# Get participation rate for default chain (test12)
curl 'http://localhost:8989/Participation?period=current_month'

# Get participation rate for specific chain
curl 'http://localhost:8989/Participation?chain=gnoland1&period=current_month'

# Get uptime for test12 chain
curl 'http://localhost:8989/uptime?chain=test12'

# Get block height for gnoland1 chain
curl 'http://localhost:8989/block_height?chain=gnoland1'

# Get missing blocks for test11 chain
curl 'http://localhost:8989/missing_block?chain=test11'
```

### Webhook Management with Chain Scoping

Webhooks can be created for a specific chain or globally to receive alerts from all chains.

**Create a webhook for a specific chain:**

```bash
curl -L -X POST 'http://localhost:8989/webhooks/validator?chain=gnoland1' \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer <Clerk_Token>' \
  -d '{
    "URL": "https://discord.com/api/webhooks/...",
    "Type": "discord",
    "Description": "GnoLand1 Alerts"
  }'
```

**Create a global webhook (all chains):**

```bash
curl -L -X POST 'http://localhost:8989/webhooks/validator' \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer <Clerk_Token>' \
  -d '{
    "URL": "https://discord.com/api/webhooks/...",
    "Type": "discord",
    "Description": "All Chains Alerts"
  }'
```

**Alert messages include chain labels:**

When an alert is sent, it includes the chain identifier:

```text
[test12] WARNING: Validator gnocore-val-01 missed 5 blocks (#12345-#12349)
[gnoland1] CRITICAL: Validator onbloc-val-02 missed 30 blocks (#67890-#67919)
```

**Delivery and failing webhooks:**

Each alert, notice or report is sent to its webhooks in parallel, at most 16
sends at once for the whole process; a webhook still waiting 60 seconds after
its fan-out started is skipped (logged, counted in
`gnoland_webhook_sends_unsent_total`), not retried. A webhook whose answer
proves it is gone 3 times in a row is disabled and alerts skip it
(`gnoland_webhooks_auto_disabled_total`): Discord 404 with error code 10015
("Unknown Webhook") or 401 with code 50027 ("Invalid Webhook Token"); Slack
403, 404 or 410 with `no_service`, `no_team`, `team_disabled`,
`invalid_token`, `channel_not_found` or `channel_is_archived`. Any other
failure (a 401/403/404 without that proof, such as a block of the server's
IP, 5xx, 429, timeouts, DNS failures, redirects, which are not followed)
never disables a webhook: it hits every webhook at once. `GET /webhooks/validator` and `GET /webhooks/govdao`
show each webhook's `consecutive_failures`, `last_failure_at`, `last_status`
(HTTP status of the last failed send, `null` when it got no answer) and
`disabled_at` (`null` while enabled); any `PUT` of the webhook re-enables it.

### Telegram Bot Multi-Chain Support

The Telegram validator bot includes commands to switch between chains on a per-chat basis.

**New commands:**

- `/chain` - Display current active chain and list all enabled chains

```text
Current chain: test12

Available chains:
- test12
- gnoland1
- test11

Use /setchain <chain> to switch chains.
```

- `/setchain <chain_id>` - Switch the active chain for this chat

```text
/setchain gnoland1
→ Active chain set to gnoland1

/setchain
→ Using default chain: test12
```

**Updated commands (all work per-chain context):**

- `/status` - Get validator participation rate on active chain
- `/uptime` - Get validator uptime on active chain
- `/tx_contrib` - Get validator transaction contribution on active chain
- `/missing` - List validators with missed blocks on active chain
- `/subscribe on <address>` - Subscribe to validator alerts on active chain
- `/subscribe off <address>` - Unsubscribe from validator alerts on active chain
- `/subscribe list` - Show your subscriptions on active chain
- `/validator <moniker or address>` - Show one validator's score, tier, sign rate, proposer reliability, voting power, precommit lag and last alert on active chain

**Hourly reports per chain:**

When you activate `/report`, you receive daily reports for your currently active chain. Switch chains with `/setchain` and activate reports on each chain independently.

### Prometheus Metrics with Chain Labels

All Prometheus metrics include a `chain` label to distinguish data by chain:

```text
gnoland_missed_blocks{chain="test12",moniker="gnocore-val-01",validator_address="g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t"} 5
gnoland_missed_blocks{chain="gnoland1",moniker="onbloc-val-02",validator_address="g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2"} 12

gnoland_validator_participation_rate{chain="test12",moniker="gnocore-val-01",validator_address="g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t"} 99.98
gnoland_validator_participation_rate{chain="gnoland1",moniker="onbloc-val-02",validator_address="g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2"} 98.5
```

Use Prometheus relabeling or Grafana to group metrics by chain:

```yaml
metric_relabel_configs:
  - source_labels: [chain]
    regex: (.+)
    action: keep
```

### Known Limitations

1. **GovDAO Bot Single-Chain**: The GovDAO bot monitors proposals only on the `default_chain`. To monitor proposals on multiple chains, deploy separate instances.

2. **Prometheus Memory**: Each (chain × validator × metric) creates a new time series. With 5 chains and 100 validators, expect ~1500 metric series. Monitor Prometheus memory usage; archive old data if needed.

3. **Storage Scaling**: Data is stored in PostgreSQL. Raw per-block participation is bounded by `raw_retention_days` (default 7) and rolled up into daily aggregates, so the dataset stays bounded as chains progress. For very large multi-chain deployments, monitor table/index growth and tune retention accordingly.

---

#### 🔗 Webhook Management (Discord / Slack)

**✚ Add webhook URL:**

```bash
curl -L -X POST '127.0.0.7:8989/webhooks/[govdao | validator]' \
-H 'Content-Type: application/json' \
-H 'Authorization: Bearer Clerk_Token ' \
-d '{
     "URL": "https://discord.com/api/webhooks/.....",
    "Type": "discord",
    "Description":"Samourai"
  }'
```

**☰ List webhook URL:**

```bash
curl -L -X GET '127.0.0.7:8989/webhooks/[govdao | validator]' \
-H 'Content-Type: application/json' \
-H 'Authorization: Bearer Clerk_Token' 

```

**❌ Delete webhook URL:**

```bash
curl -L -X DELETE '127.0.0.7:8989/webhooks/[govdao | validator]?id=2' \
-H 'Content-Type: application/json' \
-H 'Authorization: Bearer Clerk_Token' 

```

**🔄 Update webhook URL:**

```bash
curl -L -X PUT '127.0.0.7:8989/webhooks/[govdao | validator]' \
-H 'Content-Type: application/json' \
-H 'Authorization: Bearer Clerk_Token' 
-d '{
    "ID": 3,
   
    "URL": "https://discord.com/api/...",
    "Type": "discord",
    "Description": "Samourai"
}
```

---

#### 📢 ALERTING

**Sends alerts (Discord/Slack) when:**

- Rpc is down
- The blockchain is stuck on the same block for more than 2 minutes.

![Alert example](assets/stagnation.png)

- A new validator joins the network.

![News Validators](assets/newsvalidators.png)

- A validator's missed block :
  - WARNING if a validator missed 5 blocks.
  - CRITICAL if  a validator missed more of 30 blocks
- Send Resolve Alert.
- A validator signing late for the quorum (LATENCY):
  - fires when its median precommit lag over `latency_alert_window_minutes`
    (default 60) is at once >= `latency_alert_min_lag_ms` (default 50) **and**
    >= `latency_alert_peer_factor` (default 3) times the median of its peers.
    Needs `latency_alert_min_samples` (default 300) signed blocks in the window
    and at least 2 comparable peers; resolved (LATENCY_RESOLVED) at 60% of both
    thresholds.
  - such a validator misses **no** block: the alert points at
    `flush_throttle_timeout`, `peer_gossip_sleep_duration`, `timeout_commit`
    or NTP drift, carries no contact mention and does not affect the health
    score. Disable with `latency_alert_enabled=false` (no restart).
- The chain is close to losing its 2/3 quorum (BFT margin):
  - checked every `bft_alert_check_minutes` (default 5) over the last
    `bft_alert_window_blocks` (default 100). Only voting power counts. A
    validator is online when it signed at least 50% of its rows in the window
    and did not miss its last `critical_threshold` blocks in a row; a
    validator that just joined counts in the total, offline until seen signing.
  - CRITICAL when the online voting power is less than
    `bft_alert_critical_margin_pct` (default 3) points of total voting power
    above 2/3, or when one more validator going offline would halt the chain
    because of the validators already offline; WARNING under
    `bft_alert_warning_margin_pct` (default 10) or with at most
    `bft_alert_warning_losses` (default 1) validator left to lose, down from
    the all-online count. A valset that is fragile even when complete (one
    validator above 1/3, or a 10/10/11 set) does not alert on that alone.
  - an escalation is sent at once; a de-escalation or a same-level resend
    waits for `alert_warning_resend_hours` / `alert_critical_resend_hours`;
    a new alert right after a resolve needs two bad checks in a row.
  - not evaluated before the first voting-power snapshot, with under 80% of
    the window's blocks collected, or when the latest block is older than two
    check intervals (at least 10 minutes): a halted chain is reported by the
    stagnation alert.
  - resolved (BFT_RESOLVED) after two healthy checks in a row on an advancing
    chain; carries no contact mention and does not affect the health score.
    Disable with `bft_alert_enabled=false` (no restart).

![Alert example](assets/alert.png)

- Send Daily Report:

![Discord alert daily](assets/discord_view.png)

---

#### 📝 Expose Metrics from API REST

##### Rate limiting

The public (unauthenticated) routes — `/block_height`, `/latest_incidents`,
`/Participation`, `/uptime`, `/operation_time`, `/first_seen`, `/tx_contrib`,
`/missing_block`, `/info`, `/addr_moniker`, `/api/reports/validators` and
`/api/chain/<chainID>/health` — are rate-limited per client IP with a token
bucket. Authenticated routes, the admin API, CORS preflight (`OPTIONS`)
requests and the Prometheus `/metrics` port are not limited.

A client over its budget gets `429 Too Many Requests` with a `Retry-After`
header (seconds). CORS headers are still set on the 429 so browsers expose it.

```yaml
rate_limit_per_second: 10     # sustained requests per second per IP (default 10)
rate_limit_burst: 40          # bucket size (default 40)
trusted_proxy_header: ""      # e.g. "X-Real-IP" behind a reverse proxy
```

These keys are read at startup; restart the backend after changing them.

Behind a reverse proxy, every request reaches the API from the proxy's
address, so all clients would share one budget. Have the proxy set the real
client IP and name that header in `trusted_proxy_header`. With nginx:

```nginx
proxy_set_header X-Real-IP $remote_addr;
```

For `X-Forwarded-For`, the last value (the one appended by the proxy) is used.
Only set `trusted_proxy_header` when the API port is reachable through the
proxy alone (`docker-compose-prod.yml` binds it to `127.0.0.1`); otherwise a
client can forge the header and bypass the limit.

The disponible period for metrics:

- current_week
- current_month
- current_year
- all_time

##### Participate Rate

The participation rate represents the percentage of blocks in which a validator successfully participated during a given time period.

```bash
curl -X GET '127.0.0.1:8989/Participation?period=all_time'
```

Response:

```json
[{"addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","moniker":"gnocore-val-01","participationRate":100},
  {"addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","moniker":"onbloc-val-02","participationRate":100}]
```

##### Missing Block Metrics

The Missing Block metric measures the total number of blocks that a validator failed to participate in during a given period

```bash
curl -X GET '127.0.0.1:8989/missing_block?period=all_time''
```

Response:

```json
[{"moniker":"gnocore-val-01","addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","missingBlock":1},
{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","missingBlock":1},
{"moniker":"onbloc-val-01","addr":"g1kntcjkfplj0z44phajajwqkx5q4ry5yaft5q2h","missingBlock":1}...
```

##### Tx Contrib Metrics

The Tx Contribution metric measures how much a validator has contributed to the total number of transactions processed across all validators during a specific period.

```bash
curl -X GET '127.0.0.1:8989/tx_contrib?period=all_time'
```

Response:

```json
[{"moniker":"gnocore-val-01","addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","txContrib":14.4},
{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","txContrib":22.9},...
```

##### Lastest incidents

The Latest Incidents metric returns rows of the chain's alert log within a specific time period. The log holds every alert the monitor sent, not only validator incidents:

- `WARNING` and `CRITICAL` rows for a validator's missed blocks;
- `LATENCY` and `LATENCY_RESOLVED` rows for a validator's precommit lag;
- `RESOLVED` rows, sent when the validator, the chain or the RPC connection recovers;
- chain-wide rows whose `addr` is `all` (chain stagnation) or `rpc` (RPC outage);
- chain-wide `BFT_WARNING`, `BFT_CRITICAL` and `BFT_RESOLVED` rows whose `addr` is `bft` (BFT margin).

Rows are sorted by `endHeight` (descending), then by `sentAt` (newest first), and the limit applies to that order: an older row at a higher `endHeight` comes before a newer row at a lower one. RPC rows have `endHeight` 0, so they come last. `current_week` starts on Monday 00:00 UTC; `current_month` and `current_year` also start at 00:00 UTC. Each period includes its start and excludes its end.

```bash
curl -X GET '127.0.0.1:8989/latest_incidents?period=all_time'
```

Without other parameters this returns the chain's 10 alert log rows with the highest `endHeight`.

Response:

```json
[{"moniker":"all","addr":"all","level":"CRITICAL","startHeight":78840,"endHeight":78840,"msg":"🚨 CRITICAL : Blockchain stuck at height 78840 since 18 Oct 25 16:29 UTC (121h33m45s ago)","sentAt":"2025-10-23T15:03:10.282235678-03:00"},
{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","level":"CRITICAL","startHeight":78811,"endHeight":78840,"msg":"","sentAt":"2025-10-20T14:40:45.452216011-03:00"},
{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","level":"WARNING","startHeight":78834,"endHeight":78838,"msg":"","sentAt":"2025-10-22T13:28:53.018836743-03:00"},
```

For one validator's own history (its `WARNING`, `CRITICAL`, `RESOLVED`, `LATENCY` and `LATENCY_RESOLVED` rows), add `addr`, and optionally `limit` (1–100):

```bash
curl -X GET '127.0.0.1:8989/latest_incidents?period=all_time&addr=g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2&limit=50'
```

Response:

```json
[{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","level":"CRITICAL","startHeight":78811,"endHeight":78840,"msg":"","sentAt":"2025-10-20T14:40:45.452216011-03:00"},
{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","level":"WARNING","startHeight":78834,"endHeight":78838,"msg":"","sentAt":"2025-10-22T13:28:53.018836743-03:00"}]
```

The chain-wide pseudo-addresses `all` (chain stagnation) and `rpc` (RPC outage)
are rejected with `400`: they appear in the unfiltered list only.

##### Uptime Metrics

Validator Uptime represents the percentage of the last 500 blocks in which a validator was active and participated successfully.

```bash
curl -X GET 'localhost:8989/uptime'
```

Response:

```json
[{"moniker":"onbloc-val-02","addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","uptime":94},
{"moniker":"gnocore-val-01","addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","uptime":100}]
```

##### Operation time Metrics

Operation Time is how long a validator has been operating without missing a
block: the time from its latest missed block (`lastDownDate`) to its latest
recorded block (`lastUpDate`), in days with one decimal. It is `0` while the
validator is down (its latest block is a miss) and never negative. A validator
that never missed a block is measured from its first recorded block, with an
empty `lastDownDate`. Days not aggregated yet use exact block timestamps;
aggregated days only keep counts, so they use day bounds: a day is seen from
its start until its end, and a day with a missed block counts as down until
its end (the dates then show that bound). Each bound is off by less than a
day. Validators not seen within a day of the chain's latest block (up to about
two days when their last day is aggregated) have left the valset and are not
listed. Dates are RFC 3339 in UTC.

```bash
curl -X GET ‘localhost:8989/operation_time’
```

Response:

```json
[{"moniker":"gnocore-val-01",
"addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t",
"lastDownDate":"2025-10-14T08:00:00Z",
"lastUpDate":"2025-10-18T16:29:24Z","operationTime":4.4}....
```

##### First Seen Metrics

Returns the first block date at which each validator was observed participating.

```bash
curl -X GET ‘localhost:8989/first_seen’
```

Response:

```json
[{"addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","moniker":"gnocore-val-01","firstSeen":"2025-09-01 12:00:00+00:00"},
{"addr":"g1j306jcl4qyhgjw78shl3ajp88vmvdcf7m7ntm2","moniker":"onbloc-val-02","firstSeen":"2025-09-02 08:30:00+00:00"}]
```

##### Block Height

Returns the last block height stored in the database.

```bash
curl -X GET ‘localhost:8989/block_height’
```

Response:

```json
{"last_stored": 123456}
```

##### Info

Returns the configured Gnoweb and RPC endpoint URLs.

```bash
curl -X GET ‘localhost:8989/info’
```

Response:

```json
{"gnoweb":"https://test9.testnets.gno.land","rpc":"https://rpc.test9.testnets.gno.land"}
```

##### Addr Moniker

Returns the moniker for a given validator address.

```bash
curl -X GET ‘localhost:8989/addr_moniker?addr=g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t’
```

Response:

```json
{"addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","moniker":"gnocore-val-01"}
```

##### Validator Health Report

Precommit-lag p50/p90, sample freshness and the chain-level live BFT margin
are available separately through `GET /api/reports/consensus`. See the
[validator observability API contract](docs/api-validator-observability.md)
for units, windows, missing data and caching. The health response below stays unchanged.

Per-validator health score (0–100), tier, and alert metrics over four rolling periods. Always available, no authentication required, same as the other public dashboard endpoints above.

```
GET /api/reports/validators?chain=<chainID>[&addr=<validatorAddr>]
```

- `chain` (required) — must be one of the enabled chains in `config.yaml`. An unknown chain returns HTTP 400.
- `addr` (optional) — filter to a single validator address. Omit to get every validator currently in the valset.

```bash
# Every validator currently in the valset for a chain
curl -X GET 'localhost:8989/api/reports/validators?chain=test12'

# A single validator
curl -X GET 'localhost:8989/api/reports/validators?chain=test12&addr=g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t'
```

Response — a JSON array, one object per validator:

```json
[{"addr":"g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t","moniker":"gnocore-val-01","days_since_last_alert":3,
  "periods":{"current_month":{"score":91,"tier":"Excellent","sign_rate":100,"proposer_reliability":88.0,
  "voting_power":1000,"critical_count":1,"warning_count":0,"incident_count":1,"incident_rate_per_week":0.47,"downtime_blocks":30,"missed_blocks":0}, "...": "..."}}]
```

Top-level fields:

- `addr` / `moniker` — validator address and display name.
- `days_since_last_alert` — global (not per-period): full days since the validator's most recent WARNING/CRITICAL alert, `null` if it has never alerted.
- `periods` — an object with all four keys always present: `last_24h`, `current_week`, `current_month`, `current_year`.

Each period object carries:

- `score` (0–100) / `tier` (`Excellent` ≥85, `Good` ≥60, `Watch` ≥30, `Critical` <30)
- `sign_rate` — % of expected blocks actually signed this period (the base of the score)
- `proposer_reliability` — % of expected block proposals actually made; `null` when the validator's expected proposal count is too low to be a meaningful signal (dropped from the score in that case)
- `voting_power` — latest snapshot, refreshed every ~5 minutes
- `critical_count` / `warning_count` — raw alert counts for the period (includes resends of the same ongoing incident)
- `incident_count` — number of *distinct* incidents (consecutive alerts not separated by a RESOLVED collapse into one — an outage that escalates from WARNING to CRITICAL is still one incident). Unlike the raw counts above, this isn't inflated by resends, so it's the better signal for a validator that flaps on and off repeatedly versus one with a single long outage.
- `incident_rate_per_week` — `incident_count` normalized by elapsed days in the period (floor 1 day) and expressed as an incidents/week-equivalent rate. This, not the raw count, is what actually drives the frequency penalty — the same `incident_count` is penalized less when it's spread over `current_month`/`current_year` than when it's concentrated in `last_24h`.
- `downtime_blocks` — blocks lost to CRITICAL outages
- `missed_blocks` — blocks not signed this period (display-only, already reflected in `sign_rate`)

**Valset membership:** a validator that has left the valset (no current voting power) is excluded from the report entirely, across every period, even when targeted directly via `addr` — it doesn't linger with a decaying score. Membership is re-checked every ~5 minutes; a validator that just left may still appear for up to that window. On a chain that hasn't captured a single voting-power snapshot yet (e.g. right after being enabled), the filter is skipped entirely and every validator is shown — "no VP data yet" is never treated the same as "everyone left."

**How the score is calculated** (0–100):

1. **Availability base** — `100 × signed_blocks / total_blocks` for the period.
2. **Proposer reliability** — how often the validator proposed a block versus its expected share by voting power; dropped when too few proposals are expected to be a meaningful signal.
3. **Presence** — a weighted blend of the two above (default weights: 0.8 signing / 0.2 proposing).
4. **Incident penalties** — points deducted per CRITICAL alert, per WARNING alert, per incident/week-equivalent rate (see `incident_rate_per_week` above), and per block of CRITICAL downtime, each capped. Defaults: −6/critical (cap 60), −2/warning (cap 20), −3/7 (≈−0.43) per incident/week-equivalent (cap 30), −1 per 500 downtime blocks (cap 20).
5. **Voting-power severity** — the total penalty is scaled up for higher-stake validators (up to ×1.5 for the top-VP validator by default), since their downtime matters more to consensus.

Final score: `clamp(presence − total_penalty, 0, 100)`, mapped to a tier as above. All weights, caps, and the presence blend ratio are tunable via `admin_config` keys (`report_score_*`) without a redeploy.

**Incident frequency (`incident_count` / `incident_rate_per_week`) and what it changes:** `critical_count`/`warning_count` count every alert row, including resends of the same ongoing outage — a validator down for days can rack up several CRITICAL rows for one continuous failure. `incident_count` collapses those into distinct incidents instead (an escalation from WARNING to CRITICAL with no recovery in between is still one incident), so a validator that flaps in and out repeatedly is penalized more than one with a single long outage of comparable total downtime, even though the raw counts and `downtime_blocks` look similar between the two.

The penalty itself is driven by `incident_rate_per_week`, not the raw `incident_count`: the count is divided by elapsed days in the period (floored at 1 day) and expressed as an incidents/week-equivalent rate, so the *same* `incident_count` is penalized less the more it's diluted across a longer period. `last_24h` always has exactly 1 elapsed day, so its rate equals `incident_count × 7` — deliberately calibrated (default `report_score_freq_weight = 3/7 ≈ 0.43`) so that `last_24h` scoring is unchanged from the pre-rate-normalization behavior, while `current_month`/`current_year` taper the same incident count down in proportion to how spread out it is. Scored as `−report_score_freq_weight` per incident/week-equivalent (default ≈0.43), capped at `report_score_freq_cap` (default 30).

**Does the score improve over time?** Depends on the period:

- `last_24h` is a true rolling window — an incident from 25 hours ago automatically falls out of it. This is the only period that self-heals continuously, and the fastest signal of recent health.
- `current_week` / `current_month` / `current_year` are calendar windows (Monday–Monday, 1st–1st, Jan 1–Jan 1), not rolling ones. `sign_rate` is cumulative from the period's start to now, so consistent good behavior *dilutes* a past bad stretch as more blocks accumulate — and the same is now true of the incident penalty: `incident_count` itself never decreases within the period, but `incident_rate_per_week` does, since its denominator (elapsed days) keeps growing even with no new incidents. `critical_count`/`warning_count` penalties don't benefit from this dilution — they're flat counts, only reset at the next calendar boundary.
- `current_year` is the slowest to recover: an incident in January still weighs on the number for the rest of the year, until the next January 1 reset. Use `last_24h`/`current_week` to judge recent behavior and `current_year` for long-term track record — they're deliberately different signals, not the same number at different resolutions.

##### Realm usage

Calls, gas, fees, storage growth and failures per realm, for chains with realm
usage turned on. Public and rate-limited, counts only; caller addresses are
admin-only. See the [realm usage API](docs/api-realm-usage.md) for parameters,
periods, retention and answers.

```text
GET /api/realms/top?chain=<chainID>&period=24h|7d|30d&sort=calls|gas|fees|callers|storage|failures&limit=20
GET /api/realms/realm?chain=<chainID>&path=<pkg_path>&period=7d
GET /api/realms/packages?chain=<chainID>&since=<height>
GET /api/realms/summary?chain=<chainID>&period=7d
GET /admin/realms/callers?chain=<chainID>&path=<pkg_path>&period=7d   (admin)
```

---

#### 👤 User Management (protected)

All endpoints below require a valid `Authorization: Bearer <token>` header — a
Clerk session token or a Keycloak access token, depending on `auth_provider`
(see [docs/authentication.md](docs/authentication.md)) — or `X-Debug-UserID` in
dev mode.

**Create user:**

```bash
curl -X POST ‘localhost:8989/users’ \
  -H ‘Authorization: Bearer <token>’ \
  -H ‘Content-Type: application/json’ \
  -d ‘{"name":"Alice","email":"alice@example.com"}’
```

**Get user:**

```bash
curl -X GET ‘localhost:8989/users?user_id=<user_id>’ \
  -H ‘Authorization: Bearer <token>’
```

**Update user:**

```bash
curl -X PUT ‘localhost:8989/users’ \
  -H ‘Authorization: Bearer <token>’ \
  -H ‘Content-Type: application/json’ \
  -d ‘{"name":"Alice Updated","email":"alice2@example.com"}’
```

**Delete user:**

```bash
curl -X DELETE ‘localhost:8989/users’ \
  -H ‘Authorization: Bearer <token>’
```

---

#### 🔔 Alert Contacts (protected)

Manage contacts that are mentioned in WARNING and CRITICAL validator alerts
for a given validator moniker, through the linked webhook only.

`mention_tag` accepts:

- a Discord user ID: `123456789012345678`
- a Discord role ID, prefixed with `&`: `&123456789012345678`
- the mention as Discord shows it when escaped in chat (type `\@name` or
  `\@RoleName`): `<@123456789012345678>` / `<@&123456789012345678>` — stored
  as the canonical form above
- an empty string (the alert still fires, it just doesn't ping)

Role mentions are Discord-only and are dropped on Slack webhooks.

**List contacts:**

```bash
curl -X GET ‘localhost:8989/alert-contacts’ \
  -H ‘Authorization: Bearer <token>’
```

**Add contact:**

```bash
curl -X POST ‘localhost:8989/alert-contacts’ \
  -H ‘Authorization: Bearer <token>’ \
  -H ‘Content-Type: application/json’ \
  -d ‘{"moniker":"gnocore-val-01","namecontact":"Bob","mention_tag":"123456789","id_webhook":1}’
```

**Update contact:**

```bash
curl -X PUT ‘localhost:8989/alert-contacts’ \
  -H ‘Authorization: Bearer <token>’ \
  -H ‘Content-Type: application/json’ \
  -d ‘{"id":1,"moniker":"gnocore-val-01","namecontact":"Bob","mention_tag":"987654321","id_webhook":1}’
```

**Delete contact:**

```bash
curl -X DELETE ‘localhost:8989/alert-contacts?id=1’ \
  -H ‘Authorization: Bearer <token>’
```

---

#### 🕘 Daily Report Schedule (protected)

Configure the hour at which the daily report is sent.

**Get current schedule:**

```bash
curl -X GET ‘localhost:8989/usersH’ \
  -H ‘Authorization: Bearer <token>’
```

Response:

```json
{"user_id":"...","daily_report_hour":9,"daily_report_minute":0,"timezone":"Europe/Paris"}
```

**Update schedule:**

```bash
curl -X PUT ‘localhost:8989/usersH’ \
  -H ‘Authorization: Bearer <token>’ \
  -H ‘Content-Type: application/json’ \
  -d ‘{"hour":8,"minute":30,"timezone":"America/New_York"}’
```

---

### 📈 Prometheus Metrics

Metrics are exposed at <http://localhost:8888/metrics>. All metrics include chain labels to support multi-chain deployments.

**Validator Metrics** (per-validator, updated every 5 minutes):

- `gnoland_validator_uptime` — Participation rate (%) over last 500 blocks
- `gnoland_validator_operation_time` — Days since the validator's last missed block, up to its latest block (`0` while down; since first seen if it never missed one)
- `gnoland_validator_tx_contribution` — Transaction contribution (%) in current month
- `gnoland_validator_missing_blocks_month` — Blocks missed in current month
- `gnoland_validator_first_seen_unix` — Unix timestamp of first participation
- `gnoland_validator_precommit_lag_ms{window,quantile}` — Precommit signing lag (ms) relative to the earliest precommit of the same commit; `window` = 1h/24h/7d, `quantile` = 0.5/0.9. Based on validator-local clocks: compare trends, not absolute values
- `gnoland_validator_late_for_quorum_ratio{window}` — Fraction of signed blocks whose precommit came after the +2/3 quorum was reached. These precommits are in the canonical commit, so this is latency, not missed blocks (tools reading a node's seen commit report them as missed)

**Chain Metrics** (chain-level aggregates):

- `gnoland_chain_active_validators` — Number of active validators (last 100 blocks)
- `gnoland_chain_avg_participation_rate` — Average participation rate (%) across chain
- `gnoland_chain_current_height` — Current blockchain height
- `gnoland_chain_bft_margin_percent` — Online voting power above the 2/3 quorum, in % of total voting power (0 or below: no quorum); absent before the first voting-power snapshot

**Alert Metrics** (active and cumulative alerts):

- `gnoland_active_alerts` — Currently unresolved alerts by severity (CRITICAL/WARNING)
- `gnoland_alerts_total` — Cumulative alert count by severity

**Label examples:**

```prometheus
gnoland_validator_uptime{chain="test12",validator_address="g1ek7ftha29qv4ahtv7jzpc0d57lqy7ynzklht7t",moniker="gnocore-val-01"} 99.5
gnoland_chain_active_validators{chain="test12"} 125
gnoland_active_alerts{chain="test12",level="CRITICAL"} 2
```

**PromQL query examples:**

```promql
# Uptime for all validators on test12 chain
gnoland_validator_uptime{chain="test12"}

# Validators with uptime below 95%
gnoland_validator_uptime{chain="test12"} < 95

# Total active alerts across all chains
sum(gnoland_active_alerts)

# Average participation rate by chain
avg by (chain) (gnoland_chain_avg_participation_rate)
```

**Performance notes:**

Metrics are computed every 5 minutes with a 2-minute timeout per chain to prevent slowdowns on heavily-loaded networks. Validator metrics use a 30-day rolling window (not full history) to maintain query performance.

---

### ✉️ Telegram Bot

#### 🌐 Govdao bot

**/status — list recent GovDAO proposals**
  ⮑ Params: `limit` (optional, default: 10)

```bash
/status limit=5
```

#### /executedproposals — show the last executed proposals

⮑ Params: `limit` (optional, default: 10)

```/executedproposals limit=5```

#### /lastproposal — show the most recent proposal

##### 🌐 Gnovalidator bot

⏱️ **Available periods**

- ```current_week```
- ```current_month```
- ```current_year```
- ```all_time```

📡 **Commands**

🚦 **Particpate rate command**
Shows the participation rate of validators for a given period.
Examples:

```/status [period=...] [limit=N]```

- ```/status``` (defaults: period=current_month, limit=10)
- ```/status period=current_month limit=5```

🕒 **Up time command**
Displays uptime statistics of validator.
Examples:

```/uptime [limit=N]```

- ```/uptime``` (default: limit=10)
- ```/uptime limit=3```

💪 **Tx contribution command**
Shows each validator’s contribution to transaction inclusion.
Examples:
```/tx_contrib [period=...] [limit=N]```

- ```/tx_contrib``` (defaults: period=current_month, limit=10)
- ```/tx_contrib period=current_year limit=20```

🚧 **Subscribe missing block command**
Displays how many blocks each validator missed for a given period.
Examples:

```/missing [period=...] [limit=N]```

- ```/missing``` (defaults: period=current_month, limit=10)
- ```/missing period=all_time limit=50```

📬 **Subscribe command**
 Show your active subscriptions and available validators

- ```/subscribe list```

 Enable alerts for one or more validators

- ```/subscribe on [addr] [more...]```

 Disable alerts for one or more validators

- ```/subscribe off [addr] [more...]```\n

 Enable alerts for all validators

- ```/subscribe on all```

 Disable alerts for all validators

- ```/subscribe off all```
