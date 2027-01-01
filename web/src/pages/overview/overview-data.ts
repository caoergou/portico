// The shapes the overview page reads and the transformations it applies to
// them. Every function here is pure, so the rules can be tested without a
// browser.

import { unknownClient } from "@/lib/client-name"
import { en } from "@/i18n/en"
import { displayCurrency, formatMoney, inCurrency, inDisplay } from "@/lib/currency"
import { addDays, addMonths, dateFromDay, dayOf, isDay, startOfMonth, UTC } from "@/lib/time"
import type { GuardrailAlertData } from "@/components/guardrail-alert"
import type { ServiceAccount } from "@/components/service-account"
import { validLimitRow, type LimitState, type MemberLimit as LimitRow } from "../people/data"
import { allDates, type AlertImpact } from "../status/data"
import type { HealthVerdict } from "../status/health"
export { failingRoutes, formatCount, PENDING_CHANGED } from "@/lib/pending"

// One link style on the overview and status pages: accent text, underlined on hover.
/** The ID of the line about the providers on Overview, where the keyboard goes on when the guide below it closes. */
export const STATUS_LINE = "overview-status"
export const LINK = "inline-flex min-h-6 items-center text-primary underline-offset-4 hover:underline max-sm:min-h-11"

// The gateway names why a request failed or was never sent. A cause this
// version does not know reads as "other reason".
export function causeKey(cause: string | undefined, short = false): keyof typeof en {
  const key = `cause.${short ? "short." : ""}${cause}`
  return cause && key in en ? key as keyof typeof en : short ? "cause.short.unknown" : "cause.unknown"
}

export type CostSummary = { cost: Record<string, number>; pending_cost_rows: number }

export type DailyBucket = CostSummary & {
  day: string
  calls: number
  errors: number
  by_capability?: Record<string, number>
}

export type GroupTotal = CostSummary & { group: string; people: number; calls: number }
export type CapabilityTotal = CostSummary & { capability: string; calls: number }
export type PluginTotal = { plugin: string; calls: number; errors: number }
export type PersonTotal = CostSummary & { user: string; name: string; calls: number }
export type NearBudget = { user: string; name: string; currency: string; spent: number; limit: number }
/** What a member spent in the month of the limits, without administrators' tests,
 * and the limits that the card needs, judged as in Members. */
export type MemberMonth = { user: string; spent: Record<string, number>; pending_cost_rows: number; limits?: LimitRow[]; limit_state?: LimitState }
export type ServiceOwnerPending = { id: string; name: string; owner: string }

export type Overview = {
  from: string
  to: string
  bucket: "day" | "week"
  calls: number
  errors: number
  error_rate: number
  /** How the gateway rates error_rate. */
  failure_level?: "healthy" | "warning" | "degraded" | "insufficient_samples"
  cost: Record<string, number>
  pending_cost_rows: number
  /** What administrators' tests cost, which is no part of cost. */
  test_cost?: Record<string, number>
  active_people: number
  daily: DailyBucket[]
  by_group: GroupTotal[]
  by_capability: CapabilityTotal[]
  by_plugin: PluginTotal[]
  by_person: PersonTotal[]
  /** Absent when the gateway could not count them. */
  pending_requests?: number
  held_tools?: number
  service_accounts_needing_owner: ServiceOwnerPending[]
  /** The month of the limits. month_start is there only when it was not its first day. */
  budget: { month: string; month_timezone?: string; month_start?: string; near_budget: NearBudget[]; members?: MemberMonth[] }
  guardrail_alert?: GuardrailAlertData
}

export type FlowRow = {
  group: string
  user: string
  client: string
  model: string
  connection: string
  outcome: string
  cause?: string
  calls: number
  usd: number
  group_unknown?: boolean
  service_account?: ServiceAccount
}

export type FlowAccount = { id: string; name: string }
export type FlowAlert = AlertImpact & {
  name: string
  state: string
  reason?: string
  disabled_at?: string
  remaining_seconds: number
  recent_failures: number
  members_affected: boolean
  needs_admin: boolean
}

export type FlowStats = {
  window?: string
  from: string
  to: string
  flows: FlowRow[]
  failovers: { model: string; from: string; to: string; count: number }[]
  accounts: FlowAccount[]
  probes: number
  alerts: FlowAlert[]
  health_verdict?: HealthVerdict
  // Providers that answered requests in the range, decided by the gateway.
  served_by?: { name: string; calls: number }[]
  guardrail_alert?: GuardrailAlertData
}

// --- the accounts, their routes and the people ----------------------------

export type Deployment = { id: string; public_model: string; enabled: boolean }
export type SyncEntry = { status: string }
export type Account = {
  id: string
  name: string
  provider?: string
  deployments?: Deployment[]
  sync_state?: { upstream?: SyncEntry[] }
}
export type RouteStatus = { state: string; failing?: boolean; reason?: string; cooldown_until?: string; connection_id?: string }
export type Routes = {
  channels?: { id: string; enabled: boolean; name?: string; model?: string; public_model?: string; connection_id?: string }[]
  channel_status?: Record<string, RouteStatus>
  /** The rates or the limits could not be read, so an absent missing_rate says nothing. */
  missing_rate_unknown?: boolean
  model_summaries?: Record<string, {
    public_model: string
    model_type?: string
    price?: { currency?: string; input?: number | null; output?: number | null } | null
    unpriced_effect?: string
    missing_rate?: string
    missing_rates?: string[]
  }>
  guardrail_alert?: GuardrailAlertData
}
export type Person = {
  user: string
  name: string
  groups?: string[] | null
  /** groups holds only the ones that could be read. */
  groups_unknown?: boolean
  /** The limit depends on groups that could not be read. */
  monthly_budget_unknown?: boolean
  // The directory answers for the month of the limits, whatever range the page shows.
  spent?: Record<string, number>
  monthly_budget?: Record<string, number>
  pending_cost_rows?: number
  limits?: LimitRow[]
  limit_state?: LimitState
}
export type Group = { name: string; display_name?: string; admin?: boolean; budget?: Record<string, number> }
export type AccessRequest = {
  id: string
  user: string
  capability: string
  reason: string
  status: string
  created?: string
  decided_by?: string
  decided_at?: string
  note?: string
}
export type Drift = { key: string; pending?: string; description?: string; pending_description?: string }

export type OverviewAccount = Account & { has_secret?: boolean; credential_env?: string }
export type OverviewStatus = Routes & {
  preset_credentials?: Record<string, boolean>
  accounts: OverviewAccount[]
  people: Person[]
  groups: Group[]
  /** Absent when the gateway could not count them. */
  pending_requests?: number
  drifted_count?: number
}

const validCount = (value: number | undefined) => value === undefined || (Number.isSafeInteger(value) && value >= 0)

// 校验 /admin/api/overview/status 轻量投影，避免缺失或异常字段被当成空列表或 0（INV-03）。
export function validOverviewStatus(data: OverviewStatus): boolean {
  return !!data &&
    Array.isArray(data.channels) &&
    !!data.channel_status && typeof data.channel_status === "object" && !Array.isArray(data.channel_status) &&
    Array.isArray(data.accounts) &&
    Array.isArray(data.people) &&
    Array.isArray(data.groups) && data.groups.every((group) =>
      typeof group?.name === "string" && (group.display_name === undefined || typeof group.display_name === "string")) &&
    validCount(data.pending_requests) &&
    validCount(data.drifted_count)
}

const validMonth = (own: MemberMonth) => typeof own?.user === "string" && (own.limits === undefined || Array.isArray(own.limits) && own.limits.every(validLimitRow))
export const validBudget = (budget: Overview["budget"]) => Array.isArray(budget?.near_budget) &&
  (budget.month_start === undefined || Number.isFinite(Date.parse(budget.month_start))) &&
  (budget.members === undefined || Array.isArray(budget.members) && budget.members.every(validMonth))

/** Today where the month of the limits is counted. It can be another month than in UTC. */
export function limitsToday(overview?: Overview): string {
  try { return dayOf(Date.now(), overview?.budget.month_timezone ?? UTC) } catch { return dayOf(Date.now(), UTC) }
}

export type MonthOf = Pick<Person, "spent" | "pending_cost_rows" | "limits" | "limit_state">

// Each member's spend and limits of this month, which the gateway sends with every
// range. The figures of the range itself, and near_budget with the same total once
// per currency, are other amounts. When the page was left open past the end of that
// month, the spend is unknown. A limit stays the one that the gateway chose, but how
// full it is ends with its own period.
export function memberMonths(overview: Overview | null, today: string, now = Date.now()): Map<string, MonthOf> {
  const budget = overview?.budget
  const monthOver = !!budget && budget.month < today.slice(0, 7)
  const ended = (l: LimitRow) => l.resets_at ? Date.parse(l.resets_at) <= now : monthOver
  return new Map(budget?.members?.map(({ user, ...own }) => {
    const limits = own.limits?.map((l): LimitRow => l.state === "paused" || !ended(l) ? l
      : { ...l, spent: null, held: null, remaining: null, used_percent: null, not_counted: undefined, state: "unknown" })
    const judged = { limits, limit_state: limits?.[0]?.state ?? own.limit_state }
    return [user, monthOver ? judged : { ...own, ...judged }]
  }))
}

/** When the next of the shown limits starts a new period. */
export function nextReset(overview?: Overview, now = Date.now()): number | undefined {
  const ends = (overview?.budget?.members ?? []).flatMap((own) => own.limits ?? []).map((l) => Date.parse(l.resets_at ?? "")).filter((at) => at > now)
  return ends.length ? ends.reduce((a, b) => Math.min(a, b)) : undefined
}

export type LiveBucket = { requests: number; errors: number; failovers: number }
export type LiveUpstream = { upstream_id: string; buckets?: LiveBucket[]; cooldown_remaining_seconds: number | null }
// overall counts attempts sent to providers; requests counts each request once
// by its final status, as the spend block does. The live figures read requests.
export type LiveStats = { from: string; to: string; bucket_seconds: number; overall: LiveBucket[]; requests: LiveBucket[]; upstreams: LiveUpstream[] }

// --- the range -------------------------------------------------------------

export type Range = { from: string; to: string }
export type Preset = "today" | "7d" | "month" | "last-month"
export type RangeChoice = Preset | "custom"
export const PRESETS = ["today", "7d", "month", "last-month"] as const satisfies readonly Preset[]

/** The request records that a number counts. The gateway applies the same rule
 * to the number and to the list. These numbers count administrators' tests,
 * which the records leave out by default. */
export const recordsPath = (filters: Record<string, string>) => "/traces?" + new URLSearchParams({ ...allDates(filters), origin: "all" })

// The ledger counts these ranges in UTC days; the page must not shift them to
// the viewer's own day.

export const endOfMonth = (day: string) => addDays(addMonths(startOfMonth(day), 1), -1)

function validAmounts(values: unknown) {
  if (!values || typeof values !== "object" || Array.isArray(values)) return false
  let sum = 0
  for (const [key, amount] of Object.entries(values)) {
    if (!key.trim() || !Number.isFinite(amount) || amount < 0) return false
    sum += amount
  }
  return Number.isFinite(sum)
}

export function validSpendDays(days: unknown): days is DailyBucket[] {
  if (!Array.isArray(days)) return false
  for (const row of days) {
    if (typeof row?.day !== "string" || !isDay(row.day)) return false
    if (![row.calls, row.errors, row.pending_cost_rows].every(value => Number.isSafeInteger(value) && value >= 0)) return false
    if (row.errors > row.calls || row.pending_cost_rows > row.calls || !validAmounts(row.cost)) return false
    if (row.by_capability !== undefined && !validAmounts(row.by_capability)) return false
  }
  return true
}

export const spanDays = (range: Range) => Math.round((dateFromDay(range.to).getTime() - dateFromDay(range.from).getTime()) / 86_400_000) + 1

// Ledger capabilities read "model:managed/<id>" for admin-managed models; the
// page shows the model id its members know.
export const isModel = (capability: string) => capability.startsWith("model:")
export const modelName = (capability: string) => capability.replace(/^model:/, "").replace(/^managed\//, "")

// What a member asked for, in the words they know: a model reads as its id.
// Anything else keeps its own name, because the page has no catalog to rename it.
export const capabilityLabel = (capability: string) => (isModel(capability) ? modelName(capability) : capability)

export function presetRange(preset: Preset, today: string): Range {
  switch (preset) {
    case "today":
      return { from: today, to: today }
    case "7d":
      return { from: addDays(today, -6), to: today }
    case "month":
      return { from: startOfMonth(today), to: today }
    case "last-month": {
      const last = addMonths(startOfMonth(today), -1)
      return { from: last, to: endOfMonth(last) }
    }
  }
}

// A range in the address bar wins; anything else falls back to the month the
// backend would have answered with anyway.
// The gateway refuses more than five years; fall back rather than show its error.
function withinYears(from: string, to: string, years: number): boolean {
  const limit = new Date(`${from}T00:00:00Z`)
  limit.setUTCFullYear(limit.getUTCFullYear() + years)
  return new Date(`${to}T00:00:00Z`) <= limit
}

export function rangeFromSearch(search: string, today: string): Range {
  const params = new URLSearchParams(search)
  const from = params.get("from") ?? ""
  const to = params.get("to") ?? ""
  if (isDay(from) && isDay(to) && from <= to && withinYears(from, to, 5)) return { from, to }
  return presetRange("month", today)
}

export function rangeSearch(range: Range) {
  return "?" + new URLSearchParams({ from: range.from, to: range.to }).toString()
}

export function rangeChoice(range: Range, today: string): RangeChoice {
  for (const preset of PRESETS) {
    const candidate = presetRange(preset, today)
    if (candidate.from === range.from && candidate.to === range.to) return preset
  }
  return "custom"
}

// --- amounts ---------------------------------------------------------------

// The confirmed USD amount, or null when the figure is not known. A price in
// another currency leaves the total incomplete: the dollar part alone is not
// the total, so the page shows no amount rather than a wrong one. Rows that
// still wait for a price keep their known dollars, and the page says how many
// rows are missing beside the figure.
export function confirmedInCurrency(
  cost: Record<string, number> | undefined,
  pending: number,
  target: string,
): number | null {
  if (!cost || !Number.isFinite(pending)) return null
  const converted = inCurrency(cost, target)
  const currencies = Object.keys(converted)
  if (currencies.some((currency) => currency !== target)) return null
  const amount = converted[target]
  if (pending === 0) return Number.isFinite(amount) ? amount : currencies.length ? null : 0
  return Number.isFinite(amount) && amount > 0 ? amount : null
}

export function confirmedUSD(cost: Record<string, number> | undefined, pending: number): number | null {
  return confirmedInCurrency(cost, pending, "USD")
}

export const hasOtherCurrency = (cost: Record<string, number> | undefined) =>
  Object.keys(inCurrency(cost ?? {}, "USD")).some((currency) => currency !== "USD")

export function formatPercent(value: number, locale: string) {
  return new Intl.NumberFormat(locale, { style: "percent", maximumFractionDigits: 1 }).format(value)
}

// A USD amount, shown in the display currency when the gateway has its rate.
export function formatUSD(value: number) {
  const [[code, amount]] = Object.entries(inDisplay({ USD: value }))
  return formatMoney(amount, code)
}

// --- the request flow map --------------------------------------------------

export type Requester = "group" | "user" | "client"
export type Measure = "calls" | "usd"

type SankeyPart = { label: string; value: number }
export type SankeyNode = {
  key: string
  label: string
  // The name alone, for where the label with its kind does not fit.
  short?: string
  column: 0 | 1 | 2
  value: number
  failed: number
  other: boolean
  // What the node stands for when it collects the rest: its largest members.
  parts: SankeyPart[]
}
export type SankeyLink = { source: number; target: number; value: number }
// One line of the map, the way a table reads it: who asked, which model, who answered.
export type SankeyRow = { key: string; source: string; model: string; target: string; value: number }
export type Sankey = { nodes: SankeyNode[]; links: SankeyLink[]; rows: SankeyRow[]; served: number; running: number; unsent: { cause: string; calls: number }[] }
export type SankeyLabels = { other: string; noGroup: string; groupUnknown?: string; group?: (id: string) => string; unknownClient: string; client?: (name: string) => string; service?: (id: string, account: ServiceAccount) => string; adminGroup: string; unattributed?: string }

const MAX_LEFT_NODES = 6
const MAX_MODEL_NODES = 8
const MAX_ACCOUNT_NODES = 6
const MIN_SHARE = 0.02
const MAX_PARTS = 5

// Group ids are internal slugs. The page shows them the way the classic portal
// does: the local administrator group as its role, other slugs with spaces.
export const groupLabel = (group: string, adminLabel: string) => {
  const name = group.trim()
  if (!name) return ""
  if (name === "tollarch-local-admin") return adminLabel
  return name.replace(/[-_]+/g, " ").replace(/\b[a-z]/g, (c) => c.toUpperCase())
}

// Configured IDs are exact. Show otherwise invisible whitespace rather
// than labelling a real group as an ungrouped request.
const visibleID = (id: string) => id.replace(/\s/g, (c) => `U+${c.charCodeAt(0).toString(16).toUpperCase().padStart(4, "0")}`)

// Match Members. A stored label can itself be "selfhost" or a translated
// default. Only the absence of a name authorizes a localized fallback.
export function overviewGroupNames(
  groups: Group[] | null, adminLabel: string, defaultLabel: string, reserved: string[] = [], history: string[] = [],
) {
  const names = new Map<string, string>()
  const fallback = (id: string) => (id !== "selfhost" && groupLabel(id, adminLabel).trim()) || visibleID(id)
  // Routes can outlive their group. Reserve their labels too.
  for (const id of history) {
    if (id && !names.has(id)) names.set(id, fallback(id))
  }
  for (const { name, display_name } of groups ?? []) {
    names.set(name, display_name?.trim() || (name === "selfhost" ? defaultLabel : fallback(name)))
  }
  const taken = new Set(reserved)
  const ambiguous = new Set(reserved)
  for (const label of names.values()) {
    if (taken.has(label)) ambiguous.add(label)
    taken.add(label)
  }
  for (const [id, label] of names) {
    if (!ambiguous.has(label)) continue
    // A saved name can itself look like a disambiguated label.
    let unique = `${label} (${visibleID(id)})`
    for (let n = 2; taken.has(unique); n++) unique = `${label} (${visibleID(id)}) · ${n}`
    taken.add(unique)
    names.set(id, unique)
  }
  // A failed directory read cannot tell us that the group is unnamed.
  return (id: string, previous?: string) => names.get(id) || previous || fallback(id)
}

// Names the nodes that keep their own place in a column. Everything below the
// share, and everything past the cap, folds into one "other" node, so a long
// tail of thin lines leaves the picture.
function keepTop(totals: Map<string, number>, max: number) {
  const sum = [...totals.values()].reduce((a, b) => a + b, 0) || 1
  const ranked = [...totals.entries()].sort((a, b) => b[1] - a[1])
  const keep = new Set<string>()
  for (const [key, value] of ranked) {
    if (keep.size >= max || value / sum < MIN_SHARE) break
    keep.add(key)
  }
  return (key: string) => (keep.has(key) ? key : null)
}

/** Three columns: who asked, which model, which account answered. */
export function buildSankey(
  stats: FlowStats,
  people: PersonTotal[],
  requester: Requester,
  measure: Measure,
  labels: SankeyLabels,
): Sankey {
  const total = (flows: FlowRow[]) => flows.reduce((sum, flow) => sum + flow.calls, 0)
  // A request that still runs has no answer yet.
  const running = total(stats.flows.filter((flow) => flow.outcome === "running"))
  const served = stats.flows.filter((flow) => flow.outcome !== "unsent" && flow.outcome !== "running")
  const unsent = new Map<string, number>()
  for (const flow of stats.flows) {
    if (flow.outcome === "unsent") unsent.set(flow.cause || "unknown", (unsent.get(flow.cause || "unknown") ?? 0) + flow.calls)
  }
  const value = (flow: FlowRow) => (measure === "calls" ? flow.calls : flow.usd)
  const names = new Map(people.map((person) => [person.user, person.name || person.user]))
  const accounts = new Map(stats.accounts.map((account) => [account.id, account.name]))
  const who = (flow: FlowRow) => {
    // Separate groups can have the same name, including the label for the folded tail.
    if (requester === "group") return flow.group_unknown ? "unknown" : `group:${flow.group}`
    if (requester === "user" && flow.service_account && labels.service) return labels.service(flow.user, flow.service_account)
    if (requester === "user") return names.get(flow.user) ?? flow.user
    return unknownClient(flow.client) ? labels.unknownClient : labels.client?.(flow.client) ?? flow.client
  }
  const sourceLabel = (flow: FlowRow, key: string) => {
    if (requester !== "group") return key
    if (flow.group_unknown) return labels.groupUnknown ?? labels.noGroup
    if (!flow.group) return labels.noGroup
    return (labels.group?.(flow.group) ?? groupLabel(flow.group, labels.adminGroup)) || visibleID(flow.group)
  }

  const left = new Map<string, number>()
  const models = new Map<string, number>()
  const right = new Map<string, number>()
  const unattributedLabel = labels.unattributed ?? labels.unknownClient
  const resolveConnectionKey = (connection: string) => {
    const trimmed = connection.trim()
    if (!trimmed) return "__unattributed__"
    if (accounts.has(trimmed)) return trimmed
    // 剥离历史或未映射的部署前缀，避免在路由图中直接显示内部编号。
    if (trimmed.startsWith("deployment" + ":")) {
      const stripped = trimmed.slice(trimmed.indexOf(":") + 1)
      return accounts.has(stripped) ? stripped : "__unattributed__"
    }
    return trimmed
  }
  const resolveConnectionLabel = (key: string) =>
    key === "__unattributed__" ? unattributedLabel : (accounts.get(key) ?? key)
  const add = (totals: Map<string, number>, key: string, amount: number) => totals.set(key, (totals.get(key) ?? 0) + amount)
  for (const flow of served) {
    add(left, who(flow), value(flow))
    add(models, flow.model, value(flow))
    add(right, resolveConnectionKey(flow.connection), value(flow))
  }
  const keepLeft = keepTop(left, MAX_LEFT_NODES)
  const keepModel = keepTop(models, MAX_MODEL_NODES)
  const keepRight = keepTop(right, MAX_ACCOUNT_NODES)

  const nodes: SankeyNode[] = []
  const index = new Map<string, number>()
  const parts = new Map<number, Map<string, SankeyPart>>()
  const lines = new Map<string, SankeyRow>()
  const node = (column: 0 | 1 | 2, key: string, label: string, short?: string) => {
    const id = `${column}:${key}`
    let at = index.get(id)
    if (at === undefined) {
      at = nodes.length
      index.set(id, at)
      nodes.push({ key, label, short, column, value: 0, failed: 0, other: key === labels.other, parts: [] })
    }
    return at
  }
  // An "other" node keeps the largest things it stands for, so the page can say what is inside it.
  const note = (at: number, label: string, amount: number, key = label) => {
    if (!nodes[at].other) return
    const kept = parts.get(at) ?? new Map<string, SankeyPart>()
    kept.set(key, { label, value: (kept.get(key)?.value ?? 0) + amount })
    parts.set(at, kept)
  }
  const links = new Map<string, SankeyLink>()
  const link = (source: number, target: number, amount: number) => {
    const id = `${source}>${target}`
    const existing = links.get(id) ?? { source, target, value: 0 }
    existing.value += amount
    links.set(id, existing)
  }
  for (const flow of served) {
    const source = who(flow)
    const leftName = sourceLabel(flow, source)
    const connKey = resolveConnectionKey(flow.connection)
    const rightName = resolveConnectionLabel(connKey)
    const leftKey = keepLeft(source) ?? labels.other
    const modelKey = keepModel(flow.model) ?? labels.other
    const rightKey = keepRight(connKey) ?? labels.other
    const from = node(0, leftKey, leftKey === labels.other ? labels.other : leftName, requester === "user" && leftKey === leftName ? flow.service_account?.name : undefined)
    const middle = node(1, modelKey, modelKey)
    const to = node(2, rightKey, rightKey === labels.other ? labels.other : rightName)
    note(from, leftName, value(flow), source)
    note(middle, flow.model, value(flow))
    note(to, rightName, value(flow))
    link(from, middle, value(flow))
    link(middle, to, value(flow))
    for (const at of [from, middle, to]) nodes[at].value += value(flow)
    if (flow.outcome === "error") {
      for (const at of [from, middle, to]) nodes[at].failed += flow.calls
    }
    const line = JSON.stringify([leftKey, modelKey, rightKey])
    const row = lines.get(line) ?? { key: line, source: nodes[from].label, model: modelKey, target: nodes[to].label, value: 0 }
    row.value += value(flow)
    lines.set(line, row)
  }
  for (const [at, kept] of parts) {
    nodes[at].parts = [...kept.values()]
      .sort((a, b) => b.value - a.value || a.label.localeCompare(b.label))
      .slice(0, MAX_PARTS)
  }
  // "Other" sinks to the bottom of its column; the rest keep their size order.
  const order = nodes
    .map((n, i) => ({ n, i }))
    .sort((x, y) => x.n.column - y.n.column || Number(x.n.other) - Number(y.n.other) || y.n.value - x.n.value)
  const remap = new Map(order.map((entry, position) => [entry.i, position]))
  return {
    nodes: order.map((entry) => entry.n),
    links: [...links.values()]
      .filter((l) => l.value > 0)
      .map((l) => ({ source: remap.get(l.source)!, target: remap.get(l.target)!, value: l.value })),
    rows: [...lines.values()].filter((row) => row.value > 0).sort((a, b) => b.value - a.value),
    served: total(served),
    running,
    unsent: [...unsent].map(([cause, calls]) => ({ cause, calls })).sort((a, b) => b.calls - a.calls),
  }
}

// --- accounts and their state ----------------------------------------------

// The states of a route whose key stops it.
const CREDENTIAL_ERROR_STATES = new Set([
  "credential_error",
  "unopenable_credential",
  "credential_paused",
  "missing_credential",
  "missing_seal_key",
  "credential_origin_mismatch",
])

export const isCredentialErrorState = (state?: string) => !!state && CREDENTIAL_ERROR_STATES.has(state)

// --- member limits ----------------------------------------------------------

export type MemberLimit = { limit: number | null; source: string; otherCurrency: boolean }
export type MemberMonthlyLimit = { limit: number | null; currency: string; source: string; unknown?: boolean }

export function memberMonthlyLimits(people: Person[], groups: Group[]) {
  const byGroup = new Map(groups.map((group) => [group.name, group.budget ?? {}]))
  const preferred = displayCurrency()
  return new Map<string, MemberMonthlyLimit>(
    people.map((person) => {
      if (person.monthly_budget_unknown) return [person.user, { limit: null, currency: preferred, source: "", unknown: true }] as const
      if (person.monthly_budget && Object.keys(person.monthly_budget).length > 0) {
        const entries = Object.entries(person.monthly_budget).filter(
          ([cur, val]) => /^[A-Z]{3}$/.test(cur) && typeof val === "number" && Number.isFinite(val) && val >= 0,
        )
        const picked =
          entries.find(([cur]) => cur === preferred) ??
          entries.find(([cur]) => cur === "USD") ??
          entries[0]
        return [
          person.user,
          picked
            ? { limit: picked[1], currency: picked[0], source: "personal" }
            : { limit: null, currency: preferred, source: "personal" },
        ] as const
      }
      let best: { limit: number; currency: string; source: string; rank: number } | null = null
      for (const name of person.groups_unknown ? [] : person.groups ?? []) {
        const budget = byGroup.get(name) ?? {}
        for (const [cur, val] of Object.entries(budget)) {
          if (!/^[A-Z]{3}$/.test(cur) || typeof val !== "number" || !Number.isFinite(val) || val <= 0) continue
          const converted = inCurrency({ [cur]: val }, preferred)[preferred]
          const rank = converted ?? val
          if (!best || rank > best.rank || (rank === best.rank && cur === preferred && best.currency !== preferred)) {
            best = { limit: val, currency: cur, source: name, rank }
          }
        }
      }
      return [
        person.user,
        best
          ? { limit: best.limit, currency: best.currency, source: best.source }
          : { limit: null, currency: preferred, source: "" },
      ] as const
    }),
  )
}

// The monthly USD limit a person inherits from their groups: the largest one
// wins, and the group it comes from is named beside it.
export function memberLimits(people: Person[], groups: Group[]) {
  const byGroup = new Map(groups.map((group) => [group.name, group.budget ?? {}]))
  return new Map(
    people.map((person) => {
      if (person.monthly_budget && Object.keys(person.monthly_budget).length > 0) {
        const usd = person.monthly_budget.USD
        const other = Object.entries(person.monthly_budget).some(([currency, value]) => currency !== "USD" && value >= 0)
        return [
          person.user,
          {
            limit: typeof usd === "number" && Number.isFinite(usd) && usd >= 0 ? usd : null,
            source: "personal",
            otherCurrency: other,
          },
        ] as const
      }
      let limit: number | null = null
      let source = ""
      let otherCurrency = false
      for (const name of person.groups ?? []) {
        const budget = byGroup.get(name) ?? {}
        if (Object.entries(budget).some(([currency, value]) => currency !== "USD" && value > 0)) otherCurrency = true
        if (budget.USD > 0 && (limit === null || budget.USD > limit)) {
          limit = budget.USD
          source = name
        }
      }
      return [person.user, { limit, source, otherCurrency }] as const
    }),
  )
}

// --- the last hour ----------------------------------------------------------

export const LIVE_BUCKETS = 60

// The live strip only shows what the backend measured: an hour of whole
// minutes. Anything else is a failed read, not an empty chart.
export function liveReading(data: LiveStats) {
  const start = Date.parse(data.from)
  const size = data.bucket_seconds
  const buckets: (LiveBucket | null)[] = Array.from({ length: LIVE_BUCKETS }, (_, i) =>
    Array.isArray(data.requests) && data.requests.length === LIVE_BUCKETS ? data.requests[i] : null,
  )
  const sum = (key: keyof LiveBucket) =>
    buckets.every((bucket) => Number.isSafeInteger(bucket?.[key]) && (bucket?.[key] ?? -1) >= 0)
      ? buckets.reduce((total, bucket) => total + (bucket?.[key] ?? 0), 0)
      : null
  const requests = sum("requests")
  const errors = sum("errors")
  return {
    buckets,
    times: buckets.map((_, i) => (Number.isFinite(start) && size === 60 ? start + i * size * 1000 : null)),
    requests,
    rate: requests !== null && requests > 0 && errors !== null && errors <= requests ? errors / requests : null,
    failovers: sum("failovers"),
  }
}

export function isLiveHour(data: LiveStats) {
  const from = Date.parse(data.from)
  const to = Date.parse(data.to)
  return Array.isArray(data.requests) && data.requests.length === LIVE_BUCKETS && data.bucket_seconds === 60 && Number.isFinite(from) && to - from === 3_600_000
}

// A Chinese character is almost twice as wide as a Latin one.
const cells = (text: string) => Array.from(text).reduce((n, c) => n + (c >= "\u2e80" ? 1.8 : 1), 0)

export function fitLabel(label: string, maxChars: number, short = label) {
  if (maxChars < 8 || cells(label) <= maxChars) return label
  if (cells(short) <= maxChars) return short
  const chars = Array.from(short)
  for (let kept = chars.length - 1; kept > 2; kept--) {
    const head = Math.ceil(kept * 0.6)
    const cut = `${chars.slice(0, head).join("")}…${chars.slice(head - kept).join("")}`
    if (cells(cut) <= maxChars) return cut
  }
  return label
}
