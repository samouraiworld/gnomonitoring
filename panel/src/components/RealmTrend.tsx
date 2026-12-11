import { useState } from 'react'

export interface TrendValue {
  /** Short x label, e.g. "Dec 11" or "14:00". */
  label: string
  /** Full tooltip text for the bucket. */
  tip: string
  /** Null when the bucket has no figure (not counted, or no calls for a rate). */
  value: number | null
}

const W = 600
const H = 140
const PAD_TOP = 8
const PAD_BOTTOM = 20
const GAP = 2

/**
 * One series as bars, one hue, zero baseline (values may be negative, e.g.
 * storage freed). Hover shows the bucket's tooltip; buckets without a figure
 * show a short muted tick so a gap is not read as zero.
 */
export default function RealmTrend({
  title,
  values,
  format,
  note,
}: {
  title: string
  values: TrendValue[]
  format: (n: number) => string
  note?: string
}) {
  const [hover, setHover] = useState<number | null>(null)
  const nums = values.map(v => v.value).filter((v): v is number => v != null)
  const max = Math.max(0, ...nums)
  const min = Math.min(0, ...nums)
  const span = max - min || 1
  const plotH = H - PAD_TOP - PAD_BOTTOM
  const y = (v: number) => PAD_TOP + ((max - v) / span) * plotH
  const zeroY = y(0)
  const n = Math.max(values.length, 1)
  const slot = W / n
  const barW = Math.max(slot - GAP, 1)
  const hovered = hover != null ? values[hover] : null

  return (
    <div className="card" style={{ padding: 16 }}>
      <div className="flex-between" style={{ marginBottom: 8, gap: 8 }}>
        <div className="stat-label" style={{ margin: 0 }}>{title}</div>
        <div style={{ fontSize: 12, color: 'var(--text-secondary)', minHeight: 16, textAlign: 'right' }}>
          {hovered ? hovered.tip : nums.length > 0 ? `max ${format(max)}${min < 0 ? ` · min ${format(min)}` : ''}` : 'no data'}
        </div>
      </div>
      <svg
        viewBox={`0 0 ${W} ${H}`}
        width="100%"
        height={H}
        preserveAspectRatio="none"
        role="img"
        aria-label={`${title}: ${values.map(v => `${v.label} ${v.value == null ? 'no figure' : format(v.value)}`).join(', ')}`}
        onMouseLeave={() => setHover(null)}
      >
        <line x1={0} x2={W} y1={zeroY} y2={zeroY} stroke="var(--text-muted)" strokeOpacity={0.4} strokeWidth={1} />
        {values.map((v, i) => {
          const x = i * slot + GAP / 2
          const active = hover === i
          let mark
          if (v.value == null) {
            mark = <rect x={x} y={zeroY - 1} width={barW} height={2} fill="var(--text-muted)" opacity={0.5} />
          } else {
            const top = Math.min(y(v.value), zeroY)
            const h = Math.max(Math.abs(y(v.value) - zeroY), v.value === 0 ? 0 : 1)
            mark = (
              <rect
                x={x}
                y={top}
                width={barW}
                height={h}
                rx={Math.min(2, barW / 2)}
                fill="var(--accent-primary)"
                opacity={hover == null || active ? 1 : 0.55}
              />
            )
          }
          return (
            <g key={i}>
              {mark}
              {/* Hit target: the whole column, larger than the bar. */}
              <rect
                x={i * slot}
                y={0}
                width={slot}
                height={H - PAD_BOTTOM}
                fill="transparent"
                onMouseEnter={() => setHover(i)}
              />
            </g>
          )
        })}
      </svg>
      <div className="flex-between" style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 2 }}>
        <span>{values[0]?.label ?? ''}</span>
        <span>{values.length > 1 ? values[values.length - 1].label : ''}</span>
      </div>
      {note && <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 6 }}>{note}</div>}
    </div>
  )
}
