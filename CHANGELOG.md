# Changelog

All notable changes to Gnomonitoring are documented here.
Entries are ordered newest-first within each section.

---

## [Unreleased]

### Security

- **Go module updates, pgx v5.14.1** — in the backend, `jackc/pgx/v5` moves
  from v5.9.2 to v5.14.1, which fixes GHSA-w722-7wvf-5whx,
  GHSA-xj8m-whmx-jxhc, GHSA-6h54-xp68-7vc5, GHSA-m6r9-8553-h4xj,
  GHSA-j38q-h3ph-jjpq, GHSA-95fj-3fxw-g62g and GHSA-w9rp-vfrh-q8vv; the
  committed configuration uses none of the affected modes. In the PostgreSQL
  password of `config.yaml`, a backslash now escapes the next character, as in
  libpq: write it twice. `coreos/go-oidc/v3` moves to v3.22.0,
  `go-jose/go-jose/v4` to v4.1.8, `gorm.io/gorm` to v1.31.2,
  `gorm.io/driver/postgres` to v1.6.3 and `golang.org/x/time` to v0.16.0;
  `prometheus/client_golang` moves to v1.25.0 in both Go modules. pgx no
  longer supports PostgreSQL 14; the compose files use PostgreSQL 16. The gno
  version, the `go` line and the toolchain do not change. No gnomonitoring
  code change.
- **OpenTelemetry v1.48.0, minimatch 11.0.27, Dependabot updates** — in the
  backend and block_exporter modules, update the indirect
  `go.opentelemetry.io/otel` modules from v1.47.0 to v1.48.0
  (GHSA-49pp-h3pg-v763, GHSA-fjhj-hvgg-j937, GHSA-g3pw-h497-xqr9); this also
  moves `google.golang.org/grpc` from v1.83.2 to v1.85.0. In `panel/`, update
  the build-only `minimatch` from 11.0.13 to 11.0.27 (GHSA-p9q2-3w37-w9wr). New
  `.github/dependabot.yml`: weekly grouped pull requests for Go, npm, GitHub
  Actions and Docker. No gnomonitoring code change.
- **Part of the wallet create quota reserved for established addresses** —
  with `user_identity: gno_address`, the last 50 of the 200 creates per hour
  are for addresses that own an alert contact or an enabled webhook more than
  7 days old. Any other address gets `429 {"error":"global_quota_reached"}`
  from 150 creates on, so a burst of new wallets no longer uses up the hourly
  quota of established users. Wallets prepared a week ahead still can. New
  index `idx_alert_contacts_user`, created at startup. The
  per-address limit (20) and `clerk_user_id` mode are unchanged.
- **Database error text kept from clients** — the user, webhook, alert
  contact, report hour and public metrics routes answer a fixed
  `Database error` (`500`) instead of the driver's text, which names tables
  and can quote row values such as an email; the log gets the SQLSTATE,
  constraint and table. Other `/admin` routes still return the text to the
  admin. Both `user_identity` modes.
- **Webhook and bot tokens kept out of more places** — `GET /admin/webhooks`
  returns webhook URLs redacted like the send log (the panel no longer offers
  to copy them); a failed Telegram `getMe` call no longer logs the bot token;
  the SQLite to PostgreSQL migration tool logs failed statements and copy
  errors without row values.
- **Fairer webhook delivery** — a fan-out starts its sends in a random order,
  so one cut short at its 60-second deadline does not always skip the newest
  webhooks. A successful send now resets the failure count also when another
  fan-out raised it after this one loaded its webhooks. Results are applied in
  the order they reach the database, which for sends at the same moment may
  not be the order they ended. The panel shows disabled webhooks.
- **Bounded webhook fan-out** — every outbound fan-out (validator alerts,
  RESOLVED, latency and chain notices, GovDAO proposals and notices, user
  reports, daily reports) sends in parallel, at most 16 sends at once for the
  whole process, instead of one after the other; a webhook still waiting 60
  seconds after its fan-out started is skipped and logged, counted in the new
  `gnoland_webhook_sends_unsent_total`, and not retried. A slow or dead webhook
  no longer holds an alert loop for its full HTTP timeout per event. Callers
  still wait for the fan-out, so alert order is unchanged. Both
  `user_identity` modes. The webhook client no longer follows redirects (a
  3xx is a failed send), and a panic in one send fails that webhook only.
- **Failing webhooks disabled** — new columns `consecutive_failures`,
  `last_failure_at`, `last_status` and `disabled_at` on `webhook_validators`
  and `webhook_gov_daos` (added at startup; existing rows start enabled). A
  webhook whose answer proves it is gone 3 times in a row (Discord error code
  10015 "Unknown Webhook" or 50027 "Invalid Webhook Token"; Slack
  `no_service`, `no_team`, `team_disabled`, `invalid_token`,
  `channel_not_found`, `channel_is_archived`) is disabled and skipped by every
  fan-out (`gnoland_webhooks_auto_disabled_total`); a success resets the
  count. Failures without that proof (a bare 401/403/404 such as a block of
  the server's IP, 5xx, 429, timeouts, DNS failures, dial guard refusals)
  never count, so an outage cannot disable every webhook. A result for a URL
  the owner has since changed is ignored. The webhook list
  routes (user and admin) return the four fields; any `PUT` of the webhook
  re-enables it. Both `user_identity` modes: a behaviour change for
  `clerk_user_id` users too.
- **GovDAO proposals sent to their chain only** — a new proposal was posted to
  every GovDAO webhook of every chain; it now goes to the webhooks set to its
  chain and those with no chain, like the other GovDAO notices.
- **Lower wallet caps and a global wallet webhook ceiling** — with
  `user_identity: gno_address`, an address may own 10 webhooks (was 50) and
  30 alert contacts (was 100), and all wallet addresses together 2,000
  webhooks: past that, webhook creates answer
  `409 {"error":"global_cap_reached"}` (logged at most once a minute; new
  gauge `gnoland_wallet_webhooks`). `clerk_user_id` mode is unchanged.
- **Webhook tokens kept out of the logs** — a failed Discord or Slack send
  logs the webhook URL redacted (`.../webhooks/<id>/<redacted>`,
  `.../services/<team>/<bot>/<redacted>`, other URLs as their host only),
  also inside transport errors, which quote the URL. The webhook create and
  update routes log a database error by its SQLSTATE, constraint and table
  only, never its text, whose detail can quote a webhook URL, and the update
  routes answer a fixed `Database error` (`500`). GORM's log of a failed
  statement no longer fills in the bound values (the URL among them): it
  shows the placeholders and the same error summary; those lines now go to
  the standard log (stderr) instead of GORM's stdout writer. Both
  `user_identity` modes.
- **Wallet create quota uses PostgreSQL's clock** — `wallet_create_events`
  times and the one-hour window come from `statement_timestamp()` (taken
  after the quota locks, so times follow lock order), so several backend
  instances share one window. Old events are pruned every 10 minutes in
  batches of 1,000 with `FOR UPDATE SKIP LOCKED` (instances pruning at once
  skip each other's rows), no longer inside the create transaction, which
  shortens the time the global quota lock is held.
- **GovDAO sample budget checked before the proposal lookup** — a create past
  the sample budget costs no database query; a failed lookup still takes no
  token.

- **Create quota on wallet-mode user routes** — with
  `user_identity: gno_address`, every webhook or alert contact created is
  recorded in the new append-only table `wallet_create_events` (created at
  startup; deleting a row does not give its create back). Within one hour all
  wallet addresses together may make 200 creates and one address 20; past that
  the create routes answer `429` `global_quota_reached` or
  `address_quota_reached` (`Retry-After: 600`), or `quota_busy`
  (`Retry-After: 5`) when the quota lock is not obtained within 3 seconds. The
  per-address caps alone did not stop one person with many wallets.
  `clerk_user_id` mode is unchanged.
- **GovDAO sample sends are budgeted, in every mode** — the sample proposal
  posted to a new GovDAO webhook is sent only after the webhook is stored, and
  at most 3 in a row per user (then one per 10 minutes) and 20 in a row for all
  users (then one per 30 seconds). Past the budget the webhook is still
  created and the sample is skipped. Create/delete loops can no longer make
  the server flood Discord or Slack. A failed proposal lookup no longer fails
  the create.
- **No database error text from the create routes' cap checks and inserts** —
  `POST /webhooks/govdao`, `POST /webhooks/validator` and
  `POST /alert-contacts` log a failed count or insert and answer a fixed
  `Database error` (`500`), in both `user_identity` modes.

- **Wallet-proof user routes behind `user_identity` (default unchanged)** —
  new `user_identity` key: `clerk_user_id` (default, today's behaviour) or
  `gno_address`. With `gno_address`, `/webhooks/*`, `/users`,
  `/alert-contacts` and `/usersH` accept only a Keycloak access token from a
  client in the new `keycloak_user_clients` (default `["memba-web"]`) carrying
  `keycloak_audience`, `idp: adena` and a canonical `gno_address`; rows are
  keyed by that address. A valid token without the wallet proof gets
  `403 {"error":"wallet_proof_required"}`; there is no Clerk fallback. Each
  address gets a rate limit (5 req/s, burst 20, after a per-IP limit) and caps
  (50 webhooks, 100 alert contacts). Startup and `-check-config` refuse contradictory settings
  (see `docs/authentication.md`). `/admin/*` is unchanged.
- **`users.email` and `users.nameuser` are nullable** — an explicit startup
  migration drops the `NOT NULL` of both columns, so wallet users, who give no
  email, are stored with `NULL` (`GET /users` returns `null` for them). A
  non-NULL email stays unique. Existing rows are unchanged.

- **`/admin/*` is Keycloak-only in every `auth_provider` mode; CORS sends an
  allow header only on an exact origin match** — in `clerk` mode `/admin/*`
  used to accept a Clerk session with the Clerk `admin` role. It now accepts,
  in both modes, only a Keycloak token issued to `gnomonitoring-panel` itself
  (`azp`; in `keycloak` mode any allowed client used to pass) with the `admin`
  role on that client. Without `keycloak_issuer`, `/admin/*` answers 503;
  `keycloak_issuer` must be https (http only for a loopback host). An
  empty `keycloak_allowed_clients` (`[]`) now means `["gnomonitoring-panel"]`
  instead of every client of the realm, like an absent key, in both modes; a
  list of blank entries stops startup. `dev_mode` refuses to start
  when `keycloak_issuer` or `clerk_secret_key` is set, or `auth_provider` is
  `keycloak`. `POST /admin/config/reload` now runs the same checks and refuses
  to change auth keys (restart instead); before, a reload left
  `keycloak_allowed_clients` unset and could turn `dev_mode` on. With exactly
  one `allow_origin`, that origin was sent back whatever the request `Origin`;
  now `Access-Control-Allow-Origin` is sent only when the request `Origin`
  equals a configured origin (`"*"` only with `dev_mode`), and every response
  carries `Vary: Origin`. A trailing `/` in `allow_origin` is dropped.
  Keycloak tokens must be access tokens (`typ: Bearer`; an ID token of the
  panel used to pass) and carry an `azp` (its `aud` no longer stands in for a
  missing one). New `keycloak_audience`, required whenever `keycloak_issuer`
  is set (startup stops without it): the token's `aud` must include it, so the
  realm needs an audience mapper on the panel client first. New `-check-config` flag validates
  `config.yaml` as startup does, then exits without opening the database.
  Operators: `allow_origin` must list the panel and Memba origins exactly,
  `keycloak_issuer` must be set (https) for the panel. See
  `docs/authentication.md`.

- **Go 1.26.12 and golang.org/x/net v0.64.0** — move every Go pin (backend
  and block_exporter `toolchain`, Dockerfiles, rehearsal images, workflows,
  docs) from 1.26.11 to 1.26.12 for GO-2026-7037, GO-2026-7051 and
  GO-2026-7052 in the standard library (`net/http`, `net/http/httputil`,
  `mime/multipart`). In the backend and block_exporter modules, update
  golang.org/x/net from v0.62.0 to v0.64.0 for the x/net side of
  GO-2026-7051 (`idna`) and GO-2026-7052 (`http2`); x/net v0.64.0 requires
  golang.org/x/crypto v0.60.0, so x/crypto moves from v0.59.0 too. The
  module-level inventory still lists GO-2026-7038, fixed only in go1.27.5:
  on Go 1.26 it affects only the experimental `encoding/json/v2`, which no
  package imports, so the gate does not block on it. No gnomonitoring code
  change.

- **Panel dependency and runtime image fixes** — in `panel/`, update
  `react-router-dom` and `react-router` from 7.18.2 to 7.18.7 (GHSA-2rq8-3rm6-2w8f,
  GHSA-qhgm-jj2j-75wj and four older react-router advisories) and the
  build-only `cross-spawn` from 7.0.6 to 7.1.2 (GHSA-ghv9-86vm-4v8m,
  GHSA-m6qr-m48x-3xhh, GHSA-w3gc-668g-rf8f). In the panel runtime image,
  upgrade `busybox`, `busybox-binsh` and `ssl_client` from 1.37.0-r31 to
  1.37.0-r32 for CVE-2026-140044: no `nginx` alpine3.24 image ships the fix
  yet. The same `apk` line now sets a minimum version of 3.5.10-r0 for
  `libssl3` and `libcrypto3` and raises the `libxml2` floor to 2.13.9-r5:
  both already came in through upgrades, and the floors make them explicit.
  The security gate is unchanged.

- **Go 1.26.11 and Go dependency fixes** — move every Go pin (backend and
  block_exporter `toolchain`, Dockerfiles, rehearsal images, workflows) from
  1.26.10 to 1.26.11 for GO-2026-6859 in `net/http`. In the backend and
  block_exporter modules, update the OpenTelemetry modules from v1.45.0 to
  v1.47.0 (GO-2026-6974, GO-2026-6975) and golang.org/x/crypto from v0.58.0
  to v0.59.0 (GO-2026-5932). Pin github.com/gorilla/websocket to the
  unreleased fix commit `v1.5.4-0.20240701034025-d67f41855da4`
  (GO-2026-6278, weak mask-key randomness): no tagged release fixes it, and
  gno requires v1.5.3, so v1.5.2 is not reachable. Move back to a tagged
  release once gorilla publishes one. `go mod tidy` also moves the modules
  these versions require (x/sys, x/text, x/sync, x/mod, testify, protobuf,
  genproto, grpc-gateway), adds otel/log, go.yaml.in/yaml/v3 and kr/text,
  and drops go-spew, go-difflib and (backend only) gopkg.in/yaml.v3 from the
  indirect requirements. No gnomonitoring code change; the websocket commit
  also rewrites the library's dial and proxy code, which the backend reaches
  through `websocket.DefaultDialer` in the GovDAO listener.

- **Panel runtime packages pinned to minimum versions** — libexpat 2.10.0-r0
  left the Alpine 3.24 repository, which broke the panel image build:
  Alpine keeps only the latest revision of each package, so exact `=` pins
  fail once a new revision ships. The runtime `apk add` now uses `>=` floors
  for brotli-libs, curl, libcurl, libexpat (2.11.0-r0), and adds libxml2
  2.13.9-r3 (CVE-2026-86144) and libxslt 1.1.43-r4 (CVE-2026-125350,
  CVE-2026-87636, CVE-2026-9947), HIGH findings in the runtime-image
  security gate. The Trivy image scan still blocks any HIGH or CRITICAL
  finding. Base-image digests stay unchanged.

- **golang.org/x/net updated to v0.62.0** — replace v0.60.0 in the backend and
  block_exporter modules. This fixes CVE-2026-78661 (GO-2026-6860), a HIGH
  denial of service in `golang.org/x/net/html` reported by the backend
  runtime-image security gate, and CVE-2026-97045 (GO-2026-6866). The bump
  also moves the modules x/net v0.62.0 requires: x/crypto v0.58.0, x/sys
  v0.49.0, x/text v0.43.0 and, through x/text, x/sync v0.24.0. No code change.

- **Panel runtime libexpat updated to 2.10.0-r0** — replace the 2.9.0-r0
  library inherited from the pinned nginx image. This fixes CVE-2026-117610
  and CVE-2026-118370, both HIGH findings in the runtime-image security gate.
  The nginx and Node base-image digests, application dependencies and scanner
  policy stay unchanged.

### Changed

- **`block_exporter` removed** — the standalone exporter is no longer used. Its
  directory, its Dependabot entries and its vulnerability check in the security
  workflow are gone; the backend already exports `gnoland_missed_blocks` (per
  validator, counted per day) and `gnoland_consecutive_missed_blocks`. The code
  stays in the git history.
- **go-jose v4.1.9, TypeScript held below 6.1** — `go-jose/go-jose/v4` moves
  from v4.1.8 to v4.1.9 in the backend. Dependabot no longer proposes
  TypeScript 6.1 or later: `typescript-eslint` does not support it yet.
- **GitHub Actions updated** — `actions/setup-node` to v7.2.0,
  `docker/metadata-action` to v6.2.0, `docker/build-push-action` to v7.4.0,
  `docker/login-action` to v4.8.0 and, in the manual production deploy,
  `appleboy/ssh-action` from v1.0.3 to v1.2.5, now pinned by commit SHA. That
  version runs on the runner instead of in a container and downloads the
  `drone-ssh` 1.8.2 binary from its GitHub release, without a checksum: the
  commit SHA does not cover that binary. The deploy script and its inputs do
  not change.
- **Panel builds with Node 26 and ESLint 10** — the panel image and the
  `node-version` of the security workflow move from Node 22.23.4 to 26.15.1
  (LTS since 2026-10-28), with `@types/node` 26, and the runtime image from
  nginx 1.31.8 to 1.31.11. `eslint` and `@eslint/js` move to 10. The other npm
  packages take their minor and patch updates (React 19.3.1, Vite 8.4.6).
  `eslint-plugin-react-hooks` 7.1.1 is stricter: `npm run lint`, which CI does
  not run, reports 44 findings instead of 33. TypeScript stays on 5.9:
  `typescript-eslint` does not support 7 yet. No change to the panel source.
- **Backend builds against gno v1.10.0** — `github.com/gnolang/gno` moves from
  v1.8.1 to v1.10.0, the version gnoland-1 runs. The RPC client calls and
  response types the backend uses do not change, so there is no code change.
  `go mod tidy` drops `emicklei/dot`. `block_exporter` keeps its own gno
  version.
- **Backend builds against gno v1.8.1** — the backend's
  `github.com/gnolang/gno` dependency moves from the August 2025 pseudo-version
  `v0.0.0-20250813140035-2b22f0bd37c7` to the `v1.8.1` release, the version
  gnoland-1 runs. The gno RPC client now takes a `context.Context` on every
  call and `Status` takes a `heightGte` argument: the RPC pool (`rpcpool`)
  follows the new `rpcclient.Client` interface, and every caller passes
  `context.Background()` and a nil `heightGte`, so request timeouts and
  results stay as before. `go mod tidy` also moves
  `prometheus/client_golang` to v1.23.0 and adds the modules gno v1.8.1 needs
  (`cosmos/ics23`, `cosmos/gogoproto`, `gtank/merlin`, OTLP trace exporter).
  The OTLP trace exporter modules are raised from the v1.44.0 gno asks for
  to v1.47.0, in line with the other OpenTelemetry modules, for GO-2026-6505.
  The rehearsal mock services' real-client self-test calls the gno client
  through a small reflection helper, so it builds against both the frozen
  rehearsal revision and the current backend. A smoke test decodes `status` and `block` answers captured from
  gnoland-1 through the pool and the gno HTTP client. `block_exporter/` is a
  separate Go module with its own gno pin and is unchanged.

- **Dev chain runs the gno-validator-tools devnet** — the `gnoland-test/`
  devnet (compose file, bootstrap, genesis, entrypoint, templates, reinit) is
  removed. `compose_dev_chain.yml` now mounts the single Samourai devnet of
  gno-validator-tools through `DEVNET_DIR` (default
  `../gno-validator-tools/devnet`). `make dev-up`, `dev-down`, `dev-logs` and
  the gnomonitoring scenarios (`scenario-govdao-dead-chain`, `scenario-halt`)
  move to a root `Makefile`, their scripts and `dev-chain-reset.sh` to
  `scripts/dev-chain/`. The reset now also clears snapshotter state, tmkms
  consensus state and old snapshots, writes `local` to the devnet's
  `.signer-mode`, refuses to run against a live tmkms-signed devnet, and
  refuses any genesis whose chain id is not `dev`. `make dev-up` refuses a
  devnet older than gno-validator-tools `098b645`. A leftover `gnoland-test/`
  directory (generated keys) is gitignored; delete it. Guide:
  `docs/dev-chain.md`.

- **Validator monikers resolve through one shared rule** — every query that
  returns a moniker (alerts, health and daily reports, score report,
  Prometheus labels, REST API, Telegram lists) now uses
  `database.MonikerSQL` instead of its own `LEFT JOIN addr_monikers` +
  `COALESCE`/`MAX` variant. Order: `addr_monikers`, then the moniker of the
  validator's latest `daily_participations` row, then its latest named
  `daily_participation_agregas` day, then its latest named non-latency
  `alert_logs` row, then `''` or the address (each query keeps its previous
  last resort). Empty and `unknown` names never count at any step. The frozen
  fallback is now the most recent name, not the lexically largest one
  `MAX(moniker)` returned (#110). When `addr_monikers` has a name, nothing
  changes. Without one, queries that used to fall back to the address
  (latency alerts, the 1h/24h/7d missed-block and precommit-latency metrics,
  first-seen, Telegram validator lists) now show the frozen name first. The
  `/latest_incidents` query resolves monikers only for the rows it returns.
  No schema change; the frozen moniker columns are still written (#108).

- **Periodic background jobs run on fixed, separate phases to flatten
  Postgres CPU spikes** — the 5-minute jobs used to start at boot and sleep
  after each run, so they fired together and drifted together. They now run on
  wall-clock slots of a shared 5-minute cycle (package `jobclock`): GovDAO
  status watcher at +0s, valset refresh spread over +20s..+60s, Prometheus
  metrics at +60s, latency alert check spread over +180s..+300s (one slot per
  chain). Missed-block alert checks are spread evenly across
  `alert_check_interval_seconds`, one slot per chain. Slots follow chains added
  or removed at runtime. The plan assumes the default 5-minute periods. Each loop logs its period and offset at start, and the
  metrics update logs its duration. The first metrics cycle still runs at boot.
  One metrics update now runs at most 4 database queries at once instead of
  ~13. The hourly aggregator selects days with half-open timestamp ranges
  instead of `date::date` casts, so it uses the `(chain_id, date, addr)` index
  instead of scanning the chain, and its day scan is bounded to the days after
  the aggregation watermark. The original `date::date` predicate is kept
  alongside the index bounds, so the aggregator selects the same days and
  writes the same rows as before, whatever TimeZone the DSN sets. No schema, index or
  configuration change.

- **GovDAO "Interact & Vote" links now point to memba.club** — new-proposal
  notifications on Discord, Slack and Telegram link to
  `https://memba.club/os/dao/govdao/proposals/<id>` instead of the retired
  `memba.samourai.app` path. The URL is built in one place,
  `telegram.MembaProposalURL`.

- **The daily-summary validator report link is a full URL, `report_url`** —
  the admin_config key `report_base_url` (the link was always
  `<report_base_url>/reports/<chain>`) is replaced by `report_url`, used
  verbatim with an optional `{chain}` placeholder, so the link can target a
  page such as `https://memba.club/os/validators`. It is now editable from the
  panel Reports page. `PUT /admin/config/thresholds` rejects a `report_url`
  that is not an absolute http(s) URL or contains spaces or any of
  `` < > " ' ` & | ``, since the value is inserted verbatim into Telegram (HTML),
  Slack and Discord messages. An existing `report_base_url` value is no
  longer read: the link stays off until `report_url` is set.

- **The root `docker-compose.yml` is now `docker-compose-prod.yml`, and the
  local devnet has its own `compose_dev_chain.yml`** — the root compose
  declared the external `gnoland-test_default` devnet network, and
  `backend/docker-compose.yml` attached the backend to it unconditionally, so
  a plain `docker compose up -d` failed whenever the local devnet was not
  running. Production now runs `docker compose -f docker-compose-prod.yml up
  -d` with no devnet dependency (project name pinned to `gnomonitoring`, so the
  `gnomonitoring_pgdata` volume is unchanged), and `backend/docker-compose.yml`
  no longer joins the devnet network. Any deploy script calling a bare
  `docker compose` from a checkout of this repository must pass `-f
  docker-compose-prod.yml`.

  `compose_dev_chain.yml` runs the gnoland-test devnet, the backend and
  Postgres as one project (`cd gnoland-test && make dev-up`). Every start
  resets the chain to block 0 and purges the `dev` chain rows (webhooks,
  alert contacts and Telegram subscriptions are kept) via the one-shot
  `chain-reset` service, which skips the reset if the validators are already
  running. The backend, tx-indexer and gnoweb wait for a `validator`
  healthcheck (RPC answering with at least one block), which removes the
  "restart the backend after every reset" step and the spurious RPC-outage
  alert of a backend started before the chain. Backend config:
  `backend/config_dev_chain.yaml` (gitignored, from the committed template).

### Added

- **Contact tags on chain halt and stuck alerts** — the WARNING and CRITICAL
  GovDAO halt notices (scheduled, moved, version changed, 60- and 5-minute
  reminders, reached) and the "Blockchain stuck" alert now mention, on each
  Discord/Slack validator webhook, the owner's alert contacts linked to that
  webhook whose validator is in the halted chain's current valset
  (`addr_monikers.voting_power > 0`), each tag once. A webhook that follows
  every chain tags only the contacts of validators on the chain that stops.
  Cancelled and resumed notices, Telegram, and the other chain-wide info
  alerts (BFT, latency, ...) stay untagged. No schema change.

- **Realm usage tx-indexer fallback** — when `block_results` fails for a
  height (after the RPC pool's retries), realm usage now reads that height's
  transactions from the chain's tx-indexer (`graphqls` endpoints, tried in
  order): one `getTransactions` query filtered on `block_height`, at most 5
  per second per chain, 10 seconds and 32 MiB per answer. The answer is used
  only when it holds exactly the block's transactions, same order and
  hashes; an indexer behind the chain, down, or missing leaves the height
  `pending`, and the hourly repair retries it through both sources. Gas,
  success, error kind and storage events map to the same rows as the node
  path (tested on saved gnoland-1 blocks). No new node RPC call; a chain
  without a GraphQL endpoint behaves as before. Migration: new column
  `source` (`node` or `indexer`) on `realm_msgs` and `realm_storage_events`,
  `NOT NULL DEFAULT 'node'`, so existing rows read `node`; Postgres adds it
  without rewriting the tables. Not exposed by the API.

- **Realm usage on/off switch in the panel** — the `Realm Usage` page shows
  whether realm usage is collected for the selected chain and turns it on
  or off by writing `realm_usage_enabled.<chain_id>` through
  `PUT /admin/config/thresholds`, the route the Reports toggle uses. A
  confirmation states the effect first: on, counting starts from the
  current height with no history import; off, the stored data is kept and
  turning it on again leaves a gap. No backend change.

- **Realm usage panel page** — new admin panel page `Realm Usage`
  (`/realms`) over the realm usage API: chain and period selectors (`24h`,
  `7d`, `30d`), summary tiles (transactions, gas, fees, storage growth,
  active realms), the top realms table sorted by calls, failures, callers,
  gas, fees or storage, the new packages list, and a realm page with daily
  (or hourly for `24h`) trends of calls, failure rate, gas and storage
  growth, top functions, top error kinds and top callers. Caller addresses
  come only from the admin route `/admin/realms/callers`. The page states
  the answer's coverage instead of showing partial figures as complete:
  flag off, counting started or stopped inside the window, partial and
  not-yet-rolled-up days, pending heights, raw-retention limits; buckets
  before counting started read "not counted", not zero, and gas with an
  evenly split part (multi-message transactions) is marked "≈". The panel
  dev server now also proxies `/api` to the local backend.

- **Realm usage read API** — four public, rate-limited routes over the realm
  usage tables, counts only: `GET /api/realms/top` (realms ranked by calls,
  gas, fees, distinct callers, storage growth or failures), `GET
  /api/realms/realm` (one realm: totals, hourly or daily series, top
  functions, top error kinds), `GET /api/realms/packages` (packages
  submitted, enabled or rejected since a height) and `GET
  /api/realms/summary` (chain totals, active realms, transactions). One
  admin route, `GET /admin/realms/callers`, lists caller addresses: they
  never appear in a public answer, and neither do package creators. Periods
  are `24h` (rolling, raw rows), `7d` and `30d` (whole UTC days, daily
  rows); a period longer than the retention of the tables it needs is
  refused, and the error kinds and transaction counts, kept only in the raw
  rows, say when they cover less than the period. Every answer reports its
  coverage (since when counting runs, partial days) and the part of the gas
  that is an even split of multi-message transactions. No schema change.
  Contract in `docs/api-realm-usage.md`.
- **Realm usage collection, off by default** — the block path now feeds
  realm usage for a chain whose admin config key
  `realm_usage_enabled.<chain_id>` is `true` (set through `PUT
  /admin/config/thresholds`; no key means off, nothing is seeded). A block
  with transactions costs one raw `block_results` call, made by a per-chain
  worker limited to 5 calls per second; the block call is the one
  participation already makes, a block without transactions costs nothing,
  and no VM query is made. Participation never waits on realm usage: the
  block path only hands the block to a bounded per-chain queue, and a full
  queue marks the day partial instead of blocking. Counting starts at the
  first realtime height seen with the flag on (no history import). A height
  whose `block_results` fails stays `pending` with its transactions kept, and
  an hourly repair pass retries it within the raw window with one
  `block_results` call (no new `block` call). These calls do not rotate the
  active RPC endpoint and do not raise the all-endpoints-down alert; a raw
  answer is capped at 64 MiB. Two new tables: `realm_usage_chains` (enable
  and disable heights) and `realm_usage_days` (per chain and day: the queue
  of days to roll up again, pending heights, partial, sealed and complete). A
  day is complete only once settled (2 hours after its end), with no pending
  height, not partial, and no hole in its participation heights. The hourly
  rollup now rebuilds only queued days; the prune seals days before the raw
  cutoff and marks partial the days of pending heights it drops. The admin
  "purge all chain data" action waits for the chain's realm usage worker to
  stop and for any realm usage write or maintenance in progress, then also
  deletes the two tables' rows and the chain's flag. With the
  flag off nothing changes: no RPC call, no write.

- **Realm usage storage (internal, nothing writes yet)** — seven new tables,
  created by `AutoMigrate` on startup, each led by `chain_id`: raw rows
  `realm_msgs` (one per message), `realm_storage_events` (storage change per
  transaction and package) and `realm_usage_blocks` (heights `pending` or
  `done`); daily rows `realm_usage_daily`, `realm_callers_daily` and
  `realm_func_daily`; and `realm_packages`. `realmusagestore.Store` stores one
  decoded block and is idempotent; text from transactions is cleaned (no NUL,
  valid UTF-8, length capped) and amounts are bounded. The hourly aggregator,
  after the participation pass, rebuilds the daily rows of every UTC day still
  kept as raw rows that has stored blocks (so a block stored late within the
  raw retention is counted; older days keep their daily rows), then prunes in
  batches of 10 000 rows: raw rows by whole UTC days after 7 days, callers and
  functions after 90, daily realm rows after 400 (admin_config keys
  `realm_usage_retention_raw_days`, 3 to 90, and
  `realm_usage_retention_detail_days`, `realm_usage_retention_daily_days`,
  raw + 1 to 36 500). A day that fails to roll up does not stop the other days
  or the prune; daily sums saturate instead of overflowing. A realm usage
  failure or panic is logged and never stops participation aggregation; each
  chain's realm usage step stops after 2 minutes. The admin "purge all chain
  data" action also deletes the chain's realm usage rows. No existing table or
  index changes. Nothing fills the tables until the realtime hook (realm usage phase
  P4). The `database` package takes plain rows and does not import the
  decoder, so the server binary still does not link the gno VM packages.
- **Realm usage decoder (internal, not wired yet)** — new package
  `backend/internal/realmusage` turns a block's raw transactions and the raw
  JSON of `/block_results` for that height into per-transaction and per-realm
  usage records: calls per function, callers, gas wanted and used, fees,
  success or error kind, storage growth and deposit per `pkg_path` from the
  Storage events, packages added, enabled and rejected. `MsgRun` goes to the
  pseudo-realm `run`; a multi-message transaction has its gas and fee split
  evenly between its messages and flagged as estimated (the chain gives gas per
  transaction only). Message types and event types the decoder does not know
  are counted and kept, never an error. Pure code: no RPC call, no database
  write, and nothing calls it yet (realm usage phase P2). Tested on saved
  gnoland-1 and onyx-1 blocks.
- **GovDAO-voted chain halt alerts** — each enabled chain's halt params
  (`node:p:halt_height`, `node:p:halt_min_version`, set by a GovDAO proposal
  built with `r/sys/params.NewSetHaltRequest`) are read every 30 seconds. The
  validator alert subscribers (validator webhooks and validator Telegram chats
  of that chain, like the "Blockchain stuck" alert, in the same embed format)
  get a notice when a halt is scheduled, moved, given another required version or
  cancelled, with the halt height, the required version and the estimated time
  to halt (block pace over the last 3000 blocks). Two reminders follow,
  `halt_reminder_minutes` (default 60) and `halt_final_reminder_minutes`
  (default 5) before the halt, both editable in the panel, a "chain halted"
  notice once no block followed the halt height for a minute, then a "chain
  resumed" notice once the chain moves past the halt height, after checking at
  that height that the halt was still set there (a move or cancel missed while
  gnomonitoring was down is reported as a cancel, not a resume). A halt first
  seen when the chain already sits at its height is still announced. A halt
  already past (the params are never reset) is never announced. The params are read at
  the height `/status` reports, and a node that is catching up, behind the
  last notice, or whose head is over 15 minutes old (outside a halt) is
  ignored, so a lagging or stuck node cannot fake a notice. A move missed
  during downtime is reported as a move. The on-chain version string is shown
  with any character outside a plain version replaced by `?` (64 chars max). Notices are recorded in `alert_logs` (`addr = 'halt'`, dedicated
  `HALT_*` levels, `end_height` = head at decision), so a restart repeats none
  of them; no schema change. `halt` is a reserved address for
  `/latest_incidents?addr=`, and halt notices are left out of that list.
  While the chain waits at an announced halt height (scheduled, not resumed),
  the "Blockchain stuck" alert is held: the halt is expected, and the halt
  notices already tell operators. A stop at any other height still alerts.

- **`rpc_max_lag_blocks`** (admin_config, default 10) — how many blocks an RPC
  endpoint may trail the most advanced endpoint of its chain before the health
  probe treats it as unhealthy. Read on every probe, so an edit applies
  without a restart.

- **Daily encrypted Postgres backup to Scaleway Object Storage** — the
  production database had no backup since the SQLite to Postgres move.
  `ops/backup/pg-backup-scaleway.sh` (root cron, 03:30) streams
  `pg_dump -Fc` from the Postgres container into `age` (public keys only, no
  plaintext on disk), uploads `postgres/gnomonitoring-<UTC>.dump.age`, checks
  the stored size, and posts to a Discord webhook when a run fails. Config is a
  root-only env file read as data; the webhook never appears on argv. An
  optional `METRICS_FILE` publishes
  `gnomonitoring_pg_backup_last_success_timestamp_seconds` for a
  node_exporter / Alloy textfile collector, so that Grafana can alert when no
  backup ran at all. `pg-restore-test.sh` restores a backup into a throwaway `postgres:16`
  container and compares row counts with `pg-row-counts.sh` output;
  `e2e-test.sh` runs the whole chain locally against MinIO. Install, retention
  and disaster recovery: `ops/backup/README.md`.

- **Public consensus observations** — `GET /api/reports/consensus` exposes
  chain-scoped precommit-lag p50/p90 for 24h and 7d with exact sample counts
  and last sample dates, plus the live block-window BFT margin. Missing,
  stale or insufficient BFT data is explicit, never a false zero. Loads are
  coalesced and cached for 30 seconds; the existing validator health API
  and its four periods stay unchanged. See `docs/api-validator-observability.md`.

- **Telegram `/validator <moniker or address>`** — the validator bot shows one
  validator of the chat's active chain: score and tier (last 24h), sign rate,
  proposer reliability, voting power, precommit lag p50/p90 (24h and 7d) and
  the time of its last WARNING/CRITICAL alert. An exact moniker or address
  match wins; several partial matches are listed (up to 10) so the user can
  narrow the query; no match says so. Only validators of the active set are
  searched. Also reachable from `/cmd` → Validators → Validator card, and
  listed in `/help`.

- **BFT margin alert (`BFT_WARNING` / `BFT_CRITICAL` / `BFT_RESOLVED`)** —
  every `bft_alert_check_minutes` (default 5) each chain's online voting power
  is checked over the last `bft_alert_window_blocks` (default 100). A
  validator is online when it signed at least 50% of its rows in the window
  and did not miss its last `critical_threshold` (default 30) blocks in a row;
  every voting-power holder counts in the total, including one that just
  joined. CRITICAL when the margin above 2/3 drops under
  `bft_alert_critical_margin_pct` (default 3% of total VP), or when no further
  loss (largest first) is survivable because of offline validators (the
  complete set survived one, or more validators became single points of
  failure); WARNING under `bft_alert_warning_margin_pct` (default 10%) or
  with at most `bft_alert_warning_losses` (default 1) loss left, down from the
  all-online count. A valset that is fragile even when complete (the devnet's
  10/10/11, one validator above 1/3) does not alert on that alone. Same-level
  resends and de-escalations follow `alert_warning_resend_hours` /
  `alert_critical_resend_hours`; an escalation is sent at once;
  `BFT_RESOLVED` needs two healthy checks in a row on an advancing chain, and
  a new alert right after a resolve needs two bad checks. Sent through
  Discord, Slack and Telegram with no contact mention, logged in `alert_logs`
  with `addr = 'bft'` (reserved in the incidents API), excluded from the
  health score. Not evaluated before the first voting-power snapshot, with
  under 80% of the window's heights collected, or when the latest block is
  older than two check intervals (at least 10 minutes; a halted chain is the
  stagnation alert's job). New gauge `gnoland_chain_bft_margin_percent{chain}`.
  The check runs in minute 0 of the 5-minute job cycle (+45s..+60s). Tunable
  from the panel's Alert Configuration page; kill switch
  `bft_alert_enabled=false`, no restart.

- **Daily report shows the BFT margin and each flagged validator's proposed
  blocks** (#99) — every daily report (Discord, Slack, Telegram) gains a line
  such as `🛡️ BFT margin (last 24h): 6/7 validators online (85.7% VP) — 19.0%
  VP above 2/3 quorum, can lose 1 more validator (largest first) ⚠️`. Only
  voting power counts: a validator is online when it signed at least 50% of
  the last 24h blocks, and the tolerable losses remove the largest online
  validators first (worst case). Before the first voting-power snapshot the
  line reads `unavailable` instead of showing a wrong number. Each Watch or
  Critical validator line now ends with `Proposed: N` over the same last-24h
  window.

- **Signing-latency alerts (`LATENCY` / `LATENCY_RESOLVED`)** — a validator
  whose median precommit lag over the last hour is at once >=
  `latency_alert_min_lag_ms` (default 50) and >= `latency_alert_peer_factor`
  (default 3) times its peers' median now raises a `LATENCY` alert, resolved
  with 0.6x hysteresis. Such a validator misses no block, so the alert carries
  no contact mention, does not affect the health score, and is worded
  distinctly ("No blocks missed. Check flush_throttle_timeout,
  peer_gossip_sleep_duration, timeout_commit and NTP sync."). The comparison is
  made on the lag rather than on the `late_for_quorum` ratio, which is biased by
  voting power: a high-VP validator often completes the quorum itself and can
  almost never be late, a low-VP one never can. Rows land in `alert_logs` under
  the new levels and are counted as `gnoland_active_alerts{level="LATENCY"}`;
  `GetActiveAlertCount` now restricts its latest-row lookup to the missed-block
  levels, fixing a case where a newer row of any other level hid an unresolved
  WARNING or CRITICAL from that count. Tunable from the panel's Alert
  Configuration page; kill switch `latency_alert_enabled=false`, no restart.

- **Precommit signing latency per validator** — every block already fetched
  now also records, per signing validator, `precommit_lag_ms` (precommit
  timestamp minus the earliest one of the same commit) and `late_for_quorum`
  (signed after the precommit that brought voting power above 2/3), on
  `daily_participations`, rolled up daily into `daily_participation_agregas`
  (`late_for_quorum_count`, `late_for_quorum_samples`, `precommit_lag_p50_ms`,
  `precommit_lag_p90_ms`). Exposed as `gnoland_validator_precommit_lag_ms`
  and `gnoland_validator_late_for_quorum_ratio` (1h/24h/7d). No extra RPC
  call. Explains "missed blocks" reported by tools reading a node's seen
  commit while gnomonitoring shows full participation. Pre-existing rows stay
  `NULL` (no backfill); metrics fill forward from deploy. Timestamps come from
  validator-local clocks, and quorum uses the latest known voting powers.
  The 7d window needs `raw_retention_days >= 7`.

- **Alert contacts are mentioned on WARNING alerts too, and can target a
  Discord role** — `SendAllValidatorAlerts` used to attach contact mentions
  to CRITICAL alerts only; WARNING alerts now carry them as well (RESOLVED and
  info notices still never ping). A `mention_tag` prefixed with `&`
  (`&<role_id>`) is rendered as a role mention `<@&id>` instead of a user
  mention: a snowflake alone does not say whether it identifies a user or a
  role, so the prefix carries the type, and no migration or new API field is
  needed. `POST`/`PUT /alert-contacts` also accept a pasted `<@id>`, `<@!id>`
  or `<@&id>` and store the canonical form. Discord alert payloads now send an
  explicit `allowed_mentions` listing exactly the contact IDs, so nothing else
  in the message can ping. Role tags are dropped on Slack webhooks, and
  contacts with an empty tag no longer render a stray `<@>`.

  Note: a WARNING that escalates to CRITICAL now pings its contacts twice (the
  resend dedup is per level), and a flapping validator can ping every
  `alert_warning_resend_hours` (default 6h).

- **`/latest_incidents` can return one validator's incident history** — new
  optional `addr` and `limit` (1–100) query parameters. Without them the
  endpoint is unchanged: the chain's 10 most recent incidents. That cap is why a
  client asking about one validator (a validator profile page) saw few or none
  of its incidents as soon as another validator had been noisy. `addr` accepts
  lowercase letters and digits only (at most 64), and an out-of-range `limit` is
  rejected with `400` rather than silently clamped. The chain-wide
  pseudo-addresses `all` (chain stagnation) and `rpc` (RPC outage) are refused
  as well — their messages embed raw client errors and endpoint names, and this
  endpoint is unauthenticated — and so is either parameter present but empty, so
  that `addr=` never answers with the chain-wide list. Backed by
  `database.GetAlertLogFiltered`; `GetAlertLog` keeps its signature and
  delegates to it.

- **Keycloak authentication, behind an `auth_provider` config switch** — the API
  can now be protected by the self-hosted `gno-world` Keycloak realm instead of
  Clerk, as Phase 1 of the org-wide migration off Clerk. `auth_provider:
  "clerk"` (the default when the key is absent) leaves every existing
  deployment on the previous path unchanged; `"keycloak"` verifies bearer
  tokens against the realm's JWKS (`internal/keycloakauth`) and reads the admin
  role for `/admin/*` straight out of the validated token, replacing a live
  Clerk API call per admin request. Both paths ship in the binary, so the
  backend rolls back by editing config rather than reverting code.

  The admin role is the `admin` role scoped to the `gnomonitoring-panel`
  *client*, not a realm role: `gno-world` is shared with memba and gnolove, and
  a realm-wide role would make an admin on any one of them an admin on all
  three. `keycloak_allowed_clients` (default `["gnomonitoring-panel"]`)
  additionally restricts which clients' tokens are accepted at all.

  No database migration: every stored `user_id` is a Clerk id, and the realm
  carries that value forward as a `clerk_user_id` claim which
  `Claims.EffectiveUserID()` prefers over Keycloak's own `sub`.

  The general routes (`/webhooks/*`, `/users`, `/alert-contacts`, `/usersH`)
  accept *both* token types in Keycloak mode — memba's `/alerts` page and
  gnolove's leaderboard-webhooks route call them with tokens from those apps'
  own Clerk sessions, and those apps migrate on their own schedule. Set
  `keycloak_clerk_fallback: false` to drop the bridge once both have moved.

  A non-admin who authenticates now gets a clear "Access denied" page instead
  of a panel whose every request fails with 403 — the realm is shared, and its
  social identity providers self-provision accounts, so reaching the panel while
  holding no admin role is an ordinary case rather than an anomaly. The check is
  UX only; the backend remains the authorization boundary.

  The admin panel now uses `keycloak-js` in place of `@clerk/clerk-react`,
  wired into the pre-existing `setTokenProvider` seam in `panel/src/lib/api.ts`
  so no other panel code changed. See `docs/authentication.md`, including the
  realm prerequisite that must be satisfied before the production cutover.

### Fixed

- **Send failures are reported** — `SendSlackAlert` and `SendReportGovdao`
  (GovDAO proposals and samples) logged a failed send and returned no error,
  so their callers' failure logs never fired; they now return it. A failing
  webhook no longer stops a user's report chunk from reaching that user's
  other validator webhooks: every webhook is tried and the failures are
  returned together.
- **Flaky rehearsal `last_alert_recency`** — the synthetic application
  rehearsal sets the missed-block thresholds above its seeded 100 missed
  blocks, so the real alert worker no longer alerts on them between the seed
  and the report request (about 3% of runs failed).

- **`POST /users` no longer answers 500 when the user's hour report exists** —
  creating a validator webhook before `POST /users` creates the user's
  `hour_reports` row; the users insert then failed on it with `500` and left
  the `users` row behind. The two inserts now share one transaction and an
  existing hour report is kept. Applies in both `user_identity` modes.
- **Config reload compares client lists exactly** — `keycloak_allowed_clients`
  and `keycloak_user_clients` were compared joined with `,`, so `["a,b"]`
  equalled `["a","b"]`.

- **Realm usage admin caller test no longer depends on the date** —
  `GET /admin/realms/callers` builds its realm usage handler per request,
  so `TestRealmUsageAPI_AdminCallers` could not pin its clock and read the
  real one: the seeded rows of 2026-12-10 and 2026-12-11 fell out of the
  24h window the next day, and would leave the 7d window a week later. Every
  realm usage handler now starts from one package clock, `realmUsageNow`
  (still `time.Now` in production), which the test pins to its fixed
  request time. No change to the route, its access control or its answer.

- **The realtime loop fetches each block once** — after each pass the loop
  kept the last processed height as its start, so the next pass fetched and
  saved the head block again: about two `block` RPC calls per block (~35 per
  minute on gnoland-1, ~17.7 after this fix). The loop now keeps the first
  height not yet saved. A height whose fetch or save fails is no longer
  skipped: the next pass retries it. Only after 3 failed fetch passes in a
  row does the loop leave that height to the hourly gap repair. A failed
  large-gap backfill now waits 10 seconds before the next attempt instead of
  restarting at once. A new test
  helper counts the fake RPC calls per method.

- **GovDAO info notices follow the webhook's chain** — `SendInfoGovdao` (proposal
  ACCEPTED/REJECTED notices, and now halt notices) sent every chain's notice to
  every GovDAO webhook. It now sends to the webhooks set to that chain and to
  those with no chain, like the validator alerts. New-proposal notices
  (`MultiSendReportGovdao`) are unchanged.

- **A frozen RPC node no longer sends a false "Blockchain stuck"** — the RPC
  pool's health probe kept only the error of each endpoint's `Status` call. A
  node frozen at an old height but still answering stayed healthy and active,
  so the realtime loop saw the height stall and sent "Blockchain stuck" to
  every subscriber while the chain ran. The probe now reads every endpoint in
  parallel, with `latest_block_height` and `catching_up`, and moves the pool
  off an endpoint that is catching up or trails the most advanced one by more
  than `rpc_max_lag_blocks`. Heights are compared only among endpoints on
  the chain's network, pinned from the active endpoint (and again when every
  endpoint agrees on a new one), so a backup left on another network or an
  old chain ID cannot take over. Before a stuck alert goes out, the other
  endpoints are probed: if one is past the stalled height with a block less
  than 60s old, no alert is sent,
  the pool moves to it, and the endpoints still at the stalled height are
  held back until they move. With a single endpoint, or when no other
  endpoint answers, the alert goes out as before. A call that started on the
  old endpoint and returns after the move no longer moves the pool back.

- **An unreachable chain no longer delays GovDAO status notifications for
  every chain** — `CheckProposalStatus` checked every proposal of every
  enabled chain one after the other. A chain whose RPC endpoints hang cost the
  60 s RPC timeout per proposal, so 42 proposals on that chain delayed a
  gnoland-1 ACCEPTED notification by about an hour. Each chain is now checked
  in its own goroutine, and a chain is skipped for the rest of the cycle once
  two proposals in a row fail because every RPC endpoint failed (logged once,
  with the number of proposals skipped). A single such failure does not skip
  the chain: a proxy can answer 5xx on every endpoint for one slow render
  only. Proposals are checked in a new random order each cycle, so two such
  renders cannot hide the same later proposals every cycle. A chain-level
  error on one proposal (unknown realm, VM panic) still
  skips that proposal only. The cycle still ends when the slowest chain is
  done, so a slow chain can push back the next cycle. `rpcpool` now wraps
  `rpcpool.ErrAllEndpointsFailed` in that error so callers can match it with
  `errors.Is`; its message changes from `all N RPC endpoints failed, first
  error: …` to `rpcpool: all RPC endpoints failed: N tried, first error: …`.

- **Clerk tokens no longer go through go-jose v3 (CVE-2026-116587)** —
  clerk-sdk-go parsed every bearer token with go-jose v3, which validates an
  RSA private key embedded in a JWS `jwk` header before any signature check,
  so any caller could burn the API's CPU without credentials. go-jose v3 has
  no patched release, and the required "Security gate" check failed on it for
  every PR. clerk-sdk-go is replaced by `internal/clerkauth`: Clerk session
  tokens are verified with go-jose v4 against the instance's JWKS, fetched
  from the Backend API with `clerk_secret_key`, and the admin role is read
  with a direct `GET /users/{id}`. Same checks as the SDK (RS256 signature by
  the key named by `kid`, `exp`/`nbf`/`iat` with no leeway, Clerk issuer),
  same one-hour key cache (kept 24 hours more while the JWKS cannot be
  fetched, so a Backend API outage does not refuse every user) and same
  answers (`403` without a token or for one that does not parse, `401` for a
  refused one). Stricter: a token without `exp` or `sub` is refused, a token
  over 8 KiB is refused unparsed (`403`), and an empty JWKS keeps the cached
  keys. A token naming an unknown key refetches the JWKS at most once every
  10 seconds. No configuration change. go-jose v4 goes from
  v4.1.4 to v4.1.6, which refuses private key material in a header JWK (same
  CVE).

- **Panel image ships libexpat 2.10.0** — the nginx alpine 3.24 base still
  carries libexpat 2.9.0 (CVE-2026-113351, CVE-2026-117610, CVE-2026-118370,
  all HIGH), which failed the "Security gate" image scan. The serve stage now
  upgrades it to `2.10.0-r0`, pinned next to the existing brotli/curl fixes.
- **A validator's first CRITICAL is no longer silenced by its own WARNING** —
  the dead-validator silence treated any earlier WARNING/CRITICAL as a prior
  incident, including the WARNING of the same incident. A validator that
  stopped before its first signature had its CRITICAL silenced while down,
  then sent at recovery a few seconds before the RESOLVED. The silence now
  applies only to an alert of a level already dispatched for that validator,
  so its first WARNING and first CRITICAL always go out.
- **No alert is sent for an incident that is already over** — a missed
  sequence the validator recovered from before a check saw it used to send a
  WARNING or CRITICAL immediately followed by its RESOLVED. It is now recorded
  in `alert_logs` (score, incident history) without any notification.
- **A RESOLVED now covers the whole missed sequence** — it was stored with
  the sequence end seen when the alert went out. About 30 minutes after a
  recovery, the rest of the sequence was taken for a new incident and sent
  a spurious WARNING. The RESOLVED now ends where the sequence really ended.

- **Telegram validator lists no longer reorder the shared cache** — the
  participation, uptime, operation time, tx contribution and missing blocks
  lists sorted the slice cached in `metricsCache` in place when no filter
  was given. Two chats asking at the same time raced on the same array, and
  one could read a half-sorted list. The `filter*` helpers now always return
  a new slice.
- **Validator operation time is never negative** — `gnoland_validator_operation_time`,
  the REST `/operation_time` field `operationTime` and the Telegram
  operation-time list now report the time from a validator's latest missed
  block to its latest recorded block, in days. It is `0` while the validator
  is down, where it used to go negative (last signed day minus last missed
  day, for example `-8` after eight days down). A validator that never
  missed a block now gets a value, measured from its first recorded block,
  instead of no series at all; its `lastDownDate` is empty. Days not
  aggregated yet use exact block timestamps instead of whole days;
  aggregated days still use day bounds, each off by less than a day. Validators not seen within a day of
  the chain's latest block have left the valset and are no longer listed.
  `lastUpDate` is now the latest recorded block, not the latest day with a
  signed block, and both dates are RFC 3339 in UTC with a time. Telegram
  shows the value with one decimal, as computed (#159).

- **Telegram sends respect the Bot API limits** — every send goes through one
  path that handles Telegram's answers. On 429 every message of that bot,
  including those already queued, waits `retry_after`, and the call is
  retried (`retry_after` up to 30 s, three attempts in all). On 403 (bot blocked by the user, or removed from the group) the
  chat is skipped in memory for that bot, logged once, until it writes to the
  bot again, re-adds or unblocks it, or the process restarts; nothing is
  changed in the database. `sendMessage` calls are paced per bot to about 30
  per second overall, one per second per private chat and one every 3
  seconds per group, so alert, GovDAO and daily-report broadcasts no longer
  trip the flood limits; a send that would queue more than a minute fails at
  once instead of piling up. `/validator` coalesces concurrent cache misses,
  so a burst of commands runs each chain-wide query once. Replies to search input and callback
  acknowledgements no longer run inline in the update loop, so a wait cannot
  stall it. `getUpdates` now always names the update types it reads,
  including `my_chat_member`. Transport errors no longer carry the request
  URL, which contained the bot token.

- **Unreachable Keycloak issuer no longer stops the backend** — in keycloak
  mode, a failed OIDC discovery at boot used to exit the process, taking
  monitoring and alerting down with it. The backend now starts, retries
  discovery in the background with backoff (5 s up to 5 min), and answers
  `503` with `Retry-After` to Keycloak tokens until it succeeds. With the
  Clerk fallback on, the general routes keep accepting Clerk tokens
  meanwhile. Requests to the issuer now time out after 15 s, and a malformed
  `keycloak_issuer` still stops startup. See `docs/authentication.md`.

- **GovDAO status checks skip disabled chains** — `CheckProposalStatus` only
  polls proposals of enabled chains. It used to poll every stored proposal and
  log `no RPC pool registered` for each proposal of a disabled chain every
  5 minutes. Rows of disabled chains stay untouched.

- **Daily report link is clickable on Discord** — the `Full report` link sat in
  the embed footer, which Discord renders as plain text. It now goes on the
  embed title and in a last Markdown-link field.

- **Daily report survives untrusted monikers and report URLs** — validator
  names are cut to 64 characters and escaped in Slack (a moniker can no
  longer trigger `<!channel>`); the Telegram report stops adding lines before
  the 4096-character limit and summarizes the rest; `report_url` is
  re-validated when the report is built and capped at 512 characters, so an
  invalid stored value drops the link instead of the whole report.

- **Valoper profiles are fetched once per refresh, with a retry and the last
  known values kept on failure** — the moniker refresh and the chain health
  snapshot each fetched every valoper profile. The moniker refresh now parses
  both the Signing Address and the Server Type from one fetch, and the health
  snapshot reads the Server Type from that result instead of querying the
  realm again. This also fixes an empty Server Type for every validator whose
  signing address differs from its operator address: the health snapshot
  queried the realm by signing address, but the realm is keyed by operator
  address. A failed profile fetch is retried twice with backoff, and a profile
  that still cannot be fetched keeps its last known values instead of being
  reset, so a transient RPC error no longer turns its moniker into `unknown`.
  Profiles are fetched by a fixed pool of 10 workers, and the whole profile
  fetch is bounded to 30 s per refresh. An operator-address key in the moniker
  lookup can no longer shadow another valoper's signing-address key. The
  Signing Address and Server Type fields are read from the rendered field
  lines only, so a profile description that imitates a field line is ignored.

- **`/latest_incidents` returns a deterministic row order and UTC period
  bounds** — rows that share an `endHeight` (a `RESOLVED` row and the alert it
  closes, every `rpc` row at height 0) are now ordered by `sentAt`, newest
  first, so `LIMIT` no longer drops a newer row for an older one and two
  identical requests return the same order (#137). `current_week` starts on
  Monday 00:00 UTC instead of the process's local midnight, as in the
  validator report and for the Prometheus period metrics, and a row sent at
  the exact first instant of the next period is no longer counted in both
  (#139). The production image has no timezone set and already ran in UTC, so
  only deployments on a non-UTC host see a different week. `all_time` no
  longer runs a chain-wide `MIN/MAX(sent_at)` query first (#140). The README
  now states that the endpoint returns the whole alert log, including
  `RESOLVED` and `LATENCY` rows and the `all`/`rpc` system rows (#138); those rows are
  still returned, and the response shape is unchanged.
- **Telegram and GovDAO bot hardening** — a batch of notification and command
  fixes:
  - GovDAO status-change notices (accepted/rejected) now HTML-escape the
    proposal title and URL. A title with `&` or `<` used to make Telegram
    reject the message, so the notice was lost for every chat.
  - GovDAO Telegram notices now reach only the chats whose active chain
    (`/setchain`, else `default_chain`) is the proposal's chain. A chat whose
    stored chain is no longer enabled (for example the `betanet` migration
    default) counts as being on `default_chain`. A newly registered chat gets
    the latest proposal of its own chain instead of the latest of any chain.
  - `/subscribe` escapes monikers, splits long lists across messages, and
    replies with one summary instead of one message per validator for
    `on`/`off`.
  - Pagination buttons carry the chain they were built for, so paging an old
    message after `/setchain` keeps showing the right chain.
  - GovDAO bot: `/status` and `/executedproposals` clamp `limit` to 1-50 and
    reply with an error message instead of an empty one on a DB error; list
    headings end with a newline; `/executedproposals` and `/lastproposal` no
    longer label proposals "New Proposal".
  - Both bots answer `/start` (same text as `/help`) and ignore commands
    addressed to another bot (`/status@OtherBot`) in shared groups.
  - Remaining French user-facing strings are translated to English, and the
    `/report` usage hint uses HTML `<code>` instead of Markdown backticks.
- **Build artifacts were tracked** — `backend/backend`, `backend/coverage.out`
  and `backend/gno.log` are removed from the repository and ignored.

- **`LoadConfig` accumulated duplicate chain IDs when called twice in one
  process** — it appended to the package-level `EnabledChains` without
  resetting it first, so a second call produced duplicates and could leave
  `DefaultChain` resolved against a corrupted list. Only tests call it twice
  today, but the reset belongs in `LoadConfig` either way.


- **GovDAO proposal statuses were parsed from the wrong strings, so a rejected
  proposal was never detected** (#112) — the parser keyed off `"ACTIVE"`, a
  string the proposal page never contains, then fell back to `"Vote YES"`,
  which comes from the action bar the realm renders on *every* proposal
  including accepted and denied ones. A rejected proposal was therefore stored
  as `IN PROGRESS` forever, and its `default: REJECTED` branch only fired when
  the render was unreadable — fabricating a rejection out of an RPC hiccup.
  The parser now matches the explicit marker lines emitted by
  `proposalStatus.String()` (`PROPOSAL HAS BEEN ACCEPTED` / `HAS BEEN DENIED` /
  `Proposal is open for votes`) and returns `UNKNOWN`, which is inert, for
  anything it cannot read. This also stops a proposal whose own description
  contains the word "ACCEPTED" from being read as accepted.

- **No alert was ever sent when a GovDAO proposal was rejected** (#112) — only
  the `ACCEPTED` transition notified. Rejections now send the same
  Discord/Slack + Telegram notification (❌) and update `govdaos.status`, both
  branches sharing one code path. Note that gov/dao v3 has no expiry concept:
  `ACCEPTED` and `REJECTED` are the only terminal states the realm exposes.

- **A GovDAO status update overwrote its namesakes on every other chain** —
  `govdaos` is keyed on `(id, chain_id)`, but the update filtered on `id`
  alone, so proposal #0 turning `ACCEPTED` on betanet rewrote the status of
  proposal #0 on every configured chain. The update is now scoped by both.

- **RPC failover only tried the second endpoint, never a third** — the pool
  now walks every configured endpoint in priority order on a failure, so a
  third healthy endpoint is used when the first two are down.

- **A full RPC outage was written to the log only, never dispatched** — it
  now sends a CRITICAL alert to Discord/Slack/Telegram, and recovery sends a
  RESOLVED alert once connectivity returns.

- **`/validators` and `/genesis` fetches could hang monitoring startup
  indefinitely** — they previously retried `rpc_endpoints[0]` three times
  with `http.DefaultClient`, which has no timeout: a hung primary blocked
  startup forever. They now fail over across all configured endpoints and
  are bounded by a 15s timeout.

- **An empty `/validators` response wiped the valset** — this used to fire
  one "Validator left the valset" alert per validator. An empty response is
  now ignored and the previous valset is kept instead of being replaced.

- **A failover to a lagging endpoint could suppress the "Blockchain stuck"
  alert indefinitely** — two endpoints a few blocks apart made the observed
  height oscillate, which reset the stagnation timer on every oscillation.
  A brief height regression is now tolerated instead of resetting it.

- **GovDAO proposal title and status lookups had no failover** — they now go
  through the pooled RPC client like the rest of chain monitoring.

- **`first_active_block` stuck at `-1`/`NULL` for validators that join but
  never sign** — it is now anchored on the validator's first observed
  `/validators` snapshot (valset join) instead of its first true signature,
  so missed blocks are tracked from the real join point. A companion fix in
  `WatchValidatorAlerts`' dead-validator silence window means a validator
  with zero participation since joining can now generate its first
  WARNING/CRITICAL instead of being silently skipped forever. A follow-up
  pass heals rows left stuck by the old behavior (both pre-existing
  `addr_monikers` rows and cases where `PopulateFirstActiveBlocks`' fallback
  lost its only evidence to `PruneRawData`) on the next startup/poll.

- **Validator webhook `PUT` silently dropped `chain_id`** —
  `UpdateMonitoringWebhookHandler` hardcoded `nil` when calling
  `UpdateMonitoringWebhook`, so a client could never set or change a
  validator webhook's chain_id no matter what it sent. Now mirrors the
  GovDAO PUT handler: requires and forwards the decoded chain_id.

### Added

- **`govdaos.status_synced`** (new column, defaults false) — records whether a
  proposal's stored status was actually read from the chain. Rows written
  before the GovDAO parser fix land on false, because the old parser reported
  every rejected proposal as `IN PROGRESS`. The watcher corrects such a row
  against the chain once, *silently*, before it starts treating status changes
  as live events: without this, the first run after deploy would announce a
  rejection for every historical proposal in the backlog at once. Added by
  AutoMigrate; no manual migration needed.

- **`rpc_health_check_seconds`** (admin_config, default 60) — how often the
  RPC pool probes its configured endpoints in the background to return to
  the highest-priority one once it is healthy again.

- **Live RPC data in daily report and `/status`** — `ChainHealthSnapshot` now
  fetches validator set with voting power (`Validators()`), valset changes from
  `r/sys/validators/v2`, peer count (`NetInfo()`), and mempool size
  (`NumUnconfirmedTxs()`) in parallel goroutines.
  See [`feat/feat-daily-report-rpc-enrichment.md`](feat/feat-daily-report-rpc-enrichment.md).

- **Per-validator uptime over last 24h in report** — validator section replaced
  the misleading precommit bitmap with participation rate from DB over the last
  24h window, showing top 5 worst performers with uptime % and voting power %.
  Monikers resolved from `addr_monikers` (authoritative) with fallback to
  `daily_participations.moniker`.

- **Valset changes filtered to last 24h** — additions and removals from
  `r/sys/validators/v2` are filtered to the current 24h block window; genesis
  entries (Block #0) no longer pollute the section.

- **New Prometheus metrics** — `gnoland_validator_voting_power`,
  `gnoland_chain_peer_count`, `gnoland_chain_mempool_tx_count`,
  `gnoland_chain_valset_size` added to the 5-minute metrics cycle.

- **REST endpoint `GET /api/chain/:chainID/health`** — returns the full
  `ChainHealthSnapshot` as JSON. Public, read-only, 20s timeout.

### Fixed

- **`PUT /alert-contacts` skipped the ownership/validation checks `POST` already
  had** — updating a contact could attach it to a webhook owned by another
  user, accepted an empty `moniker`/`namecontact` and silently blanked the
  stored values via `Updates(map[string]interface{}{...})`, and returned 200
  even when the `id`/`user_id` matched no row (0 rows affected, nil error).
  `UpdateAlertContactHandler` now runs the same webhook-ownership and
  required-field checks as `InsertAlertContactHandler`, rejects a payload that
  would unlink a contact from its webhook (an omitted `id_webhook` decodes to
  `0` and would otherwise be persisted, breaking the `id_webhook` join in
  `SendAllValidatorAlerts`), and returns 404 for an unknown contact.
  `UpdateAlertContact` returns `ErrAlertContactNotFound` when no row is
  affected as a backstop.

- **Deleting a validator webhook orphaned its `alert_contacts` rows** —
  `AlertContact.IDwebhook` has no DB-level foreign key, so removing a webhook
  left contacts pointing at an `id_webhook` that matched nothing, permanently
  unable to fire a mention. `DeleteMonitoringWebhook` now deletes the
  webhook's `alert_contacts` in the same transaction, skipping the cascade for
  the new `NoWebhookLinked` (`0`) sentinel so it can never sweep up every
  contact the user left unlinked.

- **Webhook-ownership check swallowed DB errors** — the `Count` call in both
  the `POST` and `PUT` `/alert-contacts` guards ignored its error, so a
  transient database failure surfaced as 400 "Webhook not found" instead of
  500.

- **`ValidatorVotingPower` metric wiped all chains on each cycle** — replaced
  `Reset()` with `DeletePartialMatch(chainLabel)` so only the current chain's
  stale entries are cleared.

- **`parseValsetChanges` never matched** — parser was written for a markdown
  table but the realm emits a bullet-list (`- #blockNum: addr (power)`).
  Rewritten to match the actual format.

- **`DumpConsensusState` peer_state decode failures** — amino encodes
  `PeerStateExposed` as a base64 string inside a JSON string; added two-step
  unwrap (JSON string → base64 decode → JSON unmarshal). Also added custom
  `UnmarshalJSON` for `bitArrayJSON` to handle amino's string-encoded `int`
  and `uint64` fields (`"bits": "7"`, `"elems": ["121"]`).

- **Goroutine leak in `enrichValidatorInfoFromValopers`** — removed inner
  goroutine wrapping that leaked on context timeout; ABCIQuery now called
  directly in the outer goroutine.

---

### Fixed

- **Alert dedup permanently blocked during backfill** — `SendResolveAlerts` is
  now called inside the sync-gate branch so RESOLVED alerts are dispatched even
  while the chain is catching up. Previously, multi-chain SQLite contention kept
  `chainSynced == false` indefinitely in production, preventing any RESOLVED from
  being inserted and silently blocking all subsequent WARNING/CRITICAL alerts for
  the same validator.
  See [`feat/fix-sync-gate-resolved-alerts.md`](feat/fix-sync-gate-resolved-alerts.md).

### Added

- **Diagnostic logs for alert pipeline** — three new log lines make the alert
  decision path observable without a debugger: CTE window count per cycle, dedup
  skip reason (with heights and window duration), dead-validator silence skip, and
  pending-RESOLVED count per `SendResolveAlerts` call.

- **Web daily reports fixed for multi-chain users** — `SheduleUserReport` now
  queries the user's registered webhook chains instead of hard-coding
  `DefaultChain`; web users with webhooks on `test12` or `gnoland1` now receive
  reports for the correct chain.
  See [`feat/feat-fix-web-report-multi-chain.md`](feat/feat-fix-web-report-multi-chain.md).

### Changed

- **Removed per-validator liveness section from `/status` and stuck-chain report**
  — the point-in-time precommit snapshot was not actionable and has been replaced
  by the 24h participation rate section.
  See [`feat/feat-remove-liveness-section.md`](feat/feat-remove-liveness-section.md).

---

## [2026-04-07]

### Added

- **Interactive Telegram command menu** — inline keyboard for common commands.
  See [`feat/feat:interactive-command-menu.md`](feat/feat:interactive-command-menu.md).

### Changed

- **Improved daily report format v2** — cleaner layout, better emoji usage, uptime
  percentage added.
  See [`feat/feat-improve-report-format-v2.md`](feat/feat-improve-report-format-v2.md).

- **Improved daily summary** — 24h alert summary reworked for readability.
  See [`feat/feat-improve-daily-summary.md`](feat/feat-improve-daily-summary.md).

### Fixed

- **RESOLVED alert spam** — replaced `start_height`-based dedup with time-based
  dedup; `SendResolveAlerts` now uses `alert_logs` as source of truth instead of
  a recomputed sliding window.
  See [`feat/feat-fix-alert-dedup-and-sync-gate.md`](feat/feat-fix-alert-dedup-and-sync-gate.md).

- **Backfill sync gate** — `WatchValidatorAlerts` skips alert processing during
  large-gap backfill to prevent historical alert spam.

- **Dead-validator silence** — validators with no participation in the last 7 days
  (configurable via `admin_config`) no longer generate daily alert noise.

- **Daily report suppressed when chain is stuck or disabled** — avoids sending
  empty or misleading reports during chain outages.

- **RPC fallback URLs** — added fallback RPC/GraphQL/GnoWeb endpoints per chain
  to survive single-endpoint failures.

- **Stagnation alert scoped per chain** — `lastProgressTime` and
  `lastStagnationAlertTime` are now per-chain maps; one chain stalling no longer
  suppresses the anti-spam guard for other chains.

---

## [2026-03-23]

### Added

- **Prometheus metrics** — 10 metrics across three phases (validator uptime,
  chain health, alert counts) with per-chain labels and a 5-minute update cycle.

- **Admin panel frontend** — React/TypeScript/Vite UI for managing thresholds,
  webhooks, and chain configuration.

- **Admin panel backend** — REST endpoints for reading and writing `admin_config`
  rows; Clerk authentication in production, `X-Debug-UserID` header in dev mode.

### Changed

- **Multi-chain support** — all queries, alert goroutines, Telegram commands,
  and Prometheus metrics are scoped by `chain_id`. Per-chat active chain stored
  in `chat_chain_state` table and hydrated on startup.

- **Telegram scheduler key format** — composite key `tg:<chat_id>:<chain_id>`
  so each (chat, chain) pair has an independent schedule entry.

---

## [2026-03-11]

### Added

- **Telegram report scheduling** — `/report` command allows setting a daily
  report time from Telegram; stored in `hour_reports` table.
  See [`feat/feat-telegram-report-schedule.md`](feat/feat-telegram-report-schedule.md).

- **Telegram daily summary** — `/summary` command sends a 24h alert digest.
  See [`feat/feat-daily-summary-24h-alerts.md`](feat/feat-daily-summary-24h-alerts.md).

### Fixed

- **Pagination in Telegram validator list** — `/validators` now pages results
  to stay within Telegram's 4096-char message limit.

- **GovDAO bot** — sends latest proposal to new chat on first interaction.
