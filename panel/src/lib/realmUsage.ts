import { formatUtc } from './format'
import type { RealmCoverage, RealmDetailResponse, RealmPoint } from '../types/realmUsage'

/** Admin config key of the per-chain realm usage flag; a missing key means off. */
export function realmUsageFlagKey(chain: string): string {
  return `realm_usage_enabled.${chain}`
}

// The values Go's strconv.ParseBool reads as true: the backend parses the
// flag with it, so the panel must agree on what "on" means.
const TRUE_VALUES = new Set(['1', 't', 'T', 'TRUE', 'true', 'True'])

/** Whether a stored flag value turns realm usage on, as the backend reads it. */
export function realmUsageFlagOn(value: string | undefined): boolean {
  return value != null && TRUE_VALUES.has(value.trim())
}

export interface CoverageNote {
  level: 'off' | 'warn' | 'info'
  text: string
}

/**
 * Turns an answer's `coverage` into plain sentences, so the page never shows a
 * figure as complete when part of the window was not counted.
 * `window` is absent for answers without a period (packages).
 */
export function coverageNotes(
  chain: string,
  c: RealmCoverage,
  window?: { from: string; source: 'raw' | 'daily' },
): CoverageNote[] {
  const notes: CoverageNote[] = []
  if (!c.enabled && !c.first_enabled_at) {
    notes.push({
      level: 'off',
      text: `Realm usage is not collected for ${chain}. Turn it on with the "Collection" switch above (admin config key ${realmUsageFlagKey(chain)}): counting starts from the current height, with no history import.`,
    })
    return notes
  }
  if (!c.enabled) {
    notes.push({
      level: 'warn',
      text: `Counting is off for ${chain}${c.disabled_at ? ` since ${formatUtc(c.disabled_at)}` : ''}: later blocks are not counted.`,
    })
  }
  if (c.starts_after_window && c.first_enabled_at) {
    notes.push({
      level: 'warn',
      text: `Counting started ${formatUtc(c.first_enabled_at)}${window ? `, after the window start (${formatUtc(window.from)})` : ''}: the window is only partly covered.`,
    })
  }
  if (c.ends_before_window) {
    notes.push({ level: 'warn', text: 'Counting stopped before the window end: the end of the window is not covered.' })
  }
  if (c.partial_days && c.partial_days.length > 0) {
    notes.push({
      level: 'warn',
      text: `Partial days, with blocks never counted: ${c.partial_days.join(', ')} (UTC).`,
    })
  }
  // The rollup only feeds daily answers: a 24h answer reads the raw rows.
  const daily = window?.source !== 'raw'
  if (daily && c.unrolled_days && c.unrolled_days.length > 0) {
    notes.push({
      level: 'info',
      text: `Not rolled up yet, so no daily figures so far: ${c.unrolled_days.join(', ')} (UTC).`,
    })
  }
  if (daily && c.daily_as_of) {
    notes.push({
      level: 'info',
      text: `Daily figures of the latest days are as of ${formatUtc(c.daily_as_of)}: blocks stored since then are not in them yet (hourly rollup).`,
    })
  }
  if (c.pending_heights > 0) {
    notes.push({
      level: 'info',
      text: `${c.pending_heights.toLocaleString()} heights of the window not fetched yet${window?.source === 'daily' ? ' (as of the last hourly rollup)' : ''}.`,
    })
  }
  return notes
}


export interface TrendBucket {
  /** Bucket start, ISO in UTC. */
  bucket: string
  /** The series point; zeros when the bucket was counted but had no activity. */
  point: RealmPoint
  /** False when counting was off for the whole bucket: no figure to show. */
  counted: boolean
}

const HOUR_MS = 3_600_000
const DAY_MS = 24 * HOUR_MS

/**
 * Expands the API series (only buckets with activity) to every bucket of the
 * window, so a quiet day reads as zero and a day before counting started reads
 * as "not counted" instead of zero.
 */
export function buildTrend(d: RealmDetailResponse): TrendBucket[] {
  const step = d.series_bucket === 'hour' ? HOUR_MS : DAY_MS
  const from = Date.parse(d.from)
  const to = Date.parse(d.to)
  if (Number.isNaN(from) || Number.isNaN(to) || to < from) return []

  const byBucket = new Map<number, RealmPoint>()
  for (const p of d.series ?? []) byBucket.set(Math.floor(Date.parse(p.bucket) / step) * step, p)

  const enabledAt = d.coverage.first_enabled_at ? Date.parse(d.coverage.first_enabled_at) : null
  const disabledAt = d.coverage.disabled_at ? Date.parse(d.coverage.disabled_at) : null

  const out: TrendBucket[] = []
  for (let t = Math.floor(from / step) * step; t <= to; t += step) {
    const p = byBucket.get(t)
    let counted = true
    if (enabledAt == null) counted = false
    else if (t + step <= enabledAt) counted = false
    else if (disabledAt != null && t >= disabledAt) counted = false
    out.push({
      bucket: new Date(t).toISOString(),
      point: p ?? {
        bucket: new Date(t).toISOString(),
        calls: 0,
        calls_failed: 0,
        gas_used: 0,
        gas_estimated: 0,
        fees_ugnot: 0,
        storage_bytes_delta: 0,
      },
      // A bucket with stored activity was counted, whatever the flags say.
      counted: counted || p != null,
    })
  }
  return out
}
