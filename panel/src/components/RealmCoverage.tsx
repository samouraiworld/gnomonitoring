import type { CoverageNote } from '../lib/realmUsage'

const STYLE: Record<CoverageNote['level'], { icon: string; label: string; color: string; bg: string }> = {
  off: { icon: '⏻', label: 'Off', color: 'var(--status-muted)', bg: 'var(--status-muted-bg)' },
  warn: { icon: '⚠', label: 'Partial', color: 'var(--status-warn)', bg: 'var(--status-warn-bg)' },
  info: { icon: 'ℹ', label: 'Note', color: 'var(--accent-secondary)', bg: 'var(--accent-secondary-glow)' },
}

/** Coverage notes as a stack of callouts; renders nothing when coverage is complete. */
export default function RealmCoverage({ notes }: { notes: CoverageNote[] }) {
  if (notes.length === 0) return null
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginBottom: 20 }}>
      {notes.map((n, i) => {
        const s = STYLE[n.level]
        return (
          <div
            key={i}
            role="status"
            style={{
              display: 'flex',
              gap: 10,
              alignItems: 'baseline',
              padding: '10px 14px',
              borderRadius: 8,
              border: `1px solid ${s.color}`,
              background: s.bg,
              fontSize: 13,
              color: 'var(--text-primary)',
            }}
          >
            <span style={{ color: s.color, fontWeight: 600, whiteSpace: 'nowrap' }}>
              {s.icon} {s.label}
            </span>
            <span>{n.text}</span>
          </div>
        )
      })}
    </div>
  )
}
