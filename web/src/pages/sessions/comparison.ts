import type { Detail, Step, Summary } from "./data"

// The server orders ledger timestamps to the nanosecond. Date.parse alone
// would reject a valid earlier session in the same millisecond.
export function earlier(previous: Summary, current: Summary) {
  const rest = (at: string) => (at.match(/\.(\d+)/)?.[1] ?? "").padEnd(9, "0").slice(3)
  const end = previous.last_at, start = current.started_at
  return previous.source !== "inferred" && current.source !== "inferred" && previous.id !== current.id
    && previous.user === current.user && previous.principal_kind === current.principal_kind
    && (Date.parse(end) < Date.parse(start) || (Date.parse(end) === Date.parse(start) && rest(end) < rest(start)))
}

function facts(steps: Step[]) {
  const amounts: Record<string, number> = {}
  let pending = 0
  for (const step of steps) {
    if (step.charge === "not_billed") continue
    const known = !step.cost_pending && !!step.currency && step.microdollars !== null
    if (known) amounts[step.currency!] = (amounts[step.currency!] ?? 0) + step.microdollars!
    if (!known || step.charge) pending++ // a known part can stand beside a missing one
  }
  return { steps, amounts, pending }
}
export type Facts = ReturnType<typeof facts>

export function difference(previous: Facts, current: Facts, code: string) {
  const a = previous.amounts[code], b = current.amounts[code]
  if (a === undefined && b === undefined) return
  const micros = (b ?? 0) - (a ?? 0)
  // Unknown charges can only add to that side. A tie proves no direction.
  if (current.pending && micros <= 0) return
  if (previous.pending && micros >= 0) return
  return { micros, atLeast: !!(previous.pending || current.pending) }
}

export function compareRuns(previous: Detail, current: Detail, labels = new Map<string, string>()) {
  const groups = new Map<string, { name: string; before: Step[]; now: Step[] }>()
  const ids = new Set<string>()
  const before = facts(previous.steps), now = facts(current.steps)
  for (const [run, side] of [[previous, before], [current, now]] as const) {
    if (run.total !== run.session.requests || run.steps.length !== run.total) return
    for (const step of run.steps) {
      if (ids.has(step.request_id)) return
      ids.add(step.request_id)
      const label = labels.get(step.request_id)?.trim()
      const name = label || step.model
      const key = (label ? "label:" : "model:") + name
      if (!groups.has(key)) groups.set(key, { name, before: [], now: [] })
      const group = groups.get(key)!
      if (run === previous) group.before.push(step)
      else group.now.push(step)
    }
    // Partial dimensions round once across the entire run. Retain them in
    // the headline without assigning rounding differences to individual steps.
    const totals = run.session.cost_microdollars ?? {}
    for (const code of Object.keys({ ...totals, ...side.amounts })) {
      if (totals[code] !== side.amounts[code] && (!side.pending || totals[code] === undefined || totals[code] < (side.amounts[code] ?? 0))) return
    }
    side.amounts = totals
  }
  const codes = Object.keys({ ...before.amounts, ...now.amounts })
  const rows = Array.from(groups, ([key, g]) => ({ key, name: g.name, before: facts(g.before), now: facts(g.now) }))
  return { before, now, codes, rank(code: string) {
    const change = difference(before, now, code)
    // Without a proven direction, show the largest movements either way.
    const score = (n: number) => change ? (change.micros < 0 ? -n : n) : Math.abs(n)
    return rows.map(row => ({ ...row, change: row.name ? difference(row.before, row.now, code) : undefined }))
      .sort((a, b) => {
        if (a.change && b.change) return score(b.change.micros) - score(a.change.micros)
        if (a.change || b.change) return a.change ? -1 : 1
        return (b.now.amounts[code] ?? 0) - (a.now.amounts[code] ?? 0)
      })
  } }
}
