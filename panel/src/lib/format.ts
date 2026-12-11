import { formatDistanceToNow, format } from 'date-fns'

/** Format ISO date string to relative time (e.g., "3 minutes ago") */
export function timeAgo(iso: string): string {
  try {
    return formatDistanceToNow(new Date(iso), { addSuffix: true })
  } catch {
    return iso
  }
}

/** Format ISO date string to human-readable format */
export function formatDate(iso: string, fmt = 'MMM d, yyyy HH:mm'): string {
  try {
    return format(new Date(iso), fmt)
  } catch {
    return iso
  }
}

/** Truncate a validator address: g1abcd...wxyz */
export function truncateAddr(addr: string, chars = 6): string {
  if (addr.length <= chars * 2 + 3) return addr
  return `${addr.slice(0, chars)}...${addr.slice(-chars)}`
}

/** Copy text to clipboard with fallback */
export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    return false
  }
}

/** Format a threshold key into a nice label: "warning_threshold" → "Warning Threshold" */
export function formatThresholdLabel(key: string): string {
  return key
    .split('_')
    .map(w => w.charAt(0).toUpperCase() + w.slice(1))
    .join(' ')
}

/** Get the unit suffix for a threshold key */
export function getThresholdUnit(key: string): string {
  // Specific keys first: the generic suffix rules below do not cover them.
  if (key === 'latency_alert_min_lag_ms') return 'ms'
  if (key === 'latency_alert_peer_factor') return 'x peers'
  if (key === 'bft_alert_window_blocks') return 'blocks'
  if (key === 'bft_alert_warning_losses') return 'validators'
  if (key.endsWith('_margin_pct')) return '% VP'
  if (key.includes('minutes')) return 'min'
  if (key.includes('seconds')) return 'sec'
  if (key.includes('hours')) return 'h'
  if (key.includes('days')) return 'days'
  if (key.includes('threshold')) return 'blocks'
  return ''
}

/** Get level badge CSS class */
export function levelBadgeClass(level: string): string {
  switch (level.toUpperCase()) {
    case 'CRITICAL': return 'badge-critical'
    case 'WARNING': return 'badge-warn'
    case 'RESOLVED': return 'badge-ok'
    case 'MUTED': return 'badge-muted'
    case 'INFO': return 'badge-info'
    case 'LATENCY': return 'badge-warn'
    case 'LATENCY_RESOLVED': return 'badge-ok'
    case 'BFT_CRITICAL': return 'badge-critical'
    case 'BFT_WARNING': return 'badge-warn'
    case 'BFT_RESOLVED': return 'badge-ok'
    default: return 'badge-muted'
  }
}

const compactFormat = new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 })

/** Compact large counts: 1234567 → "1.2M" */
export function formatCompact(n: number): string {
  return compactFormat.format(n)
}

/** ugnot → GNOT with up to 6 decimals: 1500000 → "1.5 GNOT" */
export function formatUgnot(ugnot: number): string {
  const gnot = ugnot / 1_000_000
  return `${gnot.toLocaleString('en-US', { maximumFractionDigits: 6 })} GNOT`
}

/** Signed byte delta: 2048 → "+2.0 KiB", -512 → "-512 B" */
export function formatBytesDelta(bytes: number): string {
  const sign = bytes > 0 ? '+' : bytes < 0 ? '-' : ''
  const abs = Math.abs(bytes)
  if (abs < 1024) return `${sign}${abs} B`
  if (abs < 1024 * 1024) return `${sign}${(abs / 1024).toFixed(1)} KiB`
  return `${sign}${(abs / (1024 * 1024)).toFixed(1)} MiB`
}

/** Ratio 0..1 to a percent string; "—" when null (no calls). */
export function formatRate(rate: number | null): string {
  return rate == null ? '—' : `${(rate * 100).toFixed(1)}%`
}

/** ISO date to "2026-12-11 14:05 UTC" (realm usage days are UTC days). */
export function formatUtc(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return `${d.toISOString().slice(0, 16).replace('T', ' ')} UTC`
}
