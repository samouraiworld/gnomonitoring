# Local dev chain (end-to-end testing)

gnomonitoring keeps no devnet of its own. Its local end-to-end stack runs the
single Samourai devnet from
[gno-validator-tools](https://github.com/samouraiworld/gno-validator-tools)
(`devnet/`): a Docker-based 3-validator Gno.land chain (chain id `dev`) with
tx-indexer and gnoweb. This repository keeps only the gnomonitoring side:

| Path | What it is |
|------|------------|
| [`compose_dev_chain.yml`](../compose_dev_chain.yml) | the stack: devnet validators + tx-indexer + gnoweb + Postgres + backend |
| [`Makefile`](../Makefile) | `dev-up`, `dev-down`, `dev-logs` and the gnomonitoring scenarios |
| [`scripts/dev-chain/dev-chain-reset.sh`](../scripts/dev-chain/dev-chain-reset.sh) | one-shot reset to block 0 run by the stack at every start |
| [`scripts/dev-chain/scenario-govdao-dead-chain.sh`](../scripts/dev-chain/scenario-govdao-dead-chain.sh) | GovDAO delay incident of 2026-11-09, self-asserting |
| [`scripts/dev-chain/scenario-halt.sh`](../scripts/dev-chain/scenario-halt.sh) | GovDAO-voted chain halt notices, self-asserting |

The devnet is found through `DEVNET_DIR`, by default
`../gno-validator-tools/devnet` (a gno-validator-tools clone next to this
one). What gnomonitoring relies on there is listed in the devnet README,
section "Used by gnomonitoring"; it needs gno-validator-tools main at
`098b645` or later (`make dev-up` refuses an older devnet).

The shell examples below use `$DEVNET_DIR`; set it once in your shell
(`export DEVNET_DIR=../gno-validator-tools/devnet`), since the Makefile cannot
export it to your terminal.

## One-time setup

```bash
git clone https://github.com/samouraiworld/gno-validator-tools ../gno-validator-tools
# Builds the images from a gno clone, generates keys and genesis.
GNO_REPO_PATH=/path/to/gno make -C ../gno-validator-tools/devnet full-reinit
make -C ../gno-validator-tools/devnet down   # full-reinit leaves the plain devnet running

cp .env.example .env                                   # POSTGRES_PASSWORD
cp backend/config_dev_chain.yaml.template backend/config_dev_chain.yaml
# database.password defaults to "changeme", matching .env.example
```

Nothing generated is committed in either repository: keys, genesis, `.env`
and the `.gnokey-dev/` keybase stay in the devnet directory, gitignored.

A checkout that ran the former in-repo devnet still holds its generated files
in `gnoland-test/` (keys included, owned by the container user). It is
gitignored; delete it once you use this stack (`rm -rf gnoland-test`).

To use another devnet checkout, pass `DEVNET_DIR` to every command:
`make dev-up DEVNET_DIR=/path/to/gno-validator-tools/devnet`.

## Running the stack

```bash
make dev-up     # down, reset to block 0, then up --build
make dev-logs   # follow the backend
make dev-down   # stop everything (the Postgres volume is kept)
```

`make dev-up` tears the stack down first, then the one-shot `chain-reset`
service (`dev-chain-reset.sh`) wipes every node's `config`/`db`/`wal`, resets
`priv_validator_state.json`, removes tmkms consensus state and snapshots of
the old chain, and purges the `dev` chain rows from the database. Webhooks,
alert contacts and Telegram subscriptions are kept. The tx-indexer keeps its
data in memory, so it follows the chain back to block 0.

The stack signs locally (no tmkms). After a reset, `chain-reset` writes
`local` to `$DEVNET_DIR/.signer-mode`, so the devnet's own `make up TMKMS=1`
refuses to switch that chain to tmkms. When a devnet started with
`make up TMKMS=1` is still running, `chain-reset` refuses to start the stack
against it: run `make dev-up` (which stops it first) or `make down` in the
devnet directory.

Startup is ordered: the backend, tx-indexer and gnoweb wait until the
`validator` healthcheck sees the RPC answer with at least one block. Starting
the backend any earlier leaves its validator map empty (no participation
ingested until the 5-minute refresh) and fires a spurious RPC-outage alert.

The backend reaches the devnet by service name (`http://validator:26657`,
`http://tx-indexer:8546`, `http://gnoweb:8888`); from the host, the ports are
published on `127.0.0.1` (RPC `26658`, GraphQL `8546`, gnoweb `8890`).

Stop the local production stack first (`docker compose -f
docker-compose-prod.yml down`): both use the same Postgres container and volume
(`gnomonitoring-postgres`, `gnomonitoring_pgdata`).

### Plain `docker compose`

The Makefile targets are thin wrappers. Without them, pass both env files on
every command: compose interpolates `${POSTGRES_PASSWORD}` (this repository's
`.env`) and `${DOCKER_USER}` / `${GNO_IMAGE}` (the devnet `.env`) before
reading any service `env_file`. Without the devnet `.env` it would silently
fall back to `1000:1000` / `gno-validator:local`, so `chain-reset` refuses to
start on a mismatch.

```bash
# DEVNET_DIR must be exported: compose reads it for the bind mounts and
# env_file, the --env-file flag only feeds interpolation.
export DEVNET_DIR=../gno-validator-tools/devnet
docker compose -f compose_dev_chain.yml --env-file .env --env-file "$DEVNET_DIR/.env" --profile phase2 down --remove-orphans
docker compose -f compose_dev_chain.yml --env-file .env --env-file "$DEVNET_DIR/.env" up -d --build
```

| Stack state before `up -d`               | Result                                                        |
|------------------------------------------|---------------------------------------------------------------|
| Never started, or all validators stopped | Chain reset to block 0 and `dev` DB rows purged, then started |
| Any validator running                    | Nothing is wiped: `chain-reset` sees a live validator and skips |

### Backend on the host instead

To run the backend with `go run` / `go test` against the plain devnet
(`make -C $DEVNET_DIR up`), copy the `chains.local` entry from
`$DEVNET_DIR/config.devnet.yaml.example` into the `chains:` section of
`backend/config.yaml`.

## Scenarios

Two families of scenarios run on this stack, both against a fresh chain
(`make dev-up` first):

- **gnomonitoring scenarios**, in this repository, self-asserting (print
  `PASS`, or `FAIL` and exit non-zero):

  | Target | What it checks |
  |--------|----------------|
  | `make scenario-govdao-dead-chain` | a second enabled chain with hanging RPCs does not delay dev's GovDAO ACCEPTED notice |
  | `make scenario-halt` | a GovDAO-voted chain halt sends HALT_SCHEDULED, both reminders and HALT_RESUMED, once each, in order |

- **devnet scenarios**, in the devnet Makefile (`make -C $DEVNET_DIR help`):
  validator onboarding via GovDAO (`scenario1`), validator downtime
  (`scenario2`), chain stagnation (`scenario3`), total RPC outage
  (`scenario4`), a GovDAO proposal voted NO (`scenario5`), alert resend dedup
  (`scenario-mute`). They drive the same containers, because the stack and
  the devnet share the `gnoland-test` compose project. Their assertions are
  in the devnet README.

`scenario-govdao-dead-chain` runs the devnet's `scenario1-propose` and
`scenario1-execute` through `make -C "$DEVNET_DIR"`.

### gno versions

The scenarios need different gno versions, so the devnet images are chosen
per run, both from the same gno source (`GNO_IMAGE=... GNO_CONTRIBS_IMAGE=...
make -C $DEVNET_DIR full-reinit`, then `make dev-up`):

| Scenario | gno image |
|----------|-----------|
| `scenario-govdao-dead-chain`, devnet `scenario1`, `scenario5` | older than v1.8.0: they call `gno.land/r/gov/dao/v3/init`, removed in v1.8.0 |
| `scenario-halt` | v1.8.0 or later: it uses `r/sys/params.NewSetHaltRequest` |

The scenarios sign transactions with the host `gnokey`, which must be built
from the same gno version as the chain image; a mismatch fails with
`signature verification failed`.

### Rules while the stack runs

- **Reset with `make dev-up`, never the devnet's `make reinit` /
  `make full-reinit`**: those restart the chain from the devnet's own
  `docker-compose.yml`, without the healthcheck ordering and without
  recreating the backend, so the backend ingests nothing. `full-reinit` is
  still the way to regenerate keys or change the image: run `make dev-up`
  after it.
- Do not run `make dev-up` while a scenario is in progress: it restarts the
  whole stack and the scenario's next transaction fails with
  `connection reset by peer`.
- The `Found orphan containers (gnomonitoring-backend, ...)` warning printed by
  devnet scenarios is expected: those services are defined in
  `compose_dev_chain.yml`, not in the devnet compose file.
