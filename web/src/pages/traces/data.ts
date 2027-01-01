import type { useI18n } from "@/i18n"
import { dateFromDay, isDay } from "@/lib/time"
import { validPlace, type Place } from "@/components/ip-place"
import { validServiceAccount, type ServiceAccount } from "@/components/service-account"
import { validBudgetRefusal, type BudgetRefusal } from "@/components/budget-refusal"
import { modelName } from "../overview/overview-data"

export type Funding = {
  product?: string; account_ref?: string; project_ref?: string; route_reason?: string; allowance_refs?: string[]; approval_revision?: number
  mode: string; metered_equivalent?: Record<string, number>; subscription_id?: string; label?: string; provider?: string; plan?: string
}
export type FundingTotal = Funding & {
  subscription_estimate?: Record<string, number>
  estimated_requests?: number
  calls: number; quantities?: Record<string, number>; cost?: Record<string, number>; pending_cost_rows: number
}

function validEstimate(amount?: Record<string, number>) {
  return amount === undefined || (!!amount && typeof amount === "object" && !Array.isArray(amount) &&
    Object.keys(amount).length > 0 && Object.entries(amount).every(([code, n]) => /^[A-Z]{3}$/.test(code) && Number.isFinite(n) && n > 0))
}

export function validFunding(source: Funding) {
  return typeof source?.mode === "string" && optionalStrings(source.label, source.plan, source.provider, source.subscription_id,
    source.product, source.account_ref, source.project_ref, source.route_reason) && optionalStringArray(source.allowance_refs)
    && (source.approval_revision === undefined || nonNegInt(source.approval_revision))
    && (source.mode !== "subscription_quota" || !!source.subscription_id)
    && (source.metered_equivalent === undefined || (source.mode === "subscription_quota" && validEstimate(source.metered_equivalent)))
}

type Dim = { dim: string; quantity: number; unit_price?: number; currency?: string; cost?: number; price_status?: string }
type Route = { connection_id?: string; deployment_id?: string; plugin?: string; protocol?: string }
type Bill = { dims?: Dim[]; cost_pending?: boolean; microdollars?: number; currency?: string; price_source?: string }
export type Attempt = Route & Bill & {
  funding?: Funding
  status: string; failure_class?: string; supplier_name?: string; upstream_model?: string; http_status?: number; latency_ms?: number
  attempt_id?: string; account_name?: string; client_protocol?: string; converted?: boolean; stream?: boolean
  request_line?: string; ended_by?: string; failure_stage?: string; not_switched?: string; reply_bytes?: number
  connected_ms?: number; sent_ms?: number; replied_ms?: number
  first_byte_ms?: number; egress?: string; egress_name?: string; egress_failure?: string; provider_request_id?: string
}
// One side of a failed call, already cleaned by the gateway.
export type WireText = { start: string; headers?: string[]; body?: string; bytes: number; cut?: boolean; omitted?: string }
export type Observed = { kind: string; account?: string; http_status?: number; stage?: string; after_ms?: number }
// One kind of change made for the provider. The gateway decides its effect.
export type Adjustment = { kind: string; effect: string; names?: string[]; codes: string[] }
export type Trace = Bill & {
  native_currency?: string
  native_cost_micros?: number
  fx_rate_bps?: number
  subscription_estimate?: Record<string, number>
  funding?: Funding
  service_account?: ServiceAccount
  budget_refusal?: BudgetRefusal
  // What the gateway observed. The page never works it out from other fields.
  observed?: Observed; details_unrecorded?: boolean
  format_guidance?: { client_protocol?: string; native_protocols?: string[]; managed_model?: string; omit_field?: string; suggested_model?: string }
  exchanges?: Record<string, { reply?: WireText; request?: WireText }>
  hold?: { currency: string; amount: number; held_until: string }
  skipped_causes?: string[]
  request_id: string; time: string; user: string; capability: string; status: string; latency_ms?: number
  requested_model?: string; upstream_model?: string; plugin?: string; error?: string; cause?: string
  // The gateway classifies the call and resolves names of known MCP servers and skills.
  type?: string; tool_name?: string
  // Why it was made and what a test was about, decided by the gateway. Older records may not say.
  origin?: string; tested?: string
  // Where it came from. The address is missing in older records and after its retention.
  client?: string; client_version?: string; client_ip?: string; client_ip_location?: Place
  // The gateway's verdict when the cost is not a known amount, and the finer one
  // that the cost filter selects by. The second also says why a cost is pending.
  charge?: string
  cost_status?: string
  cost_estimated?: boolean
  slot_revision?: number
  // How long the client took to send the request. latency_ms starts after it.
  upload?: { bytes: number; ms: number }
  guardrail_action?: string; redacted_count?: number; guardrail_matches?: Record<string, number>; guardrail_unchecked?: string[]
  adjustments?: { account?: string; items: Adjustment[] }[]
  cache_saved?: Record<string, number>
  key?: string; key_id?: string
  billed_service_tier?: string; context_tier_applied?: number
  attempts?: Attempt[]; skipped_channels?: (Route & { reason: string; account_name?: string })[]
}
export type Audit = { rows: Trace[]; matched: number }
/** stopped: canceled, refused or never sent. unknown: still running. */
type Counts = { calls: number; estimated_requests?: number; failed: number; stopped?: number; unknown: number }
export type Bucket = Counts & { time: string; end: string }
export type Summary = Counts & { buckets: Bucket[] }
// One page of the list. The summary and the choices describe every matching
// request, so the page never works them out from the rows it has.
export type RequestList = Audit & {
  subscription_estimate?: Record<string, number>
  funding?: FundingTotal[]
  summary: Summary
  choices: { models: string[]; accounts: { id: string; name: string }[]; clients?: string[]
    /** Available when the records include more than model calls. */
    types?: string[]
    /** The account that the member filter asks for. */
    service_account?: ServiceAccount & { id: string } }
  /** Why costs are unknown, for all matching requests. Present while the cost filter asks for unknown costs. */
  cost_reasons?: CostReason[]
  /** The names of service accounts could not be read, and the search may miss requests of one. */
  search_incomplete?: boolean
  /** Tests that match, but are left out because the selection does not ask for them. */
  hidden_tests?: number
  /** Requests that match, but have no recorded origin to select by. */
  unknown_origin?: number
}

export type CostReason = {
  reason: string; requests: number
  /** Requests that still hold money against a limit. Absent when that could not be read. */
  held?: number
  items: { model: string; type?: string; tool_name?: string; account?: string; can_set_price?: boolean; requests: number }[]
}

export const EXACT_REQUEST_ID = /^(?:[a-f\d]{16}|req[-_][\w.+/-]{1,120})$/i
export const isExactRequestId = (value: string) => EXACT_REQUEST_ID.test(value.trim())

const optionalStrings = (...values: unknown[]) => values.every((v) => v === undefined || typeof v === "string")
const optionalStringArray = (v: unknown) => v === undefined || (Array.isArray(v) && v.every((x) => typeof x === "string"))
const nonNegInt = (n?: number) => n === undefined || (Number.isSafeInteger(n) && n >= 0)
const duration = (n?: number) => n === undefined || (Number.isFinite(n) && n >= 0)
const validWire = (w?: WireText) => w === undefined || (typeof w?.start === "string" && typeof w.bytes === "number"
  && optionalStrings(w.body, w.omitted) && optionalStringArray(w.headers))
const validDetails = (r: Trace) => (r.observed === undefined || (typeof r.observed?.kind === "string"
    && optionalStrings(r.observed.account, r.observed.stage) && duration(r.observed.after_ms) && duration(r.observed.http_status)))
  && (r.format_guidance === undefined || (!!r.format_guidance && typeof r.format_guidance === "object" && !Array.isArray(r.format_guidance)
    && optionalStrings(r.format_guidance.client_protocol, r.format_guidance.managed_model, r.format_guidance.omit_field, r.format_guidance.suggested_model)
    && optionalStringArray(r.format_guidance.native_protocols)))
  && validPlace(r.client_ip_location) && optionalStringArray(r.skipped_causes) && validServiceAccount(r.service_account)
  && validBudgetRefusal(r.budget_refusal)
  && (r.hold === undefined || (typeof r.hold?.currency === "string" && Number.isFinite(r.hold.amount) && Number.isFinite(Date.parse(r.hold.held_until))))
  && (r.exchanges === undefined || (!!r.exchanges && Object.values(r.exchanges).every((e) => !!e && validWire(e.reply) && validWire(e.request))))
const validRoute = (r: Route) => !!r && optionalStrings(r.connection_id, r.deployment_id, r.plugin, r.protocol)
const validUsage = (r: Bill) => r.dims === undefined || (Array.isArray(r.dims) && r.dims.every((d) =>
  typeof d?.dim === "string" && Number.isFinite(d.quantity) && optionalStrings(d.currency, d.price_status) && duration(d.cost) && duration(d.unit_price)))

export function validAudit(data?: Audit): data is Audit {
  return !!data && Number.isSafeInteger(data.matched) && Array.isArray(data.rows) && data.matched >= data.rows.length &&
    data.rows.every((r) => typeof r?.request_id === "string" && typeof r.user === "string" && typeof r.status === "string"
      && (r.subscription_estimate === undefined || (r.funding?.mode === "subscription_quota" && validEstimate(r.subscription_estimate)))
      && (r.funding === undefined || validFunding(r.funding)) && typeof r.time === "string" && Number.isFinite(Date.parse(r.time)) && typeof r.capability === "string"
      && nonNegInt(r.slot_revision) && (r.upload === undefined || (nonNegInt(r.upload?.bytes) && duration(r.upload.ms))) && nonNegInt(r.redacted_count) && nonNegInt(r.context_tier_applied)
      && optionalStrings(r.type, r.tool_name, r.requested_model, r.plugin, r.upstream_model, r.error, r.cause, r.charge, r.cost_status, r.origin, r.tested, r.client, r.client_version, r.client_ip, r.key, r.key_id, r.currency, r.price_source,
        r.guardrail_action, r.billed_service_tier)
      && (r.adjustments === undefined || (Array.isArray(r.adjustments) && r.adjustments.every((c) => optionalStrings(c?.account)
        && Array.isArray(c?.items) && c.items.every((a) => typeof a?.kind === "string" && typeof a.effect === "string"
          && Array.isArray(a.codes) && optionalStringArray(a.codes) && optionalStringArray(a.names)))))
      && (r.cache_saved === undefined || (!!r.cache_saved && Object.values(r.cache_saved).every(Number.isFinite))) && (r.guardrail_matches === undefined || Object.values(r.guardrail_matches).every((n) => nonNegInt(n))) && optionalStringArray(r.guardrail_unchecked) && validDetails(r)
      && (r.cost_estimated === undefined || typeof r.cost_estimated === "boolean")
      && (r.cost_pending === undefined || typeof r.cost_pending === "boolean") && duration(r.latency_ms) && validUsage(r)
      && (r.attempts === undefined || (Array.isArray(r.attempts) && r.attempts.every((a) => validRoute(a) && validUsage(a) && (a.funding === undefined || validFunding(a.funding))
        && typeof a.status === "string" && duration(a.latency_ms) && duration(a.first_byte_ms) && duration(a.http_status)
        && duration(a.connected_ms) && duration(a.sent_ms) && duration(a.replied_ms)
        && optionalStrings(a.attempt_id, a.account_name, a.client_protocol, a.request_line, a.ended_by, a.failure_stage, a.not_switched)
        && optionalStrings(a.failure_class, a.upstream_model, a.supplier_name, a.egress, a.egress_name, a.egress_failure, a.provider_request_id))))
      && (r.skipped_channels === undefined || (Array.isArray(r.skipped_channels)
        && r.skipped_channels.every((a) => validRoute(a) && typeof a.reason === "string"))))
}

const count = (n: unknown): n is number => Number.isSafeInteger(n) && (n as number) >= 0
const validReasons = (list?: CostReason[]) => list === undefined || (Array.isArray(list) && list.every((r) => typeof r?.reason === "string"
  && count(r.requests) && nonNegInt(r.held) && Array.isArray(r.items) && r.items.every((i) => typeof i?.model === "string" && count(i.requests)
    && optionalStrings(i.type, i.tool_name, i.account) && (i.can_set_price === undefined || typeof i.can_set_price === "boolean"))))
const counts = (v?: Counts) => !!v && nonNegInt(v.estimated_requests) && [v.calls, v.failed, v.stopped ?? 0, v.unknown].every(count)

export function validRequests(data?: RequestList): data is RequestList {
  return validAudit(data) && validEstimate(data.subscription_estimate) && (data.funding === undefined || Array.isArray(data.funding) &&
    data.funding.every(item => validFunding(item) && (item.subscription_estimate === undefined ||
      (item.mode === "subscription_quota" && validEstimate(item.subscription_estimate))) && count(item.calls) && count(item.pending_cost_rows) && nonNegInt(item.estimated_requests) &&
      [item.quantities, item.cost].every(values => values == null || typeof values === "object" && !Array.isArray(values) && Object.values(values).every(Number.isFinite))))
    && counts(data.summary) && Array.isArray(data.summary.buckets)
    && data.summary.buckets.every((b) => counts(b) && Date.parse(b.end) > Date.parse(b.time))
    && Array.isArray(data.choices?.models) && data.choices.models.every((m) => typeof m === "string")
    && Array.isArray(data.choices.accounts) && data.choices.accounts.every((a) => typeof a?.id === "string" && typeof a.name === "string")
    && optionalStringArray(data.choices.types) && optionalStringArray(data.choices.clients) && validServiceAccount(data.choices.service_account) && (!data.choices.service_account || typeof data.choices.service_account.id === "string")
    && nonNegInt(data.hidden_tests) && nonNegInt(data.unknown_origin)
    && validReasons(data.cost_reasons)
    && (data.search_incomplete === undefined || typeof data.search_incomplete === "boolean")
}

export const pageSize = 50
export const DEFAULT_TRACES_RANGE = "7d" as const
export type DefaultBounds = { from: string; to: string }
export type VolumeWindow = { start: number; end: number }

/** True when the address has bounds or an explicit range. */
export const namesPeriod = (q: URLSearchParams) => !!(q.get("from") || q.get("to") || q.get("range"))

/** True when the page chooses the period. A link with only a bar is about all dates: its bar can be older than the default. */
export const usesDefaultRange = (q: URLSearchParams) => !namesPeriod(q) && !selectedWindow(q)

export function queryModelFilter(q: URLSearchParams): string {
  const direct = q.get("model")
  if (direct) return direct
  const cap = q.get("capability")
  return cap?.startsWith("model:") ? modelName(cap) : ""
}

// An RFC 3339 time, as the gateway reads it.
const INSTANT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/

function bound(raw: string, end: boolean) {
  if (isDay(raw)) return dateFromDay(raw).getTime() + (end ? 86_400_000 : 0)
  return INSTANT.test(raw) && isDay(raw.slice(0, 10)) ? Date.parse(raw) : NaN
}

/** The period in the address, end excluded. A date there is a whole UTC day; an
 * RFC 3339 time is exact and names the same moment for every reader. */
export function period(q: URLSearchParams): { from?: number; to?: number } | null {
  const rawFrom = q.get("from"), rawTo = q.get("to")
  const from = rawFrom ? bound(rawFrom, false) : undefined, to = rawTo ? bound(rawTo, true) : undefined
  if (Number.isNaN(from) || Number.isNaN(to) || (from !== undefined && to !== undefined && from >= to)) return null
  return { from, to }
}

// A selected bar narrows the rows, without changing the period of the chart.
export function selectedWindow(q: URLSearchParams): VolumeWindow | null {
  const since = q.get("since") ?? "", until = q.get("until") ?? ""
  if (!INSTANT.test(since) || !INSTANT.test(until)) return null
  const start = bound(since, false), end = bound(until, false)
  return start < end ? { start, end } : null
}

// The gateway applies every filter. The CSV has the same filters and no pages.
// dayStart is midnight for the reader; the bars of an open period begin there.
export function auditPath(
  q: URLSearchParams,
  csv = false,
  page = 0,
  window: VolumeWindow | null = null,
  dayStart?: number,
  defaultBounds?: DefaultBounds,
) {
  const id = q.get("id")
  if (id && !csv) return "/admin/api/audit?" + new URLSearchParams({ request_id: id, limit: "1", include_config: "0" })
  const params = new URLSearchParams(csv ? {} : { limit: String(pageSize), include_config: "0" })
  if (!period(q)) return null
  const useDefault = !!defaultBounds && usesDefaultRange(q)
  const from = q.get("from") || (useDefault ? defaultBounds.from : null)
  const to = q.get("to") || (useDefault ? defaultBounds.to : null)
  const values = {
    user: q.get("user"), funding: q.get("funding"), subscription: q.get("subscription"), status: q.get("status"), from, to, model: queryModelFilter(q), account: q.get("account"), provider_model: q.get("provider_model"),
    resolved_model: q.get("resolved_model"), attempt_account: q.get("attempt_account"), sample: q.get("sample"), cause: q.get("cause"),
    cost: q.get("cost"), type: q.get("type"),
    client: q.get("client"), origin: q.get("origin"), ip: q.get("ip")?.trim(),
    multiple: q.get("multiple") === "1" ? "1" : "", q: q.get("q")?.trim(),
    since: window && new Date(window.start).toISOString(), until: window && new Date(window.end).toISOString(),
    day_start: !csv && !q.get("from") && dayStart !== undefined ? new Date(dayStart).toISOString() : "",
    offset: !csv && page > 0 ? String(page * pageSize) : "",
  }
  for (const [key, value] of Object.entries(values)) if (value) params.set(key, value)
  return "/admin/api/audit" + (csv ? ".csv" : "") + (params.size ? "?" + params : "")
}

export function noEgress(row: Trace) {
  // With several attempts the gateway verdict describes only the last one.
  if (row.observed) return row.observed.kind === "not_sent" &&
    (!row.attempts || row.attempts.slice(0, -1).every((a) => a.failure_stage === "not_sent"))
  // Older denials predate observed. Keep their explicit no-egress evidence.
  return row.status === "denied" && !row.attempts?.length && !row.cost_pending
    && !row.dims?.length
    && (row.price_source === "no_egress" || (row.price_source === undefined && row.error === "session_paused"))
    && (row.microdollars === 0 || (row.error === "session_paused" && row.microdollars == null))
}

export const isTest = (r: Trace) => r.origin === "test"
/** Tool calls and skill files never record attempts, so none is missing there. */
export const recordsAttempts = (r: Trace) => r.type ? r.type === "model" : isTest(r) || r.capability.startsWith("model:")
export const exact = (rows: Trace[], id: string) => rows.find((r) => r.request_id === id)
/** Empty for an old test that did not record its model: its capability has only the internal ID of a route. */
export const model = (r: Trace) => r.requested_model || (r.capability.startsWith("channel:probe/") ? "" : modelName(r.capability))
type T = ReturnType<typeof useI18n>["t"]

export function typeName(value: string, t: T) {
  switch (value) {
    case "model": return t("status.model")
    case "images": case "search": case "mcp": case "skill": return t(`traces.type.${value}`)
    default: return t("traces.type.other")
  }
}

// Cost groups keep the capability as a grouping key. Show the same name as the record.
export function toolLabel(row: Pick<Trace, "type" | "tool_name">, t: T) {
  if (!row.type || row.type === "model") return ""
  return [typeName(row.type, t), row.tool_name].filter(Boolean).join(" · ")
}

export const requestName = (row: Trace, t: T) => toolLabel(row, t) || model(row)

export function outcome(status: string) {
  switch (status) {
    case "ok": case "succeeded": case "success": return "ok"
    case "error": case "failed": case "aborted": return "error"
    case "inflight": return "pending"
    case "denied": case "pending": return status
    default: return "unknown"
  }
}

/** The status to show. The gateway can tell from the calls that the client left;
 * its cause, or the reason it gives a member, then says canceled. */
export const shownStatus = (status: string, cause?: string) => cause === "canceled" && outcome(status) !== "ok" ? "aborted" : status

// Sum the reported decimals without rounding individual sub-cent amounts.
function sumCosts(values: number[]) {
  const parts = values.map((n) => {
    const [v, exp = "0"] = String(n).split("e")
    const [units, fraction = ""] = v.split(".")
    return { digits: BigInt(units + fraction), power: Number(exp) - fraction.length }
  })
  const scale = Math.min(...parts.map((p) => p.power))
  const total = parts.reduce((s, p) => s + p.digits * 10n ** BigInt(p.power - scale), 0n)
  return Number(`${total}e${scale}`)
}

// A row is already the total of its attempts. Never add the attempts again.
export function bill(r: Trace | Attempt) {
  const amounts = new Map<string, number[]>()
  let pending = !!r.cost_pending || r.status === "pending"
  if (Number.isSafeInteger(r.microdollars) && r.currency && !pending && !["unknown", "dims"].includes(r.price_source ?? "")) {
    amounts.set(r.currency, [r.microdollars! / 1e6])
  } else for (const d of r.dims ?? []) {
    if (!d.currency || d.price_status === "unknown" || d.cost === undefined) { pending = true; continue }
    if (!amounts.has(d.currency)) amounts.set(d.currency, [])
    amounts.get(d.currency)!.push(d.cost)
  }
  const cost = Object.fromEntries([...amounts].map(([currency, values]) => [currency, sumCosts(values)]))
  const unbilled = "capability" in r && r.charge === "not_billed"
  return { cost, pending: pending && !unbilled, unbilled }
}

// The cost of a request then adds up from its quantities and prices.
export const itemized = (row: Trace) => row.charge !== "not_billed" &&
  !(row.funding?.mode === "subscription_quota" && row.microdollars === 0 && !row.charge &&
    row.dims?.every(d => d.unit_price == null || d.unit_price === 0)) &&
  !!row.dims?.some((d) => d.unit_price != null)

// The recorded total has whole millionths. The parts are exact.
export const exactBill = (row: Trace) => bill(itemized(row) ? { ...row, microdollars: undefined } : row)

/** The guardrail replaced something in the request before it was sent. */
export const redacted = (row: Trace) => (row.redacted_count ?? 0) > 0 && !!row.guardrail_action?.startsWith("redact")
