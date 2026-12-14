import { useState, useEffect, useCallback, useRef } from 'react'
import { useSearchParams } from 'react-router-dom'
import { api, ApiError } from '../lib/api'
import { useAutoRefresh } from '../hooks/useAutoRefresh'
import { formatCompact, formatUgnot, formatBytesDelta, formatRate, formatUtc, truncateAddr, copyToClipboard } from '../lib/format'
import { useToast } from '../hooks/useToast'
import { coverageNotes, buildTrend, realmUsageFlagKey, realmUsageFlagOn } from '../lib/realmUsage'
import RealmCoverage from '../components/RealmCoverage'
import RealmTrend from '../components/RealmTrend'
import HeaderTip from '../components/HeaderTip'
import { ConfirmModal } from '../components/ConfirmModal'
import type { ApiStatus, ChainInfo } from '../types/api'
import {
  REALM_PERIODS,
  REALM_SORTS,
  type RealmPeriod,
  type RealmSort,
  type RealmTotals,
  type RealmTopResponse,
  type RealmSummaryResponse,
  type RealmPackagesResponse,
  type RealmDetailResponse,
  type RealmCallersResponse,
} from '../types/realmUsage'

const PERIOD_LABELS: Record<RealmPeriod, string> = {
  '24h': 'Last 24h (live)',
  '7d': 'Last 7 days',
  '30d': 'Last 30 days',
}

const REFRESH_MS = 30_000

const STATUS_BADGE: Record<string, string> = {
  enabled: 'badge-ok',
  submitted: 'badge-info',
  rejected: 'badge-critical',
}

const GAS_ESTIMATE_TIP =
  'Part of this gas comes from multi-message transactions: the chain reports gas per transaction only, so it is split evenly between the messages (estimate).'

function errorText(err: unknown): string {
  if (err instanceof ApiError) return `${err.status}: ${err.message.trim()}`
  return err instanceof Error ? err.message : String(err)
}

function realmLabel(path: string): string {
  return path === 'run' ? 'run (MsgRun)' : path
}

/** Gas figure with a "≈" mark and an explanation when part of it is estimated (D6). */
function Gas({ t }: { t: Pick<RealmTotals, 'gas_used' | 'gas_estimated' | 'gas_is_estimated'> }) {
  if (!t.gas_is_estimated) return <>{formatCompact(t.gas_used)}</>
  return (
    <span title={`${GAS_ESTIMATE_TIP} Estimated part: ${t.gas_estimated.toLocaleString()} of ${t.gas_used.toLocaleString()}.`}>
      ≈ {formatCompact(t.gas_used)}
    </span>
  )
}

function Stat({ label, value, sub }: { label: string; value: React.ReactNode; sub?: React.ReactNode }) {
  return (
    <div className="card">
      <div className="stat-label">{label}</div>
      <div className="stat-value">{value}</div>
      {sub && <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: 4 }}>{sub}</div>}
    </div>
  )
}

function ErrorCard({ text }: { text: string }) {
  return (
    <div className="card" style={{ marginBottom: 20, borderColor: 'var(--status-critical)', color: 'var(--status-critical)', fontSize: 13 }}>
      ✕ {text}
    </div>
  )
}

function Empty({ title, text }: { title: string; text?: string }) {
  return (
    <div className="empty-state">
      <div className="empty-state-title">{title}</div>
      {text && <div className="empty-state-text">{text}</div>}
    </div>
  )
}

export default function RealmUsage() {
  const [params, setParams] = useSearchParams()
  const [chains, setChains] = useState<ChainInfo[]>([])
  const chain = params.get('chain') ?? ''
  const periodParam = params.get('period') as RealmPeriod | null
  const period: RealmPeriod = periodParam && REALM_PERIODS.includes(periodParam) ? periodParam : '7d'
  const realm = params.get('realm')
  const sortParam = params.get('sort') as RealmSort | null
  const sort: RealmSort = sortParam && REALM_SORTS.includes(sortParam) ? sortParam : 'calls'

  const update = useCallback(
    (changes: Record<string, string | null>) => {
      setParams(prev => {
        const next = new URLSearchParams(prev)
        for (const [k, v] of Object.entries(changes)) {
          if (v == null) next.delete(k)
          else next.set(k, v)
        }
        return next
      })
    },
    [setParams],
  )

  useEffect(() => {
    api.get<ChainInfo[]>('/admin/chains')
      .then(data => {
        setChains(data)
        if (!chain && data.length > 0) update({ chain: data[0].id })
      })
      .catch(() => {})
    // Only on mount: the chain then lives in the URL.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // Per-chain collection flag, stored in the admin config like the Reports
  // toggle. null until read; the switch stays hidden until then.
  const [flags, setFlags] = useState<Record<string, string> | null>(null)
  const [flagsError, setFlagsError] = useState<string | null>(null)
  const [confirmFlag, setConfirmFlag] = useState(false)
  const [toggling, setToggling] = useState(false)
  // Bumped after a flag change, so the data below is read again.
  const [revision, setRevision] = useState(0)
  const toast = useToast()

  const fetchFlags = useCallback(() => {
    api.get<Record<string, string>>('/admin/config/thresholds')
      .then(data => {
        setFlags(data)
        setFlagsError(null)
      })
      .catch(err => setFlagsError(errorText(err)))
  }, [])

  useEffect(() => {
    fetchFlags()
  }, [fetchFlags])

  const usageOn = flags && chain ? realmUsageFlagOn(flags[realmUsageFlagKey(chain)]) : null

  const handleToggle = async () => {
    if (!chain || usageOn == null) return
    const next = !usageOn
    setToggling(true)
    try {
      await api.put<ApiStatus>('/admin/config/thresholds', { [realmUsageFlagKey(chain)]: next ? 'true' : 'false' })
      toast.success(
        next
          ? `Realm usage on for ${chain}: counting starts at the next block`
          : `Realm usage off for ${chain}: stored data is kept`,
      )
      setConfirmFlag(false)
      fetchFlags()
      setRevision(r => r + 1)
    } catch (err) {
      toast.error(errorText(err))
    } finally {
      setToggling(false)
    }
  }

  return (
    <>
      <div className="page-header flex-between">
        <div>
          <h1 className="page-title">Realm Usage</h1>
          <p className="page-subtitle">
            Calls, gas, fees and storage per realm, counted from the blocks — auto-refreshes every 30s
          </p>
        </div>
      </div>

      <div className="card" style={{ marginBottom: 20, padding: 16 }}>
        <div className="flex-gap" style={{ flexWrap: 'wrap', gap: 12 }}>
          <select
            className="form-input"
            aria-label="Chain"
            value={chain}
            onChange={e => update({ chain: e.target.value, realm: null })}
            style={{ width: 160 }}
          >
            {chains.map(c => <option key={c.id} value={c.id}>{c.id}</option>)}
          </select>
          <select
            className="form-input"
            aria-label="Period"
            value={period}
            onChange={e => update({ period: e.target.value })}
            style={{ width: 180 }}
          >
            {REALM_PERIODS.map(p => <option key={p} value={p}>{PERIOD_LABELS[p]}</option>)}
          </select>
          {realm && (
            <button className="btn btn-secondary" onClick={() => update({ realm: null })}>
              ← All realms
            </button>
          )}
          {chain && (
            <div className="flex-gap" style={{ marginLeft: 'auto' }}>
              <span style={{ fontSize: 13, color: 'var(--text-muted)' }}>Collection</span>
              {usageOn == null ? (
                <span className="badge badge-muted" title={flagsError ?? undefined}>
                  {flagsError ? 'state not read' : '…'}
                </span>
              ) : (
                <>
                  <span className={`badge ${usageOn ? 'badge-ok' : 'badge-muted'}`}>{usageOn ? 'On' : 'Off'}</span>
                  <button
                    className={`btn ${usageOn ? 'btn-secondary' : 'btn-primary'}`}
                    onClick={() => setConfirmFlag(true)}
                    disabled={toggling}
                  >
                    {usageOn ? 'Turn off' : 'Turn on'} for {chain}
                  </button>
                </>
              )}
            </div>
          )}
        </div>
      </div>

      {confirmFlag && chain && usageOn != null && (
        <ConfirmModal
          title={usageOn ? `Turn realm usage off for ${chain}?` : `Turn realm usage on for ${chain}?`}
          message={
            usageOn
              ? 'Counting stops at the next block. The data already stored is kept and stays readable. If you turn it on again later, the blocks in between are never counted: the figures will have a gap.'
              : 'Counting starts from the current block height. Earlier blocks are not imported: there are no figures before now.'
          }
          confirmLabel={usageOn ? 'Turn off' : 'Turn on'}
          variant={usageOn ? 'danger' : 'warning'}
          onConfirm={handleToggle}
          onCancel={() => setConfirmFlag(false)}
          loading={toggling}
        />
      )}

      {!chain ? (
        <div className="card"><Empty title="No chain configured" /></div>
      ) : realm ? (
        <RealmDetail key={`${chain}|${realm}|${revision}`} chain={chain} period={period} realm={realm} />
      ) : (
        <Overview
          key={`${chain}|${revision}`}
          chain={chain}
          period={period}
          sort={sort}
          onSort={key => update({ sort: key })}
          onOpen={path => update({ realm: path })}
        />
      )}
    </>
  )
}

/* ─── Overview: summary tiles, top realms, new packages ─────────────── */

const SORT_COLUMNS: { key: RealmSort; label: string; tip: string; align?: 'right' }[] = [
  { key: 'calls', label: 'Calls', tip: 'MsgCall and MsgRun messages to the realm in the period.' },
  { key: 'failures', label: 'Failed', tip: 'Failed calls, with the failure rate (failed / calls).' },
  { key: 'callers', label: 'Callers', tip: 'Distinct caller accounts (a count; addresses are on the realm page, admin only).' },
  { key: 'gas', label: 'Gas', tip: 'Gas attributed to the realm. "≈" marks a figure with an estimated part (multi-message transactions split evenly).' },
  { key: 'fees', label: 'Fees', tip: 'Fees attributed to the realm, in GNOT.', align: 'right' },
  { key: 'storage', label: 'Storage', tip: 'Storage growth in bytes (negative when freed).', align: 'right' },
]

function Overview({
  chain,
  period,
  sort,
  onSort,
  onOpen,
}: {
  chain: string
  period: RealmPeriod
  sort: RealmSort
  onSort: (key: RealmSort) => void
  onOpen: (path: string) => void
}) {
  const [summary, setSummary] = useState<RealmSummaryResponse | null>(null)
  const [top, setTop] = useState<RealmTopResponse | null>(null)
  const [packages, setPackages] = useState<RealmPackagesResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  // Drops answers to requests made for an older chain/period/sort.
  const reqId = useRef(0)

  const fetchData = useCallback(async () => {
    const id = ++reqId.current
    const q = `chain=${encodeURIComponent(chain)}&period=${period}`
    try {
      const [s, t, p] = await Promise.all([
        api.get<RealmSummaryResponse>(`/api/realms/summary?${q}`),
        api.get<RealmTopResponse>(`/api/realms/top?${q}&sort=${sort}&limit=20`),
        api.get<RealmPackagesResponse>(`/api/realms/packages?chain=${encodeURIComponent(chain)}&limit=20`),
      ])
      if (id !== reqId.current) return
      setSummary(s)
      setTop(t)
      setPackages(p)
      setError(null)
    } catch (err) {
      if (id !== reqId.current) return
      setError(errorText(err))
    } finally {
      if (id === reqId.current) setLoading(false)
    }
  }, [chain, period, sort])

  // Keyed by chain (and realm): a period or sort change keeps the last answer
  // on screen until the new one arrives.
  useEffect(() => {
    void fetchData()
  }, [fetchData])
  useAutoRefresh(fetchData, REFRESH_MS)

  if (loading && !summary) {
    return (
      <div className="card-grid">
        {[1, 2, 3, 4, 5].map(i => <div key={i} className="card"><div className="skeleton" style={{ height: 60 }} /></div>)}
      </div>
    )
  }
  if (!summary || !top || !packages) return <ErrorCard text={error ?? 'No data'} />

  const notes = coverageNotes(chain, summary.coverage, summary)
  const off = !summary.coverage.enabled && !summary.coverage.first_enabled_at
  const tot = summary.totals
  const tx = summary.transactions
  const realms = top.realms ?? []
  const pkgs = packages.packages ?? []

  return (
    <>
      {error && <ErrorCard text={`Refresh failed, showing the last answer. ${error}`} />}
      <RealmCoverage notes={notes} />
      {!off && (
        <>
          <div style={{ fontSize: 12, color: 'var(--text-muted)', marginBottom: 8 }}>
            Window {formatUtc(summary.from)} → {formatUtc(summary.to)} · {summary.source === 'raw' ? 'live rows' : 'daily rollup'}
          </div>
          <div className="card-grid" style={{ marginBottom: 24 }}>
            <Stat
              label="Transactions"
              value={tx.txs.toLocaleString()}
              sub={
                <>
                  {tx.txs_failed.toLocaleString()} failed ({formatRate(tx.tx_failure_rate)})
                  {summary.source === 'daily' && <div>live count, may run ahead of the rollup figures</div>}
                  {tx.retention_limited && <div>⚠ since {formatUtc(tx.since)} only (raw retention)</div>}
                </>
              }
            />
            <Stat label="Gas used" value={<Gas t={tot} />} sub={tot.gas_is_estimated ? '≈ part estimated (multi-message txs)' : 'realm and package messages'} />
            <Stat label="Fees" value={formatUgnot(tot.fees_ugnot)} sub="realm and package messages" />
            <Stat
              label="Storage growth"
              value={formatBytesDelta(tot.storage_bytes_delta)}
              sub={`deposit ${tot.deposit_delta_ugnot >= 0 ? '+' : '-'}${formatUgnot(Math.abs(tot.deposit_delta_ugnot))}`}
            />
            <Stat
              label="Active realms"
              value={summary.active_realms.toLocaleString()}
              sub={`${tot.calls.toLocaleString()} calls · ${tot.distinct_callers.toLocaleString()} callers`}
            />
          </div>

          <div className="card" style={{ padding: 0, marginBottom: 24 }}>
            <div className="card-header" style={{ padding: '16px 20px' }}>
              <h2 className="card-title">Top realms</h2>
              <span style={{ fontSize: 12, color: 'var(--text-muted)' }}>click a column to sort · click a realm for details</span>
            </div>
            {realms.length === 0 ? (
              <Empty title="No realm activity in this period" />
            ) : (
              <div className="table-container" style={{ border: 'none', borderRadius: 0 }}>
                <table>
                  <thead>
                    <tr>
                      <th>Realm</th>
                      {SORT_COLUMNS.map(c => (
                        <th
                          key={c.key}
                          style={{ cursor: 'pointer' }}
                          onClick={() => onSort(c.key)}
                          aria-sort={sort === c.key ? 'descending' : undefined}
                        >
                          <HeaderTip tip={c.tip} align={c.align}>
                            {c.label}{sort === c.key ? ' ▼' : ''}
                          </HeaderTip>
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {realms.map(r => (
                      <tr key={r.pkg_path} style={{ cursor: 'pointer' }} onClick={() => onOpen(r.pkg_path!)}>
                        <td className="mono">{realmLabel(r.pkg_path ?? '')}</td>
                        <td>{r.calls.toLocaleString()}</td>
                        <td>
                          {r.calls_failed.toLocaleString()}{' '}
                          <span style={{ color: 'var(--text-muted)', fontSize: 12 }}>({formatRate(r.failure_rate)})</span>
                        </td>
                        <td>{r.distinct_callers.toLocaleString()}</td>
                        <td><Gas t={r} /></td>
                        <td>{formatUgnot(r.fees_ugnot)}</td>
                        <td>{formatBytesDelta(r.storage_bytes_delta)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </>
      )}

      <div className="card" style={{ padding: 0 }}>
        <div className="card-header" style={{ padding: '16px 20px' }}>
          <h2 className="card-title">New packages</h2>
          <span style={{ fontSize: 12, color: 'var(--text-muted)' }}>latest change first · only packages seen since counting started</span>
        </div>
        {pkgs.length === 0 ? (
          <Empty title="No package seen yet" text={off ? 'Realm usage is off for this chain.' : undefined} />
        ) : (
          <div className="table-container" style={{ border: 'none', borderRadius: 0 }}>
            <table>
              <thead>
                <tr>
                  <th>Package</th>
                  <th>Kind</th>
                  <th>Status</th>
                  <th><HeaderTip tip="Heights where the package was submitted, enabled or rejected.">Heights</HeaderTip></th>
                  <th>Files</th>
                  <th><HeaderTip tip="Source size of the package files." align="right">Source</HeaderTip></th>
                </tr>
              </thead>
              <tbody>
                {pkgs.map(p => (
                  <tr key={p.pkg_path}>
                    <td className="mono">
                      {p.kind === 'r' ? (
                        <a href="#" onClick={e => { e.preventDefault(); onOpen(p.pkg_path) }}>{p.pkg_path}</a>
                      ) : p.pkg_path}
                    </td>
                    <td>{p.kind === 'r' ? 'realm' : p.kind === 'p' ? 'package' : p.kind}</td>
                    <td><span className={`badge ${STATUS_BADGE[p.status] ?? 'badge-muted'}`}>{p.status}</span></td>
                    <td className="mono" style={{ fontSize: 12 }}>
                      {[
                        p.submitted_height != null && `submitted ${p.submitted_height.toLocaleString()}`,
                        p.enabled_height != null && `enabled ${p.enabled_height.toLocaleString()}`,
                        p.rejected_height != null && `rejected ${p.rejected_height.toLocaleString()}`,
                      ].filter(Boolean).join(' · ') || '—'}
                    </td>
                    <td>{p.file_count}</td>
                    <td>{formatBytesDelta(p.source_bytes).replace('+', '')}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </>
  )
}

/* ─── Realm page: trends, functions, errors, callers (admin) ────────── */

function bucketLabel(iso: string, bucket: 'hour' | 'day'): string {
  return bucket === 'hour' ? `${iso.slice(5, 10)} ${iso.slice(11, 16)}` : iso.slice(5, 10)
}

function RealmDetail({ chain, period, realm }: { chain: string; period: RealmPeriod; realm: string }) {
  const [detail, setDetail] = useState<RealmDetailResponse | null>(null)
  const [callers, setCallers] = useState<RealmCallersResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [callersError, setCallersError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const reqId = useRef(0)

  const fetchData = useCallback(async () => {
    const id = ++reqId.current
    const q = `chain=${encodeURIComponent(chain)}&path=${encodeURIComponent(realm)}&period=${period}`
    try {
      // Callers come from the admin route: a failure there must not hide the public figures.
      const [d, c] = await Promise.allSettled([
        api.get<RealmDetailResponse>(`/api/realms/realm?${q}`),
        api.get<RealmCallersResponse>(`/admin/realms/callers?${q}&limit=20`),
      ])
      if (id !== reqId.current) return
      if (d.status === 'fulfilled') {
        setDetail(d.value)
        setError(null)
      } else {
        setError(errorText(d.reason))
      }
      if (c.status === 'fulfilled') {
        setCallers(c.value)
        setCallersError(null)
      } else {
        setCallersError(errorText(c.reason))
      }
    } finally {
      if (id === reqId.current) setLoading(false)
    }
  }, [chain, period, realm])

  // Keyed by chain (and realm): a period or sort change keeps the last answer
  // on screen until the new one arrives.
  useEffect(() => {
    void fetchData()
  }, [fetchData])
  useAutoRefresh(fetchData, REFRESH_MS)

  if (loading && !detail) {
    return <div className="card"><div className="skeleton" style={{ height: 300 }} /></div>
  }
  if (!detail) return <ErrorCard text={error ?? 'No data'} />

  const t = detail.totals
  const notes = coverageNotes(chain, detail.coverage, detail)
  const trend = buildTrend(detail)
  const label = (iso: string) => bucketLabel(iso, detail.series_bucket)
  const unit = detail.series_bucket === 'hour' ? 'hour' : 'day'
  const tip = (iso: string, text: string) =>
    `${detail.series_bucket === 'hour' ? iso.slice(0, 16).replace('T', ' ') : iso.slice(0, 10)} UTC: ${text}`
  const notCounted = (iso: string) => tip(iso, 'not counted')
  const funcs = detail.top_functions ?? []
  const kinds = detail.top_error_kinds.kinds ?? []
  const callerRows = callers?.callers ?? []
  const anyEstimated = trend.some(b => b.point.gas_estimated > 0)

  return (
    <>
      {error && <ErrorCard text={`Refresh failed, showing the last answer. ${error}`} />}
      <div className="flex-gap" style={{ marginBottom: 12, alignItems: 'baseline', gap: 12 }}>
        <h2 className="card-title mono" style={{ fontSize: 16 }}>{realmLabel(realm)}</h2>
        <span style={{ fontSize: 12, color: 'var(--text-muted)' }}>
          {formatUtc(detail.from)} → {formatUtc(detail.to)}
        </span>
      </div>
      <RealmCoverage notes={notes} />

      <div className="card-grid" style={{ marginBottom: 24 }}>
        <Stat label="Calls" value={t.calls.toLocaleString()} sub={`${t.distinct_callers.toLocaleString()} distinct callers`} />
        <Stat label="Failure rate" value={formatRate(t.failure_rate)} sub={`${t.calls_failed.toLocaleString()} failed`} />
        <Stat label="Gas used" value={<Gas t={t} />} sub={t.gas_is_estimated ? `≈ ${t.gas_estimated.toLocaleString()} estimated` : undefined} />
        <Stat label="Fees" value={formatUgnot(t.fees_ugnot)} />
        <Stat
          label="Storage growth"
          value={formatBytesDelta(t.storage_bytes_delta)}
          sub={`${t.indirect_writes.toLocaleString()} indirect writes · deposit ${t.deposit_delta_ugnot >= 0 ? '+' : '-'}${formatUgnot(Math.abs(t.deposit_delta_ugnot))}`}
        />
      </div>

      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(320px, 1fr))', gap: 16, marginBottom: 24 }}>
        <RealmTrend
          title={`Calls per ${unit}`}
          format={n => n.toLocaleString()}
          values={trend.map(b => ({
            label: label(b.bucket),
            value: b.counted ? b.point.calls : null,
            tip: b.counted ? tip(b.bucket, `${b.point.calls.toLocaleString()} calls`) : notCounted(b.bucket),
          }))}
        />
        <RealmTrend
          title={`Failure rate per ${unit}`}
          format={n => `${(n * 100).toFixed(1)}%`}
          note="No bar where there were no calls."
          values={trend.map(b => {
            const rate = b.counted && b.point.calls > 0 ? b.point.calls_failed / b.point.calls : null
            return {
              label: label(b.bucket),
              value: rate,
              tip: !b.counted
                ? notCounted(b.bucket)
                : tip(b.bucket, rate == null ? 'no calls' : `${b.point.calls_failed} of ${b.point.calls} failed (${(rate * 100).toFixed(1)}%)`),
            }
          })}
        />
        <RealmTrend
          title={`Gas per ${unit}`}
          format={formatCompact}
          note={anyEstimated ? `≈ Some ${unit}s include estimated gas. ${GAS_ESTIMATE_TIP}` : undefined}
          values={trend.map(b => ({
            label: label(b.bucket),
            value: b.counted ? b.point.gas_used : null,
            tip: b.counted
              ? tip(b.bucket, `${b.point.gas_estimated > 0 ? '≈ ' : ''}${b.point.gas_used.toLocaleString()} gas${b.point.gas_estimated > 0 ? ` (${b.point.gas_estimated.toLocaleString()} estimated)` : ''}`)
              : notCounted(b.bucket),
          }))}
        />
        <RealmTrend
          title={`Storage growth per ${unit}`}
          format={formatBytesDelta}
          values={trend.map(b => ({
            label: label(b.bucket),
            value: b.counted ? b.point.storage_bytes_delta : null,
            tip: b.counted ? tip(b.bucket, formatBytesDelta(b.point.storage_bytes_delta)) : notCounted(b.bucket),
          }))}
        />
      </div>

      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(320px, 1fr))', gap: 16 }}>
        <div className="card" style={{ padding: 0 }}>
          <div className="card-header" style={{ padding: '16px 20px' }}>
            <h2 className="card-title">Top functions</h2>
          </div>
          {funcs.length === 0 ? <Empty title="No calls in this period" /> : (
            <div className="table-container" style={{ border: 'none', borderRadius: 0 }}>
              <table>
                <thead><tr><th>Function</th><th>Calls</th><th>Failures</th></tr></thead>
                <tbody>
                  {funcs.map(f => (
                    <tr key={f.func}>
                      <td className="mono">{f.func || '—'}</td>
                      <td>{f.calls.toLocaleString()}</td>
                      <td>{f.failures.toLocaleString()}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="card" style={{ padding: 0 }}>
          <div className="card-header" style={{ padding: '16px 20px' }}>
            <h2 className="card-title">Top error kinds</h2>
            {detail.top_error_kinds.retention_limited && (
              <span style={{ fontSize: 12, color: 'var(--status-warn)' }}>
                ⚠ since {formatUtc(detail.top_error_kinds.since)} only (raw retention)
              </span>
            )}
          </div>
          {kinds.length === 0 ? <Empty title="No failed call" /> : (
            <div className="table-container" style={{ border: 'none', borderRadius: 0 }}>
              <table>
                <thead><tr><th>Error kind</th><th>Count</th></tr></thead>
                <tbody>
                  {kinds.map(k => (
                    <tr key={k.error_kind}>
                      <td className="mono">{k.error_kind || '—'}</td>
                      <td>{k.count.toLocaleString()}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="card" style={{ padding: 0 }}>
          <div className="card-header" style={{ padding: '16px 20px' }}>
            <h2 className="card-title">Top callers</h2>
            <span className="badge badge-warn">admin only</span>
          </div>
          {callersError ? (
            <div style={{ padding: 20, fontSize: 13, color: 'var(--status-critical)' }}>✕ {callersError}</div>
          ) : callerRows.length === 0 ? <Empty title="No caller in this period" /> : (
            <div className="table-container" style={{ border: 'none', borderRadius: 0 }}>
              <table>
                <thead><tr><th>Caller</th><th>Calls</th><th></th></tr></thead>
                <tbody>
                  {callerRows.map(c => (
                    <tr key={c.caller}>
                      <td className="mono" title={c.caller}>{truncateAddr(c.caller, 8)}</td>
                      <td>{c.calls.toLocaleString()}</td>
                      <td>
                        <button className="copy-btn" title="Copy address" onClick={() => void copyToClipboard(c.caller)}>⧉</button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </div>
    </>
  )
}
