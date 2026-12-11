/* ═══════════════════════════════════════════════════════════════════
   TypeScript interfaces — exact match to Go backend structs
   Source: internal/api/api_realm_usage.go, docs/api-realm-usage.md
   ═══════════════════════════════════════════════════════════════════ */

export const REALM_PERIODS = ['24h', '7d', '30d'] as const
export type RealmPeriod = (typeof REALM_PERIODS)[number]

/** Server-side sort keys of GET /api/realms/top (largest first). */
export const REALM_SORTS = ['calls', 'failures', 'callers', 'gas', 'fees', 'storage'] as const
export type RealmSort = (typeof REALM_SORTS)[number]

// ── Coverage: which part of the window is actually counted ───────
export interface RealmCoverage {
  enabled: boolean
  first_enabled_at: string | null
  disabled_at?: string | null
  starts_after_window: boolean
  ends_before_window: boolean
  partial_days: string[] | null
  unrolled_days: string[] | null
  daily_as_of: string | null
  pending_heights: number
}

export interface RealmWindow {
  chain_id: string
  period: RealmPeriod
  from: string
  to: string
  source: 'raw' | 'daily'
  coverage: RealmCoverage
}

// ── Totals of one realm, or of the whole chain ───────────────────
export interface RealmTotals {
  pkg_path?: string
  calls: number
  calls_failed: number
  failure_rate: number | null
  distinct_callers: number
  gas_used: number
  gas_estimated: number
  gas_is_estimated: boolean
  fees_ugnot: number
  storage_bytes_delta: number
  deposit_delta_ugnot: number
  indirect_writes: number
}

/** A section read from the raw rows only, clamped to the raw retention. */
export interface RealmRawSection {
  since: string
  retention_limited: boolean
}

export interface RealmTopResponse extends RealmWindow {
  sort: RealmSort
  limit: number
  realms: RealmTotals[]
}

export interface RealmPoint {
  bucket: string
  calls: number
  calls_failed: number
  gas_used: number
  gas_estimated: number
  fees_ugnot: number
  storage_bytes_delta: number
}

export interface RealmFunc {
  func: string
  calls: number
  failures: number
}

export interface RealmErrorKind {
  error_kind: string
  count: number
}

export interface RealmDetailResponse extends RealmWindow {
  totals: RealmTotals
  series_bucket: 'hour' | 'day'
  series: RealmPoint[] | null
  top_functions: RealmFunc[] | null
  top_error_kinds: RealmRawSection & { kinds: RealmErrorKind[] | null }
}

export interface RealmPackage {
  pkg_path: string
  kind: 'r' | 'p' | string
  status: 'submitted' | 'enabled' | 'rejected' | string
  submitted_height: number | null
  enabled_height: number | null
  rejected_height: number | null
  file_count: number
  source_bytes: number
}

export interface RealmPackagesResponse {
  chain_id: string
  since: number
  limit: number
  coverage: RealmCoverage
  packages: RealmPackage[] | null
}

export interface RealmSummaryResponse extends RealmWindow {
  totals: RealmTotals
  active_realms: number
  transactions: RealmRawSection & {
    txs: number
    txs_failed: number
    tx_failure_rate: number | null
  }
}

/** Admin only: GET /admin/realms/callers. */
export interface RealmCallersResponse extends RealmWindow {
  pkg_path?: string
  limit: number
  callers: { caller: string; calls: number }[] | null
}
