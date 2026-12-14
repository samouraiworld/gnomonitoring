# Realm usage API

Read-only endpoints over the realm usage tables. Realm usage is collected only
for a chain whose admin config key `realm_usage_enabled.<chain_id>` is `true`,
and only from the height it was turned on (no history import). An admin sets
the flag from the panel (`Realm Usage` page, "Collection" switch of the
selected chain) or with `PUT /admin/config/thresholds`. Turning it off keeps
the stored data; turning it on again later leaves a gap.

The results of each block's transactions come from the node's
`/block_results`. When that call fails for a height, they come from the
chain's tx-indexer instead (its `graphqls` endpoints): one query for that
height, accepted only if it holds exactly the block's transactions. A height
neither source answers stays pending and is retried by the hourly repair. The
answers below are the same whatever the source; the raw rows record theirs
(`source`: `node` or `indexer`) for operators, and no route exposes it.

| Route | Access |
| --- | --- |
| `GET /api/realms/top` | public, rate-limited per IP |
| `GET /api/realms/realm` | public, rate-limited per IP |
| `GET /api/realms/packages` | public, rate-limited per IP |
| `GET /api/realms/summary` | public, rate-limited per IP |
| `GET /admin/realms/callers` | admin (same authentication as every `/admin/*` route) |

The public routes return counts only. Caller addresses and package creators
never appear in a public answer; the per-address list is only in
`/admin/realms/callers`. A package path is the package's on-chain name and is
returned as is, including a path under an address namespace
(`gno.land/r/g1.../x`).

## Common parameters

- `chain`: a configured chain id. Absent means the default chain; an unknown
  chain is a `400`.
- `period`: `24h`, `7d` (default) or `30d`. Anything else is a `400`.
  - `24h` is a rolling window ending now, read from the raw tables (real time).
  - `7d` and `30d` are whole UTC days, today included, read from the daily
    tables. The hourly rollup refreshes the rows of today and yesterday, so
    the last hour may be missing.
- `limit`: an integer within the bounds of each route; outside them is a `400`.

A period longer than the retention of the tables behind the main figures
(`realm_usage_retention_daily_days`, `realm_usage_retention_detail_days`) is
refused with a `400` rather than answered short. Sections read from the raw
rows only (error kinds, transaction counts) are clamped to the raw retention
(`realm_usage_retention_raw_days`, default 7 days) and say so with `since`
and `retention_limited: true`.

The check uses the retention settings in force. After a retention is raised,
days pruned under the old setting stay missing until the window moves past
them.

All the figures of one answer come from one database snapshot.

Public requests share a small pool of slots (4 at a time). Each request has
10 seconds in all, waiting for a slot and querying included; past that, or on
a database error, it gets a `503`. Answers carry `Cache-Control: no-store`.

## Common answer fields

Every period-based answer starts with:

```json
{
  "chain_id": "gnoland-1",
  "period": "7d",
  "from": "2026-12-05T00:00:00Z",
  "to": "2026-12-11T12:00:00Z",
  "source": "daily",
  "coverage": {
    "enabled": true,
    "first_enabled_at": "2026-12-09T12:00:00Z",
    "starts_after_window": true,
    "ends_before_window": false,
    "partial_days": ["2026-12-09"],
    "unrolled_days": [],
    "daily_as_of": "2026-12-11T11:05:00Z",
    "pending_heights": 0
  }
}
```

- `source`: `raw` for `24h`, `daily` otherwise.
- `coverage.starts_after_window`: counting started after `from`, so the window
  is only partly covered.
- `coverage.ends_before_window`: counting is off since before `to`
  (`disabled_at`), so the end of the window is not covered.
- `coverage.partial_days`: UTC days of the window with blocks never counted
  (counting off for part of the day, heights dropped).
- `coverage.unrolled_days`: UTC days of the window with stored blocks but no
  hourly rollup yet: no daily figures for them so far.
- `coverage.daily_as_of`: the oldest last rollup of the window days still
  changing (a day is rolled up again every hour until 2 hours after its end).
  Their daily figures miss the blocks stored since about that time (the
  timestamp is taken when the rollup ends, seconds after it read the rows). `null` when no
  day is still changing, or when one has never been rolled up (it is then in
  `unrolled_days`).
- `coverage.pending_heights`: heights of the window not fetched yet: exact for
  `24h`, as of the last hourly rollup for `7d` and `30d`.

Realm totals use these fields:

| Field | Meaning |
| --- | --- |
| `calls`, `calls_failed` | `MsgCall` and `MsgRun` messages, and the failed ones |
| `failure_rate` | `calls_failed / calls`, `null` without calls |
| `distinct_callers` | distinct caller accounts (a count, never the addresses) |
| `gas_used`, `fees_ugnot` | gas and ugnot fees attributed to the realm |
| `gas_estimated`, `gas_is_estimated` | part of `gas_used` split evenly between the messages of multi-message transactions (the chain does not report per-message gas), and whether that part is non-zero |
| `storage_bytes_delta`, `deposit_delta_ugnot` | storage growth in bytes and deposit locked (negative when freed) |
| `indirect_writes` | storage changes made through another realm or a `MsgRun` |

The pseudo-realm `run` collects `MsgRun` messages.

## `GET /api/realms/top`

`?chain=&period=&sort=&limit=`

- `sort`: `calls` (default), `gas`, `fees`, `callers`, `storage`, `failures`.
  Largest first, ties by path.
- `limit`: 1 to 100, default 20.

Answer: the common fields, `sort`, `limit`, and `realms`, an array of realm
totals with `pkg_path`.

## `GET /api/realms/realm`

`?chain=&path=&period=`

- `path` (required): a package path such as `gno.land/r/demo/boards`, or `run`.
  Letters, digits and `. _ - /` only, at most 512 bytes.

Answer: the common fields and

- `totals`: realm totals; zero when the realm has no activity in the window;
- `series_bucket` (`hour` for `24h`, `day` otherwise) and `series`: one point
  per bucket with activity, in UTC (a `24h` series can hold 25 hours, the
  first and last partial) (`bucket`, `calls`, `calls_failed`, `gas_used`,
  `gas_estimated`, `fees_ugnot`, `storage_bytes_delta`);
- `top_functions`: up to 10 `{func, calls, failures}`;
- `top_error_kinds`: `{since, retention_limited, kinds}`, up to 10
  `{error_kind, count}` from the raw rows.

## `GET /api/realms/packages`

`?chain=&since=&limit=`

- `since`: a block height (default 0); lists packages whose latest change
  (submitted, enabled or rejected) is at or after it, latest first. There is
  no cursor: to read past `limit`, raise `limit` or `since`.
- `limit`: 1 to 200, default 50.

Answer: `chain_id`, `since`, `limit`, `coverage`, and `packages`: `pkg_path`,
`kind` (`r` or `p`), `status` (`submitted`, `enabled` or `rejected`),
`submitted_height`, `enabled_height`, `rejected_height`, `file_count`,
`source_bytes`. Only packages seen since realm usage was turned on are listed.

## `GET /api/realms/summary`

`?chain=&period=`

Answer: the common fields and

- `totals`: chain totals (same fields, no `pkg_path`); `distinct_callers`
  counts each account once across realms; gas and fees cover messages
  attributed to a realm or package (bank sends are not included);
- `active_realms`: realms and packages with activity, `run` excluded;
- `transactions`: `{since, retention_limited, txs, txs_failed,
  tx_failure_rate}` from the raw rows, every transaction (bank sends
  included). Read live: for `7d` and `30d` it can be up to an hour ahead of
  the totals, which come from the hourly rollup (the same holds for
  `top_error_kinds`).

## `GET /admin/realms/callers`

`?chain=&path=&period=&limit=`

- `path` (optional): one realm; absent means every realm.
- `limit`: 1 to 100, default 20.

Answer: the common fields, `pkg_path`, `limit`, and `callers`: `{caller,
calls}`, most calls first. Without a valid admin token the route answers
`401` (no or invalid token) or `403` (not an admin), like every `/admin/*`
route.
