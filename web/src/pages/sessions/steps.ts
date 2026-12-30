import { displayCurrency, toDisplay } from "@/lib/currency"
import { shownStatus } from "../traces/data"
import { portalJSON } from "@/lib/portal"
import { validDetail, type Detail, type Step } from "./data"

export type Metric = "cost" | "time"
export type Order = Metric | "order"
export type IndexedStep = ReturnType<typeof indexSteps>[number]

// The amount of a step in the display currency, or in its own without an exchange rate. Nothing has no currency.
function comparable({ charge, currency, microdollars, cost_pending }: Step): [string, number] | undefined {
  if (charge === "not_billed") return ["", 0]
  if (charge || !currency || cost_pending || microdollars === null) return undefined
  return microdollars ? toDisplay(microdollars, currency) : ["", 0]
}

// Ignore conversion noise but keep exact integers and positive fractions.
export function normalizedCost(value: number) {
  return Number.isSafeInteger(value) ? value : Number(value.toPrecision(15))
}

export function indexSteps(steps: Step[]) {
  const amounts = steps.map(comparable)
  // Amounts of one currency compare with each other, also without an exchange rate.
  const currencies = new Set(amounts.flatMap(a => a?.[0] || []))
  const [rankedIn] = currencies.size === 1 ? currencies : [displayCurrency()]
  return steps.map((step, index) => {
    const failed = ["error", "denied"].includes(shownStatus(step.status, step.reason))
    const [code, value] = amounts[index] ?? []
    let cost: number | undefined
    if (value !== undefined && Number.isFinite(value) && (!code || code === rankedIn)) {
      cost = normalizedCost(value)
    }
    return { step, number: index + 1, failed, cost, time: step.latency_ms }
  })
}

export function ranked(steps: IndexedStep[], order: Order, failedOnly: boolean) {
  const rows = steps.filter(s => !failedOnly || s.failed)
  if (order !== "order") rows.sort((a, b) => (b[order] ?? -1) - (a[order] ?? -1))
  return rows
}

// Use the largest comparable value in a bucket. Its button opens that exact
// step, even in a group with failed or unpriced neighbours.
export function bars(rows: IndexedStep[], metric: Metric, count: number) {
  const width = Math.ceil(rows.length / count)
  const result = []
  for (let i = 0; i < rows.length; i += width) {
    const group = rows.slice(i, i + width)
    const target = group.reduce((best, item) => (item[metric] ?? -1) > (best[metric] ?? -1) ? item : best)
    result.push({ from: group[0].number, to: group[group.length - 1].number, target, failures: group.filter(r => r.failed).length })
  }
  return result
}

export function peak(rows: IndexedStep[], metric: Metric) {
  const [first, second] = ranked(rows, metric, false)
  const high = first?.[metric] ?? 0
  return { high, step: rows.length > 1 && high > 0 && high > (second?.[metric] ?? -1) ? first : undefined }
}

export function runs(rows: IndexedStep[], expand: Set<number>) {
  const groups: IndexedStep[][] = []
  for (const row of rows) {
    const previous = groups.at(-1)?.at(-1)
    if (previous?.failed && row.failed && row.step.reason && row.step.reason === previous.step.reason
      && previous.step.status === row.step.status && previous.number + 1 === row.number) groups.at(-1)!.push(row)
    else groups.push([row])
  }
  return groups.flatMap(group => expand.has(group[0].number) ? group.map(r => [r]) : [group])
}

// The detail endpoint caps pages at 100 rows. Wait for all of them before
// ranking, and reject a changed snapshot instead of mixing two timelines.
export async function completeSteps(path: string, first: Detail, signal: AbortSignal) {
  const url = new URL(path, window.location.origin)
  const steps = [...first.steps]
  const seen = new Set(steps.map(s => s.request_id))
  const summary = JSON.stringify(first.session)
  while (steps.length < first.total) {
    url.searchParams.set("offset", String(steps.length))
    const page = await portalJSON<Detail>(url.pathname + url.search, {
      signal,
      validate: part => validDetail(part, first.session) && part.total === first.total
        && JSON.stringify(part.session) === summary && part.steps.length > 0 && steps.length + part.steps.length <= first.total
        && part.steps.every(s => !seen.has(s.request_id))
        && new Set(part.steps.map(s => s.request_id)).size === part.steps.length,
    })
    for (const step of page.steps) seen.add(step.request_id)
    steps.push(...page.steps)
  }
  return { ...first, steps }
}
