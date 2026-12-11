import type * as React from 'react'

/** 只读时的一行：「改」的行标出来（和网易现状不一样的）。 */
export type Row = { term: string; body: React.ReactNode; changed?: boolean }

/** 只读的资料：一项一行，名字在左（窄屏在上）。 */
export function Rows({ rows }: { rows: readonly Row[] }) {
  return (
    <dl className="flex flex-col">
      {rows.map((r) => (
        <div key={r.term} className="grid grid-cols-1 gap-1 border-b border-line px-(--panel-x) py-2.5 last:border-b-0 sm:grid-cols-[6rem_minmax(0,1fr)] sm:gap-3">
          <dt className="flex items-baseline gap-1.5 text-sm text-ink3">
            {r.term}
            {r.changed && <span className="rounded-sm bg-warnbg px-1 text-2xs text-warn">改</span>}
          </dt>
          <dd className="min-w-0 text-sm break-words text-ink">{r.body}</dd>
        </div>
      ))}
    </dl>
  )
}
