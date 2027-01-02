import { validPlace, type Place } from "@/components/ip-place"
import { dayFromDate } from "@/lib/time"
import type { MessageKey } from "@/i18n/en"
import { currencyCode, displayCurrency, inCurrency, money as showMoney, validCost } from "@/lib/currency"
import type { Price } from "../models/data"
import { capabilityLabel, confirmedUSD, formatUSD, groupLabel } from "../overview/overview-data"

const wildcards = new Map<string, MessageKey>([
  ["model", "people.models"], ["tool", "people.tools"], ["mcp", "people.mcp"],
  ["skill", "people.skills"], ["sandbox", "people.sandboxes"],
])

// Keep a supplier restriction visible. A supplier wildcard never grants the entire kind.
export function permissionLabel(value: string, t: (key: MessageKey, ...args: string[]) => string) {
  if (value === "tool:web-search") return t("people.webSearch")
  if (value === "*") return t("people.any")
  if (value === "model:managed/*") return t("people.managedModels")
  if (value === "model:upstream/*") return t("people.configModels")
  const match = /^([^:/]+):(?:([^*]+)\/)?\*$/.exec(value)
  if (!match) return capabilityLabel(value)
  const key = wildcards.get(match[1])
  if (!key) return value
  return match[2] ? t("people.from", match[2], t(key)) : t(key)
}

const joinedBy = ["config", "local_account", "single_sign_on"] as const
export type Person = {
  user: string; name: string; email?: string; source: string; disabled?: string; groups: string[] | null
  joined?: (typeof joinedBy)[number]; added_at?: string
  group_sources?: Record<string, ("sign_in" | "manual")[]>; groups_unknown?: boolean
  admin?: boolean; calls: number; spent: Record<string, number>; monthly_budget?: Record<string, number>; monthly_budget_source?: Record<string, "personal" | "group" | "everyone">; pending_cost_rows: number; last_seen?: string; config_keys?: string[]
  limits?: MemberLimit[]; limit_state?: LimitState; last_client?: string; unpriced_requests?: number
  estimated_requests?: number
  last_refusal?: Refusal
  /** What administrator tests of this person cost, which is no part of spent. */
  test_cost?: Record<string, number>
}
const refusalCauses = ["limit", "key_limit", "spending_paused", "unknown"] as const
/** A limit refused the last request, or its attempt evidence is unreadable. */
export type Refusal = { request_id: string; cause: (typeof refusalCauses)[number] }
// The gateway's verdict: a page shows it and never works it out again.
export type LimitState = "paused" | "reached" | "near" | "unknown" | "ok" | "none" | "exempt"
export type MemberLimit = {
  layer: string; label?: string; group?: string; period: Period; currency: string; limit: number
  spent: number | null; held: number | null; remaining?: number | null; used_percent: number | null; state: LimitState; unpriced_requests: number
  /** The percentage leaves out a request: its cost is unknown and it holds no money. */
  used_is_lower_bound?: boolean
  /** What the person spent in the period beside spent: it counts toward no limit. */
  not_counted?: Record<string, number>
  /** The period that the limit counts, end excluded. */
  starts_at?: string; resets_at?: string
}
export type NamedAccount = { id: string; name: string }
export type People = { people: Person[]; service_accounts?: NamedAccount[]; everyone_limit_set?: boolean; limits_timezone?: string
  /** When this month started, if that was not on its first day. */
  month_start?: string; usage_period?: { from: string; to: string } }
export type Group = { name: string; admin: boolean; members: string[]; allow: string[] | null; budget?: Record<string, number>
  source?: "config" | "console"; joined_by?: string[]; members_unknown?: number; limits?: Limit[] | null
  access?: GroupAccess; member_limits?: (Limit & { layer: "group" | "everyone" })[] }
// What the gateway lets the members of a group use. "All", a whole provider and a pattern include models added later.
// The configuration file allows the configured ones. The revision goes back with a change.
export type GroupAccess = { web_search?: boolean; search_configured?: boolean; search_available?: boolean; all_models: boolean; providers: { id: string; name?: string }[]; patterns: string[]; models: string[]; configured: string[]
  other: string[]; revision: string }
/** A model of the configuration file. */
export type ConfiguredModel = { public_model: string; display_name?: string; family?: string; model_type?: string; retired?: boolean; context?: number; price: Price | null }
export type Grant = { user: string; name?: string; capability: string; by: string; at: string; revision: string }
export type Entitlements = { groups: Group[]; grants: Grant[]; default_groups?: string[]; configured_models?: ConfiguredModel[] }
export type Key = { id: string; name: string; prefix: string; service_account?: boolean; last_used_at?: string; last_client?: string; last_used_ip?: string; last_used_ip_location?: Place
  expires_at?: string | null; allowed_models?: string[] | null; sub_budget_micros?: number | null; sub_budget_currency?: string | null; ip_allowlist_cidr?: string | null; limits_unreadable?: boolean }
export type ServiceReview = {
  month_start: string; month_end?: string; last_request_at?: string; calls: number; spent: Record<string, number>; unknown_costs: number
  limits: MemberLimit[]; limit_state: LimitState; billing_group?: { id: string; name: string }
  last_refusal?: Refusal
}
export type Service = { id: string; name: string; owner: string; disabled: boolean; revision: number; groups: string[]; keys: Key[]
  needs_owner?: boolean; needs_delegation?: boolean; owner_unknown?: boolean; review?: ServiceReview }

const strings = (v: unknown) => Array.isArray(v) && v.every((s) => typeof s === "string")
const optional = (v: unknown) => v === undefined || typeof v === "string"
const count = (v: number) => Number.isSafeInteger(v) && v >= 0
const optionalCount = (v: number | undefined) => v === undefined || count(v)
// A path segment containing dots alone can change the API target after URL normalization.
const id = (s: string) => typeof s === "string" && !!s && s !== "." && s !== ".."
const limitStates: readonly unknown[] = ["paused", "reached", "near", "unknown", "ok", "none", "exempt"]
const countOrNull = (v: number | null) => v === null || count(v)
export const validLimitRow = (l: MemberLimit) => typeof l?.layer === "string" && optional(l.label) && optional(l.group) && periods.includes(l.period)
  && money({ amount: l.limit, currency: l.currency }) && [l.spent, l.held, l.used_percent].every(countOrNull)
  && (l.remaining === undefined || countOrNull(l.remaining)) && limitStates.includes(l.state) && count(l.unpriced_requests)
  && optional(l.starts_at) && optional(l.resets_at) && (l.used_is_lower_bound === undefined || typeof l.used_is_lower_bound === "boolean") && validCost(l.not_counted)
const validRefusal = (r?: Refusal) => r === undefined || id(r?.request_id) && refusalCauses.includes(r.cause)
export const validPeople = (d: People) => Array.isArray(d?.people)
  && (d.service_accounts === undefined || (Array.isArray(d.service_accounts) && d.service_accounts.every((a) => id(a?.id) && typeof a.name === "string")))
  && (d.everyone_limit_set === undefined || typeof d.everyone_limit_set === "boolean")
  && optional(d.limits_timezone) && (d.month_start === undefined || isTime(d.month_start))
  && (d.usage_period === undefined || !!d.usage_period && isTime(d.usage_period.from) && isTime(d.usage_period.to)
    && Date.parse(d.usage_period.to) > Date.parse(d.usage_period.from))
  && d.people.every((p) =>
  id(p?.user) && typeof p.name === "string" && typeof p.source === "string" && (p.admin === undefined || typeof p.admin === "boolean") && [p.email, p.last_seen, p.disabled, p.last_client, p.added_at].every(optional) && (p.joined === undefined || joinedBy.includes(p.joined))
  && (p.groups === null || strings(p.groups)) && (!p.group_sources || Object.values(p.group_sources).every(strings)) && (!p.config_keys || strings(p.config_keys))
  && (!p.limits || (Array.isArray(p.limits) && p.limits.every(validLimitRow)))
  && (p.limit_state === undefined || limitStates.includes(p.limit_state)) && optionalCount(p.unpriced_requests) && optionalCount(p.estimated_requests) && validRefusal(p.last_refusal)
  && count(p.calls) && count(p.pending_cost_rows) && !!p.spent && typeof p.spent === "object" && !Array.isArray(p.spent)
  && Object.values(p.spent).every(Number.isFinite) && validCost(p.test_cost)
  && (!p.monthly_budget || (typeof p.monthly_budget === "object" && !Array.isArray(p.monthly_budget) && Object.values(p.monthly_budget).every((v) => Number.isFinite(v) && v >= 0)))
  && (!p.monthly_budget_source || (typeof p.monthly_budget_source === "object" && !Array.isArray(p.monthly_budget_source) && Object.values(p.monthly_budget_source).every((v) => v === "personal" || v === "group" || v === "everyone"))))
const validAccess = (a: GroupAccess) => typeof a?.all_models === "boolean" && (a.web_search === undefined && a.search_configured === undefined || typeof a.web_search === "boolean" && typeof a.search_configured === "boolean") && [a.models, a.configured, a.patterns, a.other].every(strings) && typeof a.revision === "string"
  && Array.isArray(a.providers) && a.providers.every((p) => id(p?.id) && optional(p.name))
export const validEntitlements = (d: Entitlements) => Array.isArray(d?.groups) && Array.isArray(d.grants)
  && (!d.configured_models || (Array.isArray(d.configured_models) && d.configured_models.every((m) => id(m?.public_model))))
  && (!d.default_groups || strings(d.default_groups)) && d.groups.every((g) => id(g?.name) && typeof g.admin === "boolean"
    && strings(g.members) && (!g.limits || validQuota({ revision: 0, limits: g.limits }))
    && (!g.access || validAccess(g.access)) && (!g.member_limits || validQuota({ revision: 0, limits: g.member_limits })) && (g.allow === null || strings(g.allow)) && (!g.joined_by || strings(g.joined_by)))
  && d.grants.every((g) => id(g?.user) && optional(g.name) && typeof g.capability === "string"
    && g.capability.split("/").every(id) && id(g.revision) && typeof g.by === "string" && typeof g.at === "string")
export const validKeys = (d: { keys: Key[] }) => Array.isArray(d?.keys) && d.keys.every((k) =>
  id(k?.id) && typeof k.name === "string" && typeof k.prefix === "string" && optional(k.last_used_at) && optional(k.last_client)
  && (k.last_used_ip === undefined || typeof k.last_used_ip === "string") && validPlace(k.last_used_ip_location)
  && (k.expires_at == null || (typeof k.expires_at === "string" && Number.isFinite(Date.parse(k.expires_at))))
  && (k.allowed_models == null || (Array.isArray(k.allowed_models) && k.allowed_models.every((m) => typeof m === "string" && !!m.trim())))
  && (k.sub_budget_micros == null || (Number.isSafeInteger(k.sub_budget_micros) && k.sub_budget_micros >= 0))
  && (k.sub_budget_currency == null || /^[A-Z]{3}$/.test(k.sub_budget_currency))
  && (k.ip_allowlist_cidr == null || typeof k.ip_allowlist_cidr === "string")
  && (k.limits_unreadable === undefined || typeof k.limits_unreadable === "boolean"))
export type ServiceApplication = { id: string; name: string; requester: string; status: "pending"; revision: number }
export type ServiceDirectory = { service_accounts: Service[]; requests?: ServiceApplication[] | null }
export const validServices = (d: ServiceDirectory) => Array.isArray(d?.service_accounts)
  && (d.requests == null || (Array.isArray(d.requests) && d.requests.every(r =>
    id(r?.id) && id(r.name) && id(r.requester) && r.status === "pending" && count(r.revision) && r.revision > 0)))
  && d.service_accounts.every((s) => id(s?.id) && id(s.name) && (s.owner === "" || id(s.owner)) && count(s.revision) && typeof s.disabled === "boolean"
    && (s.needs_owner === undefined || typeof s.needs_owner === "boolean")
    && (s.needs_delegation === undefined || typeof s.needs_delegation === "boolean")
    && (s.owner_unknown === undefined || typeof s.owner_unknown === "boolean") && strings(s.groups) && validKeys(s))

// A review failure should never prevent the administrator from disabling an account.
export function validServiceReview(r?: ServiceReview): r is ServiceReview {
  return !!r && typeof r.month_start === "string" && isTime(r.month_start)
    && (r.month_end === undefined || isTime(r.month_end) && Date.parse(r.month_end) > Date.parse(r.month_start))
    && (r.last_request_at === undefined || (typeof r.last_request_at === "string" && isTime(r.last_request_at)))
    && count(r.calls) && count(r.unknown_costs) && r.spent !== undefined && validCost(r.spent)
    && Object.keys(r.spent).every(currencyCode) && limitStates.includes(r.limit_state)
    && Array.isArray(r.limits) && r.limits.every((l) => validLimitRow(l) && ["person", "group", "group_pool"].includes(l.layer))
    && validRefusal(r.last_refusal) && (r.billing_group === undefined || (id(r.billing_group?.id) && id(r.billing_group.name)))
}

/** Remove only the reviewed grant, or undo the approval of one inbox request. */
export function grantPath(...args: [Pick<Grant, "user" | "capability" | "revision">] | [Pick<Grant, "user" | "capability">, string]) {
  const g = args[0]
  const query = new URLSearchParams(args.length === 1 ? { revision: args[0].revision } : { request: args[1] })
  return "/admin/api/grants/" + [g.user,...g.capability.split("/")].map(encodeURIComponent).join("/") + "?" + query
}
export function linkURL(value: string, flow: "accept" | "reset") {
  try {
    const url = new URL(value)
    if (/^https?:$/.test(url.protocol) && !url.username && !url.password && !url.search && url.pathname === "/invite/" + flow && url.hash) return url.href
  } catch { /* A malformed response must never be copied. */ }
  return ""
}

// Limits that need attention come first, then members without one, then the rest by
// usage. A disabled member cannot spend, so they come last.
const urgency = (p: Person) => {
  if (p.disabled) return 4
  switch (p.limit_state) {
    case "paused": case "reached": return 0
    case "near": return 1
    case "none": case "exempt": return 2
    default: return 3
  }
}

/** What stands below the name of a member: the email, or the ID when the email is the name. */
export const belowName = (p: Pick<Person, "user" | "name" | "email">) => p.email && p.email !== p.name ? p.email : p.user

export function directory(people: Person[], group: string, search: string, groupName = (id: string) => id) {
  const term = search.trim().toLocaleLowerCase()
  const spent = (p: Person) => confirmedUSD(p.spent, p.pending_cost_rows) ?? -1
  return people.filter((p) => (!group || p.groups?.includes(group)) &&
    [p.name,p.email,p.user,...(p.groups ?? []).flatMap((g) => [g, groupName(g)])].join(" ").toLocaleLowerCase().includes(term))
    .sort((a, b) => {
      const rank = urgency(a) - urgency(b)
      const closer = urgency(a) === 1 ? (b.limits?.[0]?.used_percent ?? 0) - (a.limits?.[0]?.used_percent ?? 0) : 0
      return rank || closer || spent(b) - spent(a)
    })
}

export function membersCSV(people: Person[], admin: string) {
  const cell = (v: string | number | undefined) => {
    const text = String(v ?? "")
    return '"' + (/^\s*[=+@-]|^[\t\r\n]/.test(text) ? "'" : "") + text.replaceAll('"', '""') + '"'
  }
  return [["Name","Email","Groups","Requests","Last request"], ...people.map((p) => [p.name,p.email,
    p.groups?.map((g) => groupLabel(g,admin)).join(", "),p.calls,p.last_seen])].map((row) => row.map(cell).join(",")).join("\r\n")
}

export const periods = ["daily", "weekly", "monthly"] as const
export const formPeriods = ["monthly", "weekly", "daily"] as const
export type Period = (typeof periods)[number]
// An unlimited entry is a personal choice: it has no amount and no currency.
type Limit = { amount: number; currency: string; period: Period; unlimited?: boolean }
export type Quota = { revision: number; limits: Limit[] }
// The limits of a member or a group. While paused they are the ones that return,
// or null when an older version did not keep them.
export type PausableQuota = { revision: number; limits: Limit[] | null; paused: boolean }
/** What the gateway lets one member use now, and everything that gives it. */
export type MemberAccess = { disabled: boolean; groups_unknown: boolean
  models: { id: string; groups: string[]; grant: boolean; administrator: boolean }[] }
export const validMemberAccess = (a: MemberAccess) => typeof a?.disabled === "boolean" && typeof a.groups_unknown === "boolean"
  && Array.isArray(a.models) && a.models.every((m) => id(m?.id) && strings(m.groups) && typeof m.grant === "boolean" && typeof m.administrator === "boolean")

export type Hold = { request_id: string; amount: number; currency: string; held_until: string }
export type ListedHold = Hold & { state: "running" | "unconfirmed"; model?: string; started_at: string; ended_at?: string }
const money = (v: Pick<Limit, "amount" | "currency">) => count(v?.amount) && typeof v.currency === "string" && /^[A-Z]{3}$/.test(v.currency)
const isTime = (v: string) => Number.isFinite(Date.parse(v))
export const validHolds = (d: { holds: ListedHold[] }) => Array.isArray(d?.holds)
  && d.holds.every((h) => money(h) && id(h.request_id) && isTime(h.held_until) && isTime(h.started_at) && optional(h.model)
    && (h.state === "running" || h.state === "unconfirmed"))
export const validQuota = (q: Quota) => count(q?.revision) && Array.isArray(q.limits)
  && q.limits.every((l) => periods.includes(l?.period) && (l.unlimited ? !l.amount && !l.currency : money(l)))
  && new Set(q.limits.map((l) => l.period + l.currency)).size === q.limits.length

export const validPausable = (q: PausableQuota) => typeof q?.paused === "boolean"
  && (q.limits === null ? q.paused && count(q.revision) : validQuota({ revision: q.revision, limits: q.limits }))

// The API stores integer millionths. In particular the largest safe value
// would lose a digit if divided by 1e6 before being converted to a string.
export function decimal(amount?: number) {
  if (amount === undefined) return ""
  const text = String(amount).padStart(7, "0")
  return text.slice(0, -6) + ("." + text.slice(-6)).replace(/0+$/, "").replace(/\.$/, "")
}

export function parseMicros(text: string): number | null {
  const trimmed = text.trim()
  if (trimmed === "") return 0
  if (!/^\d+(?:\.\d{1,6})?$/.test(trimmed)) return null
  const [whole, part = ""] = trimmed.split(".")
  const amount = Number(whole + part.padEnd(6, "0"))
  return count(amount) ? amount : null
}

export function quotaWrite(saved: Quota, changes: Record<string, string>): Quota | null {
  let limits: Limit[] = saved.limits.map(({ period, currency, amount, unlimited }) => ({ period, currency, amount, ...(unlimited && { unlimited }) }))
  for (const [key, text] of Object.entries(changes)) {
    const period = periods.find((p) => key === p + key.slice(-3))
    if (!period) return null
    const index = limits.findIndex((l) => l.period + l.currency === key)
    if (index >= 0) limits.splice(index, 1)
    if (text === "") continue
    limits = limits.filter((l) => l.period !== period || !l.unlimited)
    if (!/^\d+(?:\.\d{1,6})?$/.test(text)) return null
    const [whole, part = ""] = text.split(".")
    limits.push({ period, currency: key.slice(-3), amount: Number(whole + part.padEnd(6, "0")) })
  }
  const result = { revision: saved.revision, limits }
  return validQuota(result) ? result : null
}


export function hasZeroAmountInput(values: Iterable<string | undefined>): boolean {
  for (const raw of values) {
    if (raw === undefined) continue
    const trimmed = raw.trim()
    if (trimmed !== "" && /^0+(?:\.0+)?$/.test(trimmed)) return true
  }
  return false
}

export function amountsWrite(saved: Quota, currency: string, changes: Record<string, string>): Quota | null {
  if (hasZeroAmountInput(Object.values(changes))) return null
  const activeBase: Quota = {
    revision: saved.revision,
    limits: saved.limits.filter((l) => l.unlimited || l.amount > 0 && (l.currency === currency || !convertible(l.currency, currency))),
  }
  return quotaWrite(activeBase, changes)
}

export const sameLimits = (a: Quota, b: Quota) => {
  const key = (q: Quota) => q.limits.map((l) => [l.period, l.currency, l.amount, !!l.unlimited].join()).sort().join("|")
  return key(a) === key(b)
}

// The default for everyone with the edited periods. An empty amount removes one.
export function everyoneWrite(saved: Quota, changes: Partial<Record<Period, string>>): Quota | null {
  if (hasZeroAmountInput(Object.values(changes))) return null
  const code = displayCurrency()
  return quotaWrite(limitsInDisplay(saved), Object.fromEntries(Object.entries(changes).map(([p, v]) => [p + code, (v ?? "").trim()])))
}

export type AffectedMember = { user: string; name: string; refused: boolean; period?: Period; currency?: string; used?: number }
/** Whom other limits per member would reach. newly_refused leaves out those whom a limit refuses already. */
export type LimitEffect = { affected: number; refused: number; newly_refused: number; unlimited: number; unknown: number; members: AffectedMember[] }
export type EveryoneEffect = LimitEffect & { without_limit: number; service_accounts_without_limit: { id: string; name: string }[] }
export const validLimitEffect = (e: LimitEffect) =>
  [e?.affected, e?.refused, e?.newly_refused, e?.unlimited, e?.unknown].every(count)
  && Array.isArray(e.members) && e.members.every((m) => id(m?.user) && typeof m.name === "string" && typeof m.refused === "boolean"
    && (m.used === undefined || (count(m.used) && !!m.currency && !!m.period && periods.includes(m.period))))
export const validEveryoneEffect = (e: EveryoneEffect) => validLimitEffect(e) && count(e.without_limit)
  && Array.isArray(e.service_accounts_without_limit) && e.service_accounts_without_limit.every((s) => id(s?.id) && typeof s.name === "string")

const convertible = (from: string, to: string) => !!inCurrency({ [from]: 1 }, to)[to]

// Saved limits in the display currency, rounded to the micro-unit. A limit whose
// currency has no rate keeps its own currency so a later save does not drop it.
export function limitsInDisplay(saved: Quota): Quota {
  const target = displayCurrency()
  const limits: Quota["limits"] = []
  for (const l of saved.limits) {
    const converted = l.amount > 0 && l.currency !== target && convertible(l.currency, target)
    const next = converted ? { ...l, currency: target, amount: Math.round(inCurrency({ [l.currency]: l.amount }, target)[target]) } : l
    if (!limits.some((x) => x.period === next.period && x.currency === next.currency)) limits.push(next)
  }
  return { ...saved, limits }
}

export type BudgetPool = {
  group_id: string
  name: string
  shared_pool_enabled: boolean
  shared_pool_currency?: string
  shared_pool_daily_micros: number
  shared_pool_weekly_micros: number
  shared_pool_monthly_micros: number
  spent_daily_micros?: number
  spent_weekly_micros?: number
  spent_monthly_micros?: number
  held_daily_micros?: number
  held_weekly_micros?: number
  held_monthly_micros?: number
  /** The gateway's verdict on each amount that is set. */
  daily_state?: LimitState
  weekly_state?: LimitState
  monthly_state?: LimitState
  revision?: number
  created_at?: string
  updated_at?: string
}

export type BudgetPoolWrite = {
  /** The version that the change is based on, 0 for a first shared limit. */
  revision?: number
  name: string
  shared_pool_enabled: boolean
  shared_pool_currency?: string
  shared_pool_daily_micros: number
  shared_pool_weekly_micros: number
  shared_pool_monthly_micros: number
}

export const validBudgetPool = (p: BudgetPool) =>
  !!p && id(p.group_id) && typeof p.name === "string" && typeof p.shared_pool_enabled === "boolean"
  && (p.shared_pool_currency === undefined || /^[A-Z]{3}$/.test(p.shared_pool_currency))
  && count(p.shared_pool_daily_micros) && count(p.shared_pool_weekly_micros) && count(p.shared_pool_monthly_micros)
  && [p.spent_daily_micros, p.spent_weekly_micros, p.spent_monthly_micros, p.held_daily_micros, p.held_weekly_micros, p.held_monthly_micros, p.revision].every(optionalCount)
  && [p.daily_state, p.weekly_state, p.monthly_state].every((s) => s === undefined || limitStates.includes(s))

/** A proposed shared limit with what counts toward it now. blocks: saving refuses requests that are accepted now. */
export type BudgetPoolPreview = BudgetPool & { blocks: boolean }
export const validBudgetPoolPreview = (p: BudgetPoolPreview) => validBudgetPool(p) && typeof p.blocks === "boolean"

export const validBudgetPools = (d: { pools: BudgetPool[] }) =>
  Array.isArray(d?.pools) && d.pools.every(validBudgetPool)

/** One amount of a shared limit and everybody behind it, the highest amount first. */
export type SharedUse = MemberLimit & { callers: { user: string; spent: number | null; held: number | null; unpriced_requests: number }[] }
export const validSharedUse = (d: { limits: SharedUse[] }) => Array.isArray(d?.limits) && d.limits.every((l) => validLimitRow(l)
  && Array.isArray(l.callers) && l.callers.every((c) => id(c?.user) && countOrNull(c.spent) && countOrNull(c.held) && count(c.unpriced_requests)))

/** The panel with the limits of a group. */
export const groupLimits = (group: string, mode: "pool" | "limits") => "/people?groups&" + new URLSearchParams({ budget: group, mode })

// A saved pool's caps in the display currency when its currency has a rate.
export function poolInDisplay(pool: BudgetPool): BudgetPool {
  const from = pool.shared_pool_currency || "USD", to = displayCurrency()
  if (from === to || !convertible(from, to)) return pool
  const at = (micros: number) => Math.round(inCurrency({ [from]: micros }, to)[to])
  return {
    ...pool, shared_pool_currency: to,
    shared_pool_daily_micros: at(pool.shared_pool_daily_micros),
    shared_pool_weekly_micros: at(pool.shared_pool_weekly_micros),
    shared_pool_monthly_micros: at(pool.shared_pool_monthly_micros),
  }
}

export function poolWrite(
  name: string,
  enabled: boolean,
  edits: Partial<Record<Period, string>>,
  saved?: BudgetPool,
  currency?: string,
): BudgetPoolWrite | null {
  if (hasZeroAmountInput(Object.values(edits))) return null
  if (currency !== undefined && !/^[A-Z]{3}$/.test(currency)) return null
  const resolve = (period: Period, current: number) => {
    if (edits[period] === undefined) return current
    return parseMicros(edits[period])
  }
  const savedCur = saved?.shared_pool_currency || "USD"
  const sameCurrency = currency === undefined || !saved || currency === savedCur
  const daily = resolve("daily", sameCurrency ? (saved?.shared_pool_daily_micros ?? 0) : 0)
  const weekly = resolve("weekly", sameCurrency ? (saved?.shared_pool_weekly_micros ?? 0) : 0)
  const monthly = resolve("monthly", sameCurrency ? (saved?.shared_pool_monthly_micros ?? 0) : 0)
  if (daily === null || weekly === null || monthly === null) return null
  const out: BudgetPoolWrite = {
    name: name.trim() || saved?.name || "",
    shared_pool_enabled: enabled,
    shared_pool_daily_micros: daily,
    shared_pool_weekly_micros: weekly,
    shared_pool_monthly_micros: monthly,
  }
  if (currency !== undefined) out.shared_pool_currency = currency
  else if (saved?.shared_pool_currency) out.shared_pool_currency = saved.shared_pool_currency
  return out
}

export type PoolTone = "success" | "warning" | "destructive"

const poolTone = (state?: LimitState): PoolTone =>
  state === "reached" ? "destructive" : state === "near" ? "warning" : "success"

export function formatMicrosUSD(micros: number) {
  return formatUSD(Math.max(0, micros) / 1_000_000)
}

export function formatPoolMicros(micros: number, currency = "USD") {
  return showMoney(Math.max(0, micros) / 1_000_000, currency || "USD")
}

// "128.81 / 500.00 CNY": two amounts of one currency, which is named once.
export function amountPair(used: number, limit: number, currency = "USD") {
  const a = formatPoolMicros(used, currency), b = formatPoolMicros(limit, currency)
  const code = / [A-Z]{3}$/.exec(b)?.[0]
  return (code && a.endsWith(code) ? a.slice(0, -code.length) : a) + " / " + b
}

export type PoolMeter = {
  period: Period
  capMicros: number
  usedMicros: number
  pct: number
  tone: PoolTone
  known: boolean // false when the gateway could not add up what was used
}

export const poolPeriods: readonly Period[] = ["daily", "weekly", "monthly"]

export type BudgetPreset = {
  id: "50" | "150" | "400" | "unlimited"
  monthlyUSD: number | null
  monthlyAmount?: number | null
  label?: string
  /** The monthly limit this preset sets; empty clears it. */
  monthly: string
}

export const budgetPresets: readonly BudgetPreset[] = [
  { id: "50", monthlyUSD: 50, monthlyAmount: 50, label: "$50", monthly: "50" },
  { id: "150", monthlyUSD: 150, monthlyAmount: 150, label: "$150", monthly: "150" },
  { id: "400", monthlyUSD: 400, monthlyAmount: 400, label: "$400", monthly: "400" },
  { id: "unlimited", monthlyUSD: null, monthlyAmount: null, monthly: "" },
]

function roundPresetAmount(raw: number): number {
  if (!Number.isFinite(raw) || raw <= 0) return 50
  if (raw < 10) return Math.max(1, Math.round(raw))
  const exp = 10 ** Math.max(0, Math.floor(Math.log10(raw)) - 1)
  return Math.max(10, Math.round(raw / exp) * exp)
}

export function presetsForCurrency(currency = displayCurrency()): readonly BudgetPreset[] {
  const code = /^[A-Z]{3}$/.test(currency) ? currency : "USD"
  if (code === "USD") return budgetPresets
  const tiers: readonly ("50" | "150" | "400")[] = ["50", "150", "400"]
  const bases = [50, 150, 400]
  return [
    ...tiers.map((id, idx) => {
      const converted = inCurrency({ USD: bases[idx] }, code)[code]
      const amt = converted != null && converted > 0 ? roundPresetAmount(converted) : bases[idx]
      return {
        id,
        monthlyUSD: bases[idx],
        monthlyAmount: amt,
        label: `${amt.toLocaleString("en-US")} ${code}`,
        monthly: String(amt),
      }
    }),
    { id: "unlimited", monthlyUSD: null, monthlyAmount: null, monthly: "" },
  ]
}

/** The preset whose monthly amount the entered value equals, or none. */
export function presetForMonthly(presets: readonly BudgetPreset[], monthly: string): BudgetPreset | undefined {
  const text = monthly.trim()
  if (text === "") return presets.find((p) => p.monthly === "")
  const amount = parseMicros(text)
  if (amount === null || amount <= 0) return undefined
  return presets.find((p) => p.monthly !== "" && parseMicros(p.monthly) === amount)
}

export function groupPoolMeters(
  pool: BudgetPool | undefined,
  fallbackSpendUSD: Partial<Record<Period, number>> = {},
): PoolMeter[] {
  if (!pool?.shared_pool_enabled) return []
  const caps: Record<Period, number> = {
    daily: pool.shared_pool_daily_micros,
    weekly: pool.shared_pool_weekly_micros,
    monthly: pool.shared_pool_monthly_micros,
  }
  const directSpent: Record<Period, number | undefined> = {
    daily: pool.spent_daily_micros,
    weekly: pool.spent_weekly_micros,
    monthly: pool.spent_monthly_micros,
  }
  const directHeld: Record<Period, number> = {
    daily: pool.held_daily_micros ?? 0,
    weekly: pool.held_weekly_micros ?? 0,
    monthly: pool.held_monthly_micros ?? 0,
  }
  const states: Record<Period, LimitState | undefined> = { daily: pool.daily_state, weekly: pool.weekly_state, monthly: pool.monthly_state }
  const meters: PoolMeter[] = []
  for (const period of poolPeriods) {
    const capMicros = caps[period]
    if (capMicros <= 0) continue
    const explicit = directSpent[period]
    const fallback = fallbackSpendUSD[period]
    const usedMicros = explicit !== undefined
      ? Math.max(0, explicit + directHeld[period])
      : Number.isFinite(fallback) && (fallback ?? 0) > 0
        ? Math.round((fallback ?? 0) * 1_000_000)
        : 0
    const pct = Math.max(0, (usedMicros / capMicros) * 100)
    meters.push({ period, capMicros, usedMicros, pct, tone: poolTone(states[period]), known: explicit !== undefined || fallback !== undefined })
  }
  return meters
}

export type EffectiveMonthlyCap = {
  amount: number
  currency: string
  source?: "personal" | "group"
}

export type ResolvedMonthlyCap = {
  amount: number
  currency: string
  source: "personal" | "group"
}

export function memberMonthlyCap(
  person: Person,
  groups: Group[],
  nearByUser: Map<string, EffectiveMonthlyCap>,
  groupQuotas: Map<string, EffectiveMonthlyCap>,
): ResolvedMonthlyCap | null {
  const preferred = displayCurrency()
  const byGroup = new Map(groups.map((g) => [g.name, g]))
  const candidates: EffectiveMonthlyCap[] = []
  for (const name of person.groups ?? []) {
    for (const [cur, val] of Object.entries(byGroup.get(name)?.budget ?? {})) {
      candidates.push({ amount: val, currency: cur })
    }
    const q = groupQuotas.get(name)
    if (q) candidates.push(q)
  }
  let bestGroup: (EffectiveMonthlyCap & { rank: number }) | null = null
  for (const { amount, currency } of candidates) {
    if (!/^[A-Z]{3}$/.test(currency) || !Number.isFinite(amount) || amount <= 0) continue
    const rank = inCurrency({ [currency]: amount }, preferred)[preferred] ?? amount
    if (!bestGroup || rank > bestGroup.rank || (rank === bestGroup.rank && currency === preferred && bestGroup.currency !== preferred)) {
      bestGroup = { amount, currency, rank }
    }
  }
  if (person.monthly_budget && Object.keys(person.monthly_budget).length > 0) {
    const entries = Object.entries(person.monthly_budget).filter(
      ([cur, val]) => /^[A-Z]{3}$/.test(cur) && typeof val === "number" && Number.isFinite(val) && val >= 0,
    )
    const picked =
      entries.find(([cur]) => cur === preferred) ??
      entries.find(([cur]) => cur === "USD") ??
      entries[0]
    if (picked) {
      const [cur, amt] = picked
      const explicitSource = person.monthly_budget_source?.[cur]
      const source: "personal" | "group" = explicitSource === "group" || explicitSource === "personal"
        ? explicitSource
        : amt > 0 && bestGroup && bestGroup.currency === cur && bestGroup.amount === amt
          ? "group"
          : "personal"
      return { amount: amt, currency: cur, source }
    }
  }
  const fromNear = nearByUser.get(person.user)
  if (fromNear && fromNear.amount > 0) {
    return { amount: fromNear.amount, currency: fromNear.currency, source: fromNear.source ?? "group" }
  }
  return bestGroup ? { amount: bestGroup.amount, currency: bestGroup.currency, source: "group" } : null
}

export function memberMonthlyUSD(
  person: Person,
  groups: Group[],
  nearUSD: Map<string, number>,
  groupQuotaUSD: Map<string, number>,
): number | null {
  if (person.monthly_budget && typeof person.monthly_budget.USD === "number" && Number.isFinite(person.monthly_budget.USD)) {
    return person.monthly_budget.USD
  }
  const fromNear = nearUSD.get(person.user)
  if (fromNear !== undefined && fromNear > 0) return fromNear
  const byGroup = new Map(groups.map((g) => [g.name, g]))
  let best: number | null = null
  for (const name of person.groups ?? []) {
    const cfgUSD = byGroup.get(name)?.budget?.USD
    if (cfgUSD !== undefined && Number.isFinite(cfgUSD) && cfgUSD > 0 && (best === null || cfgUSD > best)) {
      best = cfgUSD
    }
    const quotaUSD = groupQuotaUSD.get(name)
    if (quotaUSD !== undefined && Number.isFinite(quotaUSD) && quotaUSD > 0 && (best === null || quotaUSD > best)) {
      best = quotaUSD
    }
  }
  return best
}

export function weekStartUTC(day: string): string {
  const date = new Date(`${day}T00:00:00Z`)
  if (Number.isNaN(date.getTime())) return day
  const shift = (date.getUTCDay() + 6) % 7
  date.setUTCDate(date.getUTCDate() - shift)
  return dayFromDate(date)
}
