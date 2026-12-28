# Authentication

Gnomonitoring's API can be protected by either of two identity providers,
selected at runtime by the `auth_provider` key in `config.yaml`:

| `auth_provider` | Token verification | Admin check |
| --- | --- | --- |
| `clerk` (default) | JWKS signature/issuer/expiry check against the instance's keys, fetched from Clerk's Backend API with `clerk_secret_key` (`internal/clerkauth`) | none: `/admin/*` is Keycloak-only, see below |
| `keycloak` | JWKS signature (asymmetric algorithms only), issuer, `exp`/`nbf` check against the realm's OIDC discovery document, access tokens only (`typ: Bearer`), allowed client, API audience (`keycloak_audience`) (`internal/keycloakauth`) | the `admin` role on the `gnomonitoring-panel` **client**, read straight out of the validated token |

`auth_provider` selects the provider of the general routes only. `/admin/*`
accepts Keycloak tokens only, in **both** modes: a token issued to the
`gnomonitoring-panel` client itself (`azp`, with no `aud` fallback), carrying
the `admin` role on that client. A Clerk token on `/admin/*` gets `401`, even with
the Clerk admin role and even with the Clerk fallback on. So `keycloak_issuer`
(https; http only for a loopback host) is needed in both modes for the admin panel to work; without it `/admin/*`
answers `503` and startup logs a warning.

Both paths ship in the binary. Switching provider — in either direction — is a
config edit plus a restart, never a code change or a revert.

Clerk tokens are verified in-house with go-jose v4, not with clerk-sdk-go: that
SDK parses tokens with go-jose v3, which has no fix for CVE-2026-116587 (a
crafted RSA key in a JWS `jwk` header burns CPU before any signature check).
`internal/clerkauth` keeps the SDK's checks (RS256 signature by a key of the
instance's JWKS named by `kid`, `exp`/`nbf`/`iat` with no leeway, Clerk issuer),
its key cache (a key is trusted for one hour after the JWKS that published it
was fetched; while the JWKS cannot be fetched, 24 hours more, with a log line)
and its answers: `403` without a token or for one that does not
parse (including one over 8 KiB, refused unparsed), `401` for a refused one.
A token naming an unknown key refetches the
JWKS at most once every 10 seconds, so forged tokens cannot exhaust the Backend
API rate limit.

`dev_mode: true` bypasses all of this: every authenticated route, `/admin/*`
included, is open, and the user id comes from the `X-Debug-UserID` header, or
defaults to `local-dev-user`. So startup refuses `dev_mode: true` when
`keycloak_issuer` or `clerk_secret_key` is set (or `auth_provider` is
`keycloak`): dev mode can only run where no real authentication is configured. The peer address is not used as
a guard: behind a local reverse proxy every request looks local.

## Recorded migration state (2026-11-02)

The panel's [published bundle](https://panel.memba.samourai.app/assets/index-B1QQTGnr.js)
uses Keycloak at `https://auth.kodera.io`, realm
`samourai-app`, client `gnomonitoring-panel`. The realm was renamed from
`gno-world` on October 6; see the
[Keycloak infrastructure record](https://github.com/samouraiworld/kodera-keycloak/blob/9070481be3eedba04b7f9c07b8afc17d3fcc5474/README.md).
These public observations do not disclose or establish the backend's private
`auth_provider` or fallback settings.

Memba's optional account and alerts still obtain Clerk sessions; a connected Gno
wallet is a separate identity. [Gnolove #236](https://github.com/samouraiworld/gnolove/pull/236)
removed its Clerk integration and protected leaderboard-webhook API on November 2.
That removal does not migrate Memba to Keycloak and is not a reason to disable
Gnomonitoring's Clerk fallback while Memba still uses it.

[Security PR #189](https://github.com/samouraiworld/gnomonitoring/pull/189)
replaces the Clerk SDK verifier. Its integration with the alert fix is
[#191](https://github.com/samouraiworld/gnomonitoring/pull/191), kept in draft
pending a real Memba session test. The automated fixture tests do not establish
that compatibility. See the [release handoff](monitoring-release-handoff.md).

## Configuration

```yaml
auth_provider: "keycloak"                                       # or "clerk"
keycloak_issuer: "https://auth.kodera.io/realms/samourai-app"   # required in keycloak mode; /admin/* needs it in both
keycloak_allowed_clients: ["gnomonitoring-panel"]               # audience boundary; see below
keycloak_audience: "gnomonitoring-api"                          # required with keycloak_issuer; see below
keycloak_clerk_fallback: true                                   # default true; see below
clerk_secret_key: "sk_live_..."                                 # still needed while the fallback is on
```

The panel is configured separately, at build time (Vite bakes `VITE_*` in — a
`docker compose pull` will **not** pick up a change here, only a rebuild):

```env
VITE_KEYCLOAK_URL=https://auth.kodera.io
VITE_KEYCLOAK_REALM=samourai-app
VITE_KEYCLOAK_CLIENT_ID=gnomonitoring-panel
```

Leaving all three unset builds an unauthenticated panel for use against a
`dev_mode: true` backend.

## When the issuer is unreachable

An unreachable `keycloak_issuer` does not stop the backend. Monitoring,
alerting, the Telegram bots, Prometheus and the public routes start normally.
The backend logs `[auth] ERROR: Keycloak issuer discovery failed` and retries
in the background, from 5 s and doubling up to 5 min between attempts. An
attempt succeeds only when both the OIDC discovery document and the JWKS (at
least one key) are fetched. Until one attempt succeeds:

- `/admin/*` and, with the Clerk fallback off, the general routes answer
  `503` with `Retry-After`, not `401`: the token was never checked.
- With the Clerk fallback on, the general routes answer `503` to a token whose
  `iss` claim names the Keycloak issuer, and hand every other token to Clerk,
  so Clerk callers keep working. The `iss` claim is read without checking the
  signature: it only picks between `503` and Clerk, it authenticates nothing.

Every request to the issuer (discovery and JWKS) times out after 15 s. The log
line `Keycloak issuer discovery succeeded on attempt N` marks the return to
normal. An empty or malformed `keycloak_issuer` (not an `http(s)://host` URL)
in keycloak mode is still a configuration error that stops startup.

## Why the admin role is client-scoped

The `samourai-app` realm is shared by multiple applications. Accepting a
realm-wide `admin` role here would let an unrelated application grant access
to Gnomonitoring. Gnomonitoring's admin role is instead defined on the
`gnomonitoring-panel` client, and `Claims.IsAdmin()` reads only
`resource_access["gnomonitoring-panel"].roles` — a realm role, or another
client's `admin` role, grants nothing here.

To grant it: Keycloak admin console → Clients → `gnomonitoring-panel` → Users in
role, or Users → *user* → Role mapping → **Filter by clients** → Assign role.
The realm-wide role filter is the wrong one.

See the current [Keycloak infrastructure repository](https://github.com/samouraiworld/kodera-keycloak).

## Which clients' tokens are accepted

`samourai-app` is shared by multiple clients, and a token signed by the realm is
valid whichever client obtained it. `keycloak_allowed_clients` is the audience
boundary: the verifier checks the token's `azp` claim (Keycloak sets it to the
client that obtained the token, on every access token) against this list. A
token without `azp` is refused: `aud` names the services a token is meant for,
not the client that obtained it, so it never stands in for `azp`. Keycloak
access tokens normally have `aud: "account"`, which is why go-oidc's own
single-audience check is disabled; `aud` is checked only against
`keycloak_audience`, below.

It defaults to `["gnomonitoring-panel"]` when the key is absent or `[]`, in both
modes: an empty list used to accept every client in the realm. (`[]` is not an
error because earlier versions wrote it back into `config.yaml` on every admin
chain change.) A list holding only blank entries stops startup. `/admin/*` is stricter than the list: it
requires `azp == gnomonitoring-panel`, so a token obtained by any other client
(for example `memba-web`) gets `401` there even when the list allows that client
and its user holds the panel `admin` role. A token obtained by another client
carries the user's panel roles too (Keycloak full scope), so this check is what
keeps a flaw in another app away from `/admin`. Keep it to `["gnomonitoring-panel"]`:
Memba's planned login does not use Keycloak, so `memba-web` does not belong
here. Add another application only after its Keycloak use has been reviewed.

The client-scoped admin role limits what a foreign token can *do*; the allowlist
is what stops it being accepted at all. Both matter.

## Which tokens are accepted

Every Keycloak token, on `/admin/*` and on the general routes, must also pass
these checks:

- **Access tokens only.** The `typ` claim must be `Bearer`. An ID token
  (`typ: ID`) of the panel is signed by the same realm key and carries the same
  `azp` and roles, so without this check it would pass as an access token. A
  token with no `typ` is refused.
- **Asymmetric signatures only.** go-oidc accepts the algorithms the issuer's
  discovery document lists, minus every one that is not asymmetric (RS, ES, PS,
  EdDSA). A token whose header names `none` or an HMAC algorithm (`HS256`, ...)
  is refused before any key lookup, even though a Keycloak realm lists HMAC
  algorithms.
- **Validity window.** `exp` must be in the future and `nbf`, when present, in
  the past (go-oidc allows 5 minutes of clock skew on `nbf`).
- **Audience.** The token's `aud` must include `keycloak_audience` (for
  example `gnomonitoring-api`). `azp` says which client obtained a token, not
  which service it is meant for: without this check, a token the panel obtained
  for another service would open this API, `/admin/*` included.
  `keycloak_audience` is required whenever `keycloak_issuer` is set: startup
  stops without it. Keycloak adds an API
  audience only through an audience mapper on the client: add one on
  `gnomonitoring-panel` (included custom audience `gnomonitoring-api`, access
  token only), check that a fresh panel token carries it, then set the key and
  restart. Set the key before the mapper exists and every Keycloak token gets
  `401`. The audience applies to every client in `keycloak_allowed_clients`:
  each one needs the same mapper.

## ⚠️ Realm prerequisite: `clerk_user_id` must not be user-writable

Because `EffectiveUserID()` treats `clerk_user_id` as the account identity (see
below), **whoever can write that attribute can take over the gnomonitoring rows
of the user it names** — their webhooks, alert contacts and report hours.

The old September instructions described an import profile with
`unmanagedAttributePolicy: ENABLED`. That is historical evidence, not the current
live setting. [Keycloak #61](https://github.com/samouraiworld/kodera-keycloak/pull/61),
merged October 29, sets the import profile to `ADMIN_EDIT` and records GET-only
readbacks on October 15 from production and staging showing `ADMIN_EDIT` already
applied and no explicit declaration of `clerk_user_id` in either user profile.
The recorded attribute counts do not establish that its stored identity values
are correct; #61 explicitly leaves that audit and other sync findings open.

For a future migration or a freshly restored realm, verify the effective user
profile still prevents self-service writes and review any explicit permissions
on `clerk_user_id`. Keep the realm import in
`samouraiworld/kodera-keycloak` aligned with that policy. Editing an import file
does not update an existing live realm. Do not reapply a live setting just
because an old runbook says it is pending, or copy user attributes or tokens into
a PR or chat as evidence.

This cannot be fixed in this repository: the claim arrives inside a validly
signed token, and nothing in that token distinguishes a sync-set value from a
self-set one.

## Panel access is gated twice, and only one gate matters

The panel initializes with `onLoad: 'login-required'`, which proves only that
the visitor belongs to the realm, which is a wider set than "gnomonitoring
admins". Do not treat `registrationAllowed: false` as an authorization boundary:
first-broker-login provisioning has its own realm policy.

So the panel additionally checks `hasAdminRole()` (`panel/src/lib/auth.ts`)
after init and renders an "Access denied" page instead of the app when the token
carries no `admin` role on the panel's own client.

**That check is UX only.** It reads a token the browser already holds and could
be bypassed by anyone willing to edit their own JavaScript. The real boundary is
the backend, which re-derives the same role from the token *it* validates and
answers 403 to every `/admin/*` request from a non-admin regardless. Never move
an authorization decision into the panel on the strength of this gate.

A holder of a valid `samourai-app` token from an allowed client is *authenticated* for
the general routes (`/users`, `/webhooks/*`, `/alert-contacts`, `/usersH`) and
can create rows there under their own user id — those routes are per-user by
design and have never required the admin role, under Clerk or Keycloak. Whether
social-login self-provisioning into `samourai-app` should be allowed at all is a
realm-level decision (`samouraiworld/kodera-keycloak`, first broker login flow), not
something this backend can settle.

## Why there is no database migration

Historical `user_id` values in Postgres (webhooks, alert contacts, report hours)
were written from Clerk's `sub` claim. Preserve those identities during migration.

The realm carries that original value forward as a `clerk_user_id` claim, set on
each migrated user by the Clerk→Keycloak sync and mapped into the token by the
`clerk-user-id` protocol mapper on the `gnomonitoring-panel` client.
`Claims.EffectiveUserID()` returns it in preference to Keycloak's own `sub`, so a
migrated user keeps resolving to the same rows after the cutover. Users created
directly in Keycloak afterwards have no such claim and fall back to `sub` —
correct, since no legacy row references them.

## Dual-accept on the general routes

`/admin/*` is called only by this repo's own panel, which signs in with
Keycloak. It is strict: in both modes it accepts Keycloak tokens only, never
dual-accept.

The general routes — `/webhooks/govdao`, `/webhooks/validator`, `/users`,
`/alert-contacts`, `/usersH` — are also used by Memba's optional account and alerts
with its Clerk sessions. Gnolove's former leaderboard-webhook route was another
caller; it was removed in #236. In `keycloak` mode, these routes try Keycloak
verification first and fall back to Clerk when the token is not a valid Keycloak
one (`dualAccept` in `internal/api/auth.go`). A valid Keycloak token never reaches
the Clerk path.

Set `keycloak_clerk_fallback: false` only after every remaining consumer has
migrated or been retired, and that result has been checked with real sessions.
Memba still needs the bridge at the recorded state above. Keep the existing Clerk
instance key while this path is used; do not generate a replacement to perform a
compatibility test.

## Wallet identity on the user routes (`user_identity`)

`user_identity` says what the general routes key a user's rows by. It is read at
startup only (a reload that changes it is refused).

- `clerk_user_id` (default): everything above applies unchanged.
  `keycloak_user_clients` is ignored.
- `gno_address` (set at the cutover, after the rows were re-keyed to gno
  addresses): the general routes accept only a Keycloak access token that proves
  a wallet, and key rows by the proven address.

With `gno_address`, a request passes, in this order:

1. The Keycloak verifier, with the same discovery, keys and checks as `/admin/*`
   (signature, issuer, expiry, `typ: Bearer`, `aud` contains
   `keycloak_audience`), but with `azp` in `keycloak_user_clients` (default
   `["memba-web"]`) instead of `keycloak_allowed_clients`. A failure gets `401`:
   an ID token, the micro-IdP's own token, a panel token, another client's token,
   a Clerk token (there is no Clerk fallback).
2. The wallet proof guard, `requireWalletProof` in
   `internal/api/walletproof.go`: `idp` must be `adena` and `gno_address` a
   canonical gno address (bech32 prefix `g`, 20 bytes, lower case, equal to its
   own re-encoding). Otherwise `403 {"error":"wallet_proof_required"}`, which
   tells the app to run a wallet login. Neither claim is enough alone: a
   Google session of a user who linked a wallet carries `gno_address`.
3. A per-address rate limit (5 requests per second, burst 20; `429`). A
   per-client-IP limit with the public routes' settings (`rate_limit_*`,
   `trusted_proxy_header`) runs before step 1. Behind a reverse proxy, set
   `trusted_proxy_header` before enabling `gno_address`: without it every
   user shares the proxy's single budget.

The user id is then the proven address, never `sub` or `clerk_user_id`. Every
route that keys rows by a user is in `userRoutePaths` (`internal/api/api.go`)
and goes through this chain; a later route that keys data by a wallet (for
example validator ownership) must call `requireWalletProof` too. Each address
may own at most 10 webhooks (GovDAO and validator together) and 30 alert
contacts (`409` beyond; count and insert run under a per-address lock). All
wallet addresses together may own at most 2,000 webhooks: past that ceiling a
webhook create answers `409 {"error":"global_cap_reached"}` to every address
until rows are deleted. It is a circuit breaker, not fairness: rows do not
expire, so the ceiling, once reached, stays reached. A refusal is logged at most
once a minute and the gauge `gnoland_wallet_webhooks` follows the count (each
wallet webhook create, and every 10 minutes). This repository ships no
Prometheus rules: alert an operator well before 2,000, for example with
`max(gnoland_wallet_webhooks) > 1600` for 15 minutes. The ceiling is checked under the global quota lock, before the quota,
so a refused create spends none.
Creates are also counted, in the append-only table `wallet_create_events`
(one row per webhook or alert contact created; deleting the row does not give
the create back, nor does deleting the account; events older than one hour are
deleted every 10 minutes, in batches of 1,000, and two instances pruning at
once skip each other's rows). Event times and the one-hour window use
PostgreSQL's clock, so several backend instances share one window.
Within one hour, all addresses together may make at most 200 creates and one
address at most 20; past that the create routes answer
`429 {"error":"global_quota_reached"}` or `429 {"error":"address_quota_reached"}`
with `Retry-After: 600`. Count and insert run under a global lock in the same
transaction, after the per-address cap; a create that waits more than 3 seconds
for either lock gets `429 {"error":"quota_busy"}` with `Retry-After: 5`. The
quota bounds what one person with many free wallets can add, and with it how
fast outbound alert work can grow; the per-address share keeps one wallet from
using it up alone. The last 50 of the 200 creates are reserved for established
addresses: those owning an alert contact or enabled webhook that is itself more
than 7 days old (the age of the account does not count, since `POST /users` is
free). Any other address, one whose webhooks are all disabled included, gets
`global_quota_reached` once 150 creates were made in the hour, so a burst of
new wallets (8 suffice to use up the 150) does not use up the hourly quota of
established users. This raises the cost of a lockout, it does not rule it out:
wallets that each spent a create a week ahead can use up the reserved part too,
and the 2,000 webhook ceiling above applies to every address. A refusal at the open part or at the whole
quota is logged (each at most once a minute) so an operator sees it. The quota counts creates only: changing an existing webhook's URL
(`PUT`) is limited by the request rate limit alone.
`POST /users` and `PUT /users` ignore `email` and `name`: a wallet user's row
has neither (`users.email` and `users.nameuser` are nullable since this
version; a non-NULL email stays unique). `PUT /users` also erases an email or
name left on a row re-keyed at the cutover.

In every `user_identity` mode, a new GovDAO webhook receives a sample of the
latest proposal only once it is stored, and only within a sample budget: 3 in a
row per user, then one per 10 minutes, and 20 in a row for all users together,
then one per 30 seconds. Past the budget the webhook is still created (`201`)
and the sample is skipped and logged. The budget is checked before the
proposal lookup (a create past it costs no query), and a token is taken only
once the lookup succeeded. The budget is kept in memory per
process: with several backend instances, each has its own. This keeps create/delete loops from making
the server post to Discord or Slack once per request.

A webhook URL carries its secret token, so logs never show it whole: send
failures log it redacted (`https://discord.com/api/webhooks/<id>/<redacted>`,
`https://hooks.slack.com/services/<team>/<bot>/<redacted>`, any other URL as
its host only; a transport error keeps its cause only when it is a network
error or a timeout). The webhook create and update routes log a database
error by its SQLSTATE, constraint and table only, never its text (a PostgreSQL
error detail can quote the URL), and answer a fixed `Database error`. GORM's
own log of a failed statement shows the SQL with its placeholders, not the
bound values, and the same error summary.

Startup and `-check-config` refuse:

- an unknown `user_identity`;
- `gno_address` without `auth_provider: keycloak`;
- `gno_address` with the Clerk fallback on (absent counts as on: write
  `keycloak_clerk_fallback: false`);
- `keycloak_user_clients` holding only blank entries, or holding
  `gnomonitoring-panel` (in both modes);
- with `gno_address`, a client listed in both `keycloak_allowed_clients` and
  `keycloak_user_clients`.

Realm prerequisites. This backend trusts the realm for what `gno_address`
means: it checks that the session went through Adena (`idp`), not that this
login proved this particular address. So, before `gno_address` is enabled:

- `gno_address` is a user-profile attribute that users cannot edit (edit:
  admin only, not shown on the account console or the review-profile step),
  unmanaged attributes are off, and only the Adena identity provider mapper
  writes it, in sync mode `force` so a relinked wallet replaces it (spec R5,
  tests K-T2, K-T3);
- `idp` comes from a user session note mapper (`identity_provider`), never from
  a user attribute;
- every client in `keycloak_user_clients` has the same audience mapper as the
  panel (`keycloak_audience`, e.g. `gnomonitoring-api`). Without it, every
  user-route request gets `401`;
- the user clients get no `offline_access` (spec R23), no token exchange and no
  impersonation, and only realm administrators can change their mappers and
  client scopes: any of these can mint a token whose `idp` and `gno_address`
  no wallet login of that session produced.

If any of these does not hold, a user who logs in with their own wallet could
present another address and reach its alerts.

Rollback: set `user_identity: clerk_user_id` (and the fallback back on if
needed), restart, and reverse the cutover's re-keying.

## CORS

`allow_origin` is a comma-separated list of exact origins (scheme, host and
port, no path; a trailing `/` is dropped). `Access-Control-Allow-Origin` is sent
only when the request's `Origin` equals one of them, also when only one origin
is configured: a request from any other site gets no allow header, and the
browser blocks it. Every response carries `Vary: Origin`. `"*"` sends
`Access-Control-Allow-Origin: *`; it is accepted only with `dev_mode: true` (dev
chain), and startup refuses it otherwise.

There is no `Access-Control-Allow-Credentials` and no cookie: credentials
travel only in the `Authorization` header, which a cross-site form or image
cannot set, so CSRF does not apply. A future cookie-based session would need a
new CSRF review.

Production must list every browser origin that calls the API: the panel and
Memba (`https://memba.club`, and any other Memba origin still served).

## Config reload

`POST /admin/config/reload` runs the same checks and defaults as startup and
refuses a file that changes `dev_mode`, `auth_provider`, `keycloak_issuer`,
`keycloak_allowed_clients`, `keycloak_audience`, `keycloak_clerk_fallback` or
`clerk_secret_key`: the auth middlewares are built once at startup, so those
keys need a restart.

## Checking a config before a deploy

Startup stops (`log.Fatalf`) on an invalid authentication or CORS setting: a
`"*"` in `allow_origin` outside `dev_mode`, a non-https `keycloak_issuer`,
`dev_mode: true` next to a `clerk_secret_key` or a `keycloak_issuer`, and so on.
To find out before a deploy, run the image you are about to deploy against the
exact production `config.yaml`:

```sh
docker run --rm -v /path/to/config.yaml:/app/config.yaml:ro <image> -check-config
```

`-check-config` runs the configuration checks of startup only, and exits `0`
when they pass, `1` with the reason otherwise. It opens no database and makes
no network request, so it proves neither that the database is reachable nor
that the issuer serves its keys, nor that `keycloak_audience` matches what the
realm puts in tokens. Read its `Allowed CORS origins` line too: it must list
the panel and memba origins.

Pass flags only after the image name, as above. The image's entrypoint is
`./server`, so a compose `command:` that starts with `./server` makes it a
positional argument, and every flag after it is ignored: `-check-config` would
then start the full server.

## Rollback

For the verifier/alert release, restore the previously recorded backend image
and preserve the deployed authentication configuration. See the
[backend release and return procedure](monitoring-release-handoff.md).

Reversing an identity-provider migration is a different operation. Setting
`auth_provider: "clerk"` makes the general routes reject Keycloak tokens; the
panel keeps working on `/admin/*` as long as `keycloak_issuer` stays set. Any
planned provider reversal must keep the client-scoped authorization boundary.
A backend image rollback does not itself require an identity-provider change.
A rollback to an image older than the Keycloak-only `/admin/*` change puts
`/admin/*` back on Clerk in `clerk` mode.
