import { validServiceAccount, type ServiceAccount } from "@/components/service-account"
import { costWords, type Charge } from "@/lib/charge"
import { toDisplay } from "@/lib/currency"
import { dayBounds, isDay } from "@/lib/time"
import { formatPercent, type Range } from "../overview/overview-data"

export type Scope = "portal" | "admin"
export type Filter = Range & { infer: boolean }
export const size = 50

export type ContextCliff = {
  status: "approaching" | "triggered"
  model: string
  input_tokens: number
  threshold_tokens: number
}

type RequestInfo = {
  context_cliff?: ContextCliff
  client?: string
  model: string
  latency_ms: number
  retries: number
  failovers: number
}

export type Step = RequestInfo & {
  attempt_count?: number
  rates?: { dim: "input_tokens" | "output_tokens" | "cache_read_tokens" | "cache_write_tokens"; currency: string; unit_price: number }[]
  input_tokens?: number
  cache_read_tokens?: number
  cache_write_tokens?: number
  output_tokens?: number
  reason?: string
  request_id: string
  at: string
  status: string
  microdollars: number | null
  currency?: string
  cost_pending: boolean
  cost_estimated?: boolean
  // The gateway's verdict when the cost is not a known amount.
  charge?: Charge
}

export type Amounts = Record<string, number> | null
export type Pause = {
  revision: number
  paused_until?: string
  admin_paused?: boolean
  reason?: string
  paused_by?: string
}
export type Summary = RequestInfo & {
  pause?: Pause
  active?: boolean
  cache_warning_since?: number
  id: string
  source: "header" | "client_native" | "inferred"
  user?: string
  principal_kind?: string
  service_account?: ServiceAccount
  key_name?: string
  started_at: string
  last_at: string
  requests: number
  errors: number
  denied: number
  cost_microdollars: Amounts
  most_expensive_request_id: Record<string, string> | null
  pending_cost_rows: number
  estimated_requests?: number
  unpriced_rows: number
  ttft_p50_ms: number | null
  diagnostic_model?: string
  total_turns?: number
  sample_coverage?: number | null
  cache_health?: "insufficient" | "normal" | "degraded"
  cache_health_reason?: "low_hit_rate" | "sudden_drop"
  estimated_extra_microdollars?: null
  cache_reports: number
  cache_input_reports: number
  cache_input_fraction: number | null
  cache_savings_microdollars: Amounts
  cache_savings_pending: number
}

export type List = { sessions: Summary[]; total: number }
export type Detail = { session: Summary; steps: Step[]; total: number }

export function cleanSessionModel(model: string): string {
  return model.replace(/^(?:managed\/)+/, "")
}

export function shortSessionId(id: string): string {
  const clean = id.startsWith("i-") && id.length > 10 ? id.slice(2) : id
  return "#" + clean.slice(0, 8)
}

// The filter holds days of the selected zone; the gateway gets their exact bounds.
export function sessionPath(scope: Scope, { from, to, infer }: Filter, page: number, zone: string, id?: string, limit = size) {
  if (!isDay(from) || !isDay(to) || from > to) return null
  const params = new URLSearchParams({ ...dayBounds({ from, to }, zone), limit: String(limit), offset: String(page * limit) })
  if (infer) params.set("infer", "1")
  return "/" + scope + "/api/sessions" + (id ? "/" + encodeURIComponent(id) : "") + "?" + params
}

const text = (v: string) => typeof v === "string" && !!v
const date = (v: string) => text(v) && Number.isFinite(Date.parse(v))
const count = (v: number) => Number.isSafeInteger(v) && v >= 0
const currency = (code: string) => /^[A-Z]{3}$/.test(code)

function byCurrency<T>(map: Record<string, T> | null, valid: (v: T) => boolean) {
  return map === null || (typeof map === "object" && !Array.isArray(map)
    && Object.entries(map).every(([code, value]) => currency(code) && valid(value)))
}

function validCliff(cliff: ContextCliff) {
  return (cliff?.status === "approaching" || cliff?.status === "triggered") && text(cliff.model)
    && count(cliff.input_tokens) && count(cliff.threshold_tokens) && cliff.threshold_tokens > 0
}

function validInfo(r: RequestInfo) {
  return typeof r?.model === "string" && (r.client === undefined || typeof r.client === "string")
    && [r.latency_ms, r.retries, r.failovers].every(count)
    && (r.context_cliff === undefined || validCliff(r.context_cliff))
}

export function validPause(value: Pause) {
  return count(value?.revision) &&
    (value.paused_until === undefined || date(value.paused_until)) &&
    (value.admin_paused === undefined || typeof value.admin_paused === "boolean") &&
    (value.reason === undefined || typeof value.reason === "string") &&
    (value.paused_by === undefined || typeof value.paused_by === "string")
}

function validHealth(r: Summary) {
  const { total_turns: total, sample_coverage: coverage, cache_health: health, cache_health_reason: reason } = r
  if (r.diagnostic_model !== undefined && !text(r.diagnostic_model)) return false
  // Older snapshots only have the reported cache counts and hit fraction.
  if (total === undefined && coverage === undefined && health === undefined && reason === undefined) return true
  return total === r.requests && r.cache_input_reports <= total
    && (r.cache_input_reports === 0) === (r.cache_input_fraction === null)
    && (total === 0 ? coverage === null : coverage === r.cache_input_reports / total)
    && (health === "insufficient" || health === "normal" || health === "degraded")
    && (reason === undefined || (health === "degraded" && (reason === "low_hit_rate" || reason === "sudden_drop")))
}

function validSummary(r: Summary, infer: boolean) {
  return validInfo(r) && text(r.id) && /^[a-zA-Z0-9_-]+$/.test(r.id)
    && (r.source === "header" || r.source === "client_native" || (infer && r.source === "inferred"))
    && (r.pause === undefined || (r.source !== "inferred" && validPause(r.pause)))
    && validServiceAccount(r.service_account) && [r.user, r.principal_kind, r.key_name].every(v => v === undefined || typeof v === "string")
    && date(r.started_at) && date(r.last_at)
    && [r.requests, r.errors, r.denied, r.pending_cost_rows, r.unpriced_rows,
      r.cache_reports, r.cache_input_reports, r.cache_savings_pending].every(count)
    && (r.estimated_requests === undefined || (count(r.estimated_requests) && r.estimated_requests <= r.requests))
    && (r.active === undefined || typeof r.active === "boolean")
    && (r.cache_warning_since === undefined || (count(r.cache_warning_since) && r.cache_warning_since > 0 && r.cache_warning_since <= r.requests))
    && validHealth(r)
    && (r.ttft_p50_ms === null || count(r.ttft_p50_ms))
    && (r.cache_input_fraction === null || (Number.isFinite(r.cache_input_fraction)
      && r.cache_input_fraction >= 0 && r.cache_input_fraction <= 1))
    && byCurrency(r.cost_microdollars, count) && byCurrency(r.cache_savings_microdollars, count)
    && byCurrency(r.most_expensive_request_id, text)
}

function validStep(r: Step) {
  return validInfo(r) && text(r.request_id) && date(r.at) && typeof r.status === "string"
    && (r.attempt_count === undefined || (count(r.attempt_count) && Math.max(0, r.attempt_count - 1) === r.retries))
    && (r.rates === undefined || (Array.isArray(r.rates) && r.rates.every(rate =>
      ["input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"].includes(rate?.dim)
      && currency(rate.currency) && Number.isFinite(rate.unit_price) && Number.isFinite(rate.unit_price * 1e6) && rate.unit_price >= 0)))
    && [r.input_tokens, r.cache_read_tokens, r.cache_write_tokens, r.output_tokens].every(v => v === undefined || count(v))
    && (r.cache_read_tokens === undefined || (r.input_tokens !== undefined && r.cache_read_tokens <= r.input_tokens))
    && (r.reason === undefined || (r.status !== "ok" && typeof r.reason === "string"))
    && (r.currency === undefined || (typeof r.currency === "string" && currency(r.currency)))
    && (r.cost_estimated === undefined || typeof r.cost_estimated === "boolean")
    && (r.charge === undefined || typeof r.charge === "string") && typeof r.cost_pending === "boolean" && (r.microdollars === null || count(r.microdollars))
}

export function validList(data: List, infer: boolean) {
  return count(data?.total) && Array.isArray(data.sessions) && data.total >= data.sessions.length
    && data.sessions.every(r => validSummary(r, infer))
}

export function validDetail(data: Detail, selected: Summary) {
  return count(data?.total) && validSummary(data.session, selected.source === "inferred")
    && data.session.id === selected.id && data.session.source === selected.source
    && Array.isArray(data.steps) && data.total >= data.steps.length && data.steps.every(validStep)
}

// Split the integer as digits. Dividing by a million can drop the last digit
// even within the safe integer range. Keep at least two decimals for known zero.
// A converted amount is rounded to the micro-unit first.
export function amount(micro: number, code: string) {
  const [shown, converted] = toDisplay(micro, code)
  if (shown !== code) return amount(Math.round(converted), shown)
  const digits = String(micro).padStart(7, "0")
  const whole = Number(digits.slice(0, -6)).toLocaleString("en-US")
  const decimal = digits.slice(-6).replace(/0+$/, "").padEnd(2, "0")
  const value = whole + "." + decimal
  return code === "USD" ? "$" + value : value + " " + code
}

/** The cost of a step in the words of the other pages. */
export function charge(r: Step, t: Parameters<typeof costWords>[3], format = amount) {
  const known = !r.cost_pending && r.microdollars !== null && r.currency ? [format(r.microdollars, r.currency)] : []
  return costWords(known, r.charge, true, t, r.cost_estimated)
}

export function ratio(r: Summary, locale: string) {
  return r.cache_input_fraction === null ? "—" : formatPercent(r.cache_input_fraction, locale)
}

export type LiveList = {
  sessions: (Summary & { state: "passive_observed" | "paused"; in_flight: number; cost_pending: boolean })[]
  total: number
}

export function livePath(scope: Scope, page: number) {
  return `/${scope}/api/sessions/live?limit=${size}&offset=${page * size}`
}

export function validLive(data: LiveList) {
  return validList(data, false) && data.sessions.every(r =>
    (r.state === "passive_observed" || r.state === "paused") &&
    count(r.in_flight) && r.cost_pending === (r.pending_cost_rows > 0))
}
