import type { useI18n } from "@/i18n"
import { validBudgetRefusal, type BudgetRefusal } from "@/components/budget-refusal"
import { addDays, dayOf, isDay, startOfMonth } from "@/lib/time"
import { eventCost } from "../status/data"
import { costWords, estimatedCharges, type Charge as Verdict } from "@/lib/charge"
import { displayCurrency, formatMoney, inDisplay, toDisplay, unitMoney } from "@/lib/currency"
import type { Limit } from "../connect/data"

export type Amounts = Record<string, number>
// unpriced_rows: requests with at least one unpriced item. pending_cost_rows: requests
// still running or whose usage is not known yet. Neither is ever counted as zero.
type Charge = { estimated_requests?: number; unknown_search_fees?: number; cost: Amounts; pending_cost_rows: number; unpriced_rows?: number }
export type Bill = Charge & { calls: number }
export type Day = Bill & { day: string; errors: number; by_capability?: Amounts }
export type Daily = { daily: Day[]; by_capability: (Bill & { capability: string })[]; slot_names?: string[]
  /** The zone of the month that by_capability covers. */
  month_timezone?: string
  /** When that month started, if that was not on its first day. */
  month_start?: string }
export type Dimension = { dim: string; quantity: number; unit_price?: number; price_status?: string; currency?: string; cost?: number }
export type Recent = {
  request_id: string
  budget_refusal?: BudgetRefusal
  time: string
  capability: string
  requested_model?: string
  is_slot?: boolean
  status: string
  reason?: string
  key?: string
  key_id?: string
  client?: string
  latency_ms: number
  dims?: Dimension[]
  cost?: Amounts
  cost_pending?: boolean
  cost_estimated?: boolean
  // The gateway's verdict when the cost is not a known amount.
  charge?: Verdict
  // Facts of the call. Each is absent when the gateway did not measure it.
  sent?: boolean
  stream?: boolean
  first_token_ms?: number
  output_tps?: number
  tries?: number
  cache_saved?: Amounts
}
// unranked_rows: requests whose cost compares with no other, so they are not in the order by cost.
export type UsageSummary = Bill & { unsuccessful: number; tokens?: number; unranked_rows?: number }
export type UsageBucket = Day & { time?: string; tokens?: number }
export type UsageChoices = { models: string[]; clients: string[]; keys: { id: string; name: string }[] }
export type Usage = {
  recent: Recent[]
  matched?: number
  summary?: UsageSummary
  buckets?: UsageBucket[]
  choices?: UsageChoices
  slot_names?: string[]
  most_expensive?: Recent
  /** Where the month of the spending limits starts. */
  month_start?: string
}
export type Catalog = { models: { id: string }[]; show_providers?: boolean }
export const ranges = ["today", "week", "days30", "month"] as const
export type Range = typeof ranges[number]
export const sortFields = ["time", "cost", "duration"] as const
export type SortBy = typeof sortFields[number]
export const sortDirs = ["desc", "asc"] as const
export type SortDir = typeof sortDirs[number]
export const metrics = ["cost", "calls", "tokens"] as const
export type Metric = typeof metrics[number]
export type Filter = {
  range: Range
  model: string
  client: string
  key: string
  failed: boolean
  estimated?: boolean
  query: string
  sort?: SortBy
  dir?: SortDir
  /** Only the requests that are missing in what was spent of a limit, in its exact period. It replaces the range. */
  uncounted?: { from: string; to: string }
}
export const charges = ["not_billed", "unpriced", "pending", "unpriced_search_fee"] as const
const currency = (c: string) => /^[A-Z]{3}$/.test(c)
const count = (v: number) => Number.isSafeInteger(v) && v >= 0
const validAmounts = (a: Amounts) => a && typeof a === "object" && !Array.isArray(a) &&
  Object.entries(a).every(([k, v]) => currency(k) && Number.isFinite(v))
const validBill = (b: Bill) => b && count(b.calls) && validAmounts(b.cost) && count(b.pending_cost_rows) &&
  (b.estimated_requests === undefined || count(b.estimated_requests) && b.estimated_requests <= b.calls) &&
  (b.unknown_search_fees === undefined || count(b.unknown_search_fees) && b.unknown_search_fees <= b.pending_cost_rows) &&
  (b.unpriced_rows === undefined || count(b.unpriced_rows))

export function validDaily(data?: Daily): data is Daily {
  return Array.isArray(data?.daily) && Array.isArray(data.by_capability) &&
    (data.month_timezone === undefined || typeof data.month_timezone === "string") &&
    (data.month_start === undefined || Number.isFinite(Date.parse(data.month_start))) &&
    (data.slot_names === undefined || (Array.isArray(data.slot_names) && data.slot_names.every(n => typeof n === "string" && !!n))) &&
    data.daily.every(d => validBill(d) && isDay(d.day) && count(d.errors) && (!d.by_capability ||
      (typeof d.by_capability === "object" && Object.values(d.by_capability).every(Number.isFinite)))) &&
    data.by_capability.every(b => validBill(b) && typeof b.capability === "string")
}

export function validSlotMarker(row: Pick<Recent, "is_slot" | "capability" | "requested_model">) {
  return row.is_slot === undefined || row.is_slot === false ||
    (row.is_slot === true && typeof row.requested_model === "string" && !!row.requested_model &&
      row.capability === "model:" + row.requested_model)
}

const validRow = (r: Recent) => !!r && validSlotMarker(r) && typeof r.request_id === "string" &&
  validBudgetRefusal(r.budget_refusal) &&
  typeof r.time === "string" && Number.isFinite(Date.parse(r.time)) && typeof r.status === "string" &&
  typeof r.capability === "string" && [r.client, r.key, r.key_id, r.requested_model].every(s => s == null || typeof s === "string") &&
  (r.dims == null || (Array.isArray(r.dims) && r.dims.every(d => d && typeof d.dim === "string" && Number.isFinite(d.quantity)))) &&
  [r.first_token_ms, r.output_tps, r.tries].every(n => n == null || (Number.isFinite(n) && n >= 0)) &&
  (r.cache_saved == null || validAmounts(r.cache_saved)) &&
  (r.cost_estimated === undefined || typeof r.cost_estimated === "boolean") &&
  (r.cost == null || validAmounts(r.cost)) && (r.charge == null || charges.includes(r.charge))

export function validRecent(data?: Usage): data is Usage {
  return Array.isArray(data?.recent) && data.recent.every(validRow) &&
    (data.most_expensive === undefined || validRow(data.most_expensive)) &&
    (data.matched === undefined || count(data.matched)) &&
    (data.month_start === undefined || Number.isFinite(Date.parse(data.month_start))) &&
    (data.summary === undefined || (validBill(data.summary) && count(data.summary.unsuccessful) &&
      (data.summary.unranked_rows === undefined || count(data.summary.unranked_rows)))) &&
    (data.buckets === undefined || (Array.isArray(data.buckets) && data.buckets.every(b => validBill(b) && typeof b.day === "string" && count(b.errors))))
}

// Legacy ledger rows can include a supplier prefix even when the directory hides it.
export function publicNames(catalog?: Catalog, slotNames?: string[], searchName = "") {
  const ids = new Set(Array.isArray(catalog?.models) ? catalog.models.map(m => m?.id) : [])
  const slots = new Set(slotNames?.map(name => "model:" + name))
  // Only rollups use the historical name list. Individual requests carry their own marker.
  return (capability: string, requested?: string, isSlot = !requested && slots.has(capability)) => {
    if (capability === "tool:web-search") return searchName
    const name = requested || (capability.startsWith("model:") ? capability.slice(6) : "")
    if (isSlot || ids.has(name)) return name
    const label = name.replace(/^managed\//, "")
    if (catalog?.show_providers === true || !label.includes("/") || ids.has(label)) return label
    const suffix = label.slice(label.indexOf("/") + 1)
    return ids.has(suffix) ? suffix : ""
  }
}

export function money(cost: Amounts, pending: number, waiting: string) {
  const ordered = cost.USD == null ? cost : { USD: cost.USD, ...cost }
  return eventCost({ cost: ordered, pending: pending > 0 }, waiting, "—")
}

export type Notes = { pending: string; unpriced: string }

// Known amounts in the display currency, followed by what is not known yet.
// `none` is shown when nothing is known and nothing is missing.
// The display currency comes first; amounts without a rate follow in their own currency.
function knownParts(cost: Amounts, format = formatMoney) {
  const shown = inDisplay(cost), first = displayCurrency()
  return Object.entries(shown).sort(([a], [b]) => Number(b === first) - Number(a === first))
    .map(([code, amount]) => format(amount, code))
}

export function spent(b: Charge, notes: Notes, none: string) {
  const parts = knownParts(b.cost)
  if (b.unpriced_rows) parts.push(notes.unpriced)
  if (b.pending_cost_rows) parts.push(notes.pending)
  return parts.join(" + ") || none
}

// What one request cost, as precise as the parts it is made of.
export const requestCost = (r: Entry, t: Parameters<typeof costWords>[3]) =>
  costWords(knownParts(r.cost, unitMoney), r.charge, !r.unjudged, t, r.cost_estimated)

// The known total alone, for a headline. Zero when every request is known and free.
export function knownTotal(b: Bill) {
  const parts = knownParts(b.cost)
  if (parts.length) return parts.join(" + ")
  return b.pending_cost_rows || b.unpriced_rows ? "—" : formatMoney(0, displayCurrency())
}

// A price or per-request amount in the display currency, never rounded to zero.
export function unitPrice(value?: number | null, code?: string) {
  if (value == null || !Number.isFinite(value) || !code || !currency(code)) return "—"
  return unitMoney(value, code)
}

function addAmounts(sum: Amounts, cost: Amounts) {
  for (const [code, n] of Object.entries(cost)) sum[code] = (sum[code] ?? 0) + n
}

export function sumBills(bills: Bill[]): Bill {
  const total: Bill = { calls: 0, cost: {}, pending_cost_rows: 0, unpriced_rows: 0 }
  for (const bill of bills) {
    total.calls += bill.calls
    if (bill.estimated_requests) total.estimated_requests = (total.estimated_requests ?? 0) + bill.estimated_requests
    total.pending_cost_rows += bill.pending_cost_rows
    total.unpriced_rows! += bill.unpriced_rows ?? 0
    addAmounts(total.cost, bill.cost)
  }
  return total
}

export function outcome(row: Recent): "ok" | "denied" | "unpriced" | "unknown" | "pending" | "error" {
  if (row.status === "denied") return row.reason === "unpriced_model" ? "unpriced" : "denied"
  return row.status === "ok" || row.status === "error" || row.status === "pending" ? row.status : "unknown"
}

export function priced(d: Dimension) {
  return d.price_status !== "unknown" && typeof d.currency === "string" && currency(d.currency) && Number.isFinite(d.cost)
}

// Cache writes can be split by how long they are kept.
export const isCacheWrite = (dim: string) => /^cache_write_(\w+_)?tokens$/.test(dim)

// All input, cached or not, and all output. Null when none was recorded.
export function tokenCounts(dims: readonly Pick<Dimension, "dim" | "quantity">[] = []) {
  const sum = (kind: (dim: string) => boolean) => {
    const counted = dims.filter(d => kind(d.dim))
    return counted.length ? counted.reduce((n, d) => n + d.quantity, 0) : null
  }
  return { input: sum(dim => dim === "input_tokens" || dim === "cache_read_tokens" || isCacheWrite(dim)), output: sum(dim => dim === "output_tokens") }
}

export function record(row: Recent, display: ReturnType<typeof publicNames>) {
  const cost: Amounts = {}
  const counts = new Map<string, number>()
  let hasDimCost = false
  for (const d of row.dims ?? []) {
    counts.set(d.dim, (counts.get(d.dim) ?? 0) + d.quantity)
    if (priced(d)) {
      addAmounts(cost, { [d.currency!]: d.cost! })
      hasDimCost = true
    }
  }
  if ((!hasDimCost || Object.values(cost).every(v => v === 0)) && row.cost && Object.keys(row.cost).length > 0) {
    for (const key of Object.keys(cost)) delete cost[key]
    addAmounts(cost, row.cost)
  }
  const { input, output } = tokenCounts(row.dims ?? [])
  const tokens = input == null && output == null ? null : (input ?? 0) + (output ?? 0)
  const read = counts.get("cache_read_tokens")
  const unbilled = row.charge === "not_billed"
  // An older gateway can say that a cost is not complete, but not why. Such a
  // request counts as one without a known cost and is never free.
  const unjudged = !row.charge && (!!row.cost_pending || row.status === "pending" || !!row.dims?.some(d => d.price_status === "unknown") || !Object.keys(cost).length)
  return { ...row, model: display(row.capability, row.requested_model, row.is_slot === true), date: new Date(row.time), input, output, tokens,
    hit: input && read != null ? read / input : null, calls: 1, cost: unbilled ? {} : cost, unbilled, unjudged,
    estimated_requests: Number(!!row.cost_estimated && !unjudged && !row.charge),
    pending_cost_rows: Number(row.charge === "pending" || row.charge === "unpriced_search_fee" || unjudged), unpriced_rows: Number(row.charge === "unpriced"), result: outcome(row) }
}
export type Entry = ReturnType<typeof record>
export type Bucket = Bill & { label: string; tokens: number | null; models: Map<string, number>; missing?: boolean }

export function dailyPoint(day: Day, display: ReturnType<typeof publicNames>): Bucket {
  const models = new Map<string, number>()
  // The daily split is in USD; it joins the chart only when it converts.
  const shown = displayCurrency()
  for (const [cap, value] of Object.entries(day.by_capability ?? {})) {
    const amount = inDisplay({ USD: value })[shown]
    if (amount == null) continue
    const name = display(cap)
    models.set(name, (models.get(name) ?? 0) + amount)
  }
  return { ...day, label: day.day, tokens: null, models }
}

export type KeyOptionItem = { id: string; label: string; name: string; prefix?: string }
export type GroupedKeyOptions = { active: KeyOptionItem[]; revoked: KeyOptionItem[]; ungrouped: KeyOptionItem[] }

function shortKeyPrefix(prefix: string | undefined, id: string): string {
  const clean = (prefix || "").replace(/…$/, "").trim()
  if (clean) return clean.slice(0, 12) + "…"
  return id.slice(0, 8)
}

/**
 * Group keys into Active (present in /portal/api/keys) and Revoked (seen in
 * usage choices/rows only). Without that list, whether a key is still active is
 * not known, so the keys stay in one group without a name. When two keys share
 * the same name, append their key prefix so equal-named keys can always be told apart.
 */
export function groupedKeyOptions(
  listed: { id: string; name: string; prefix?: string }[] | undefined,
  seen: { id: string; name: string }[],
  selected: string,
  unnamed: string,
): GroupedKeyOptions {
  const activeMap = new Map<string, { id: string; name: string; prefix?: string }>()
  for (const k of listed ?? []) {
    activeMap.set(k.id, { id: k.id, name: k.name || k.id, prefix: k.prefix })
  }
  const revokedMap = new Map<string, { id: string; name: string }>()
  for (const r of seen) {
    if (r.id && !activeMap.has(r.id)) revokedMap.set(r.id, { id: r.id, name: r.name || r.id })
  }
  if (selected && !activeMap.has(selected) && !revokedMap.has(selected)) {
    revokedMap.set(selected, { id: selected, name: unnamed })
  }

  const all = [
    ...[...activeMap.values()].map(k => ({ ...k, active: true })),
    ...[...revokedMap.values()].map(k => ({ ...k, prefix: undefined, active: false })),
  ]
  const nameCounts = new Map<string, number>()
  for (const item of all) {
    const key = item.name.trim().toLowerCase()
    nameCounts.set(key, (nameCounts.get(key) ?? 0) + 1)
  }

  const toItem = (item: { id: string; name: string; prefix?: string }): KeyOptionItem => {
    const dup = (nameCounts.get(item.name.trim().toLowerCase()) ?? 0) > 1
    return {
      id: item.id,
      name: item.name,
      prefix: item.prefix,
      label: dup ? `${item.name} (${shortKeyPrefix(item.prefix, item.id)})` : item.name,
    }
  }
  const sortItems = (a: KeyOptionItem, b: KeyOptionItem) =>
    a.label.localeCompare(b.label) || a.id.localeCompare(b.id)

  const others = [...revokedMap.values()].map(toItem).sort(sortItems)
  return {
    active: [...activeMap.values()].map(toItem).sort(sortItems),
    revoked: listed ? others : [],
    ungrouped: listed ? [] : others,
  }
}

/**
 * Compute calendar day range [fromDay, toDay] (inclusive) for a preset range
 * in the reader's time zone.
 */
export function rangeDayBounds(range: Range, now: Date, zone: string): { from: string; to: string } {
  const to = dayOf(now, zone)
  const from = range === "month"
    ? startOfMonth(to)
    : addDays(to, range === "week" ? -6 : range === "days30" ? -29 : 0)
  return { from, to }
}

/**
 * The monthly limits that are reached first. Remaining amounts compare in the
 * display currency; one without an exchange rate stands beside them. So does the
 * smallest limit whose remaining amount is not known: it may be the closest one.
 */
export function tightestLimits(limits: Limit[] | undefined): Limit[] {
  const tightest = new Map<string, { limit: Limit; currency: string; amount: number }>()
  for (const limit of limits ?? []) {
    if (limit.period !== "monthly") continue
    const [currency, amount] = toDisplay(limit.remaining ?? limit.limit, limit.currency)
    const group = currency + (limit.remaining == null ? " unknown" : "")
    const last = tightest.get(group)
    if (!last || amount < last.amount) tightest.set(group, { limit, currency, amount })
  }
  const order = (e: { limit: Limit; currency: string }) => Number(e.currency !== displayCurrency()) * 2 + Number(e.limit.remaining == null)
  return [...tightest.values()].sort((a, b) => order(a) - order(b)).map(e => e.limit)
}

export function costNotes(b: Bill, t: ReturnType<typeof useI18n>["t"], locale: string) {
  return [estimatedCharges(b.estimated_requests, t), incompleteCosts(b, t, locale)].filter((note): note is string => !!note)
}

export function incompleteCosts(b: Bill, t: ReturnType<typeof useI18n>["t"], locale: string) {
  const search = b.unknown_search_fees ?? 0
  const pending = b.pending_cost_rows - search
  return [
    b.unpriced_rows ? t("usage.unpriced_rows", b.unpriced_rows.toLocaleString(locale)) : "",
    search ? t("usage.unknownSearch", search.toLocaleString(locale)) : "",
    pending ? t("usage.pending_rows", pending.toLocaleString(locale)) : "",
  ].filter(Boolean).join(" · ") || undefined
}
