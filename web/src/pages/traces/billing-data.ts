import { currencyCode } from "@/lib/currency"
import { period, queryModelFilter, validFunding, type DefaultBounds, type Funding } from "./data"

export const BILLING_PAGE_SIZE = 100
export const DEFAULT_BILLING_RANGE = "month" as const
export const BILLING_STATES = ["settled", "estimated", "zero", "not_billed", "unpriced", "unpriced_search_fee", "pending", "running"] as const
export type BillingState = (typeof BILLING_STATES)[number]

export type BillingTotals = {
  settled_micros: Record<string, number>
  subscription_estimate_micros?: Record<string, number>
  subscription_zero_requests?: number
  requests: Record<string, number>
}

export type BillingEntry = {
  request_id: string
  billing_group_id: string
  run_id?: string
  user_id: string
  principal_kind: string
  state: string
  started_at: string
  cost_micros?: number
  funding?: Funding
  subscription_estimate_micros?: Record<string, number>
  currency?: string
  native_cost_micros?: number
  native_currency?: string
  fx_rate_bps?: number
  admin_test: boolean
  quota_exempt: boolean
}

export type BillingReport = {
  totals: BillingTotals
  by_group: Record<string, BillingTotals>
  requests: BillingEntry[]
  count: number
}

export type BillingGroupState = {
  primary_billing_group_id: string
  revision: string
}

const nonNegInt = (n: unknown): n is number => Number.isSafeInteger(n) && (n as number) >= 0

const validMicros = (values: Record<string, number> | undefined) =>
  values === undefined || (!!values && typeof values === "object" && !Array.isArray(values)
    && Object.keys(values).length > 0 && Object.entries(values).every(([c, n]) => currencyCode(c) && nonNegInt(n) && n > 0))

const validTotals = (t: BillingTotals | undefined): t is BillingTotals =>
  !!t && typeof t === "object"
  && validMicros(t.subscription_estimate_micros)
  && (t.subscription_estimate_micros === undefined || (t.subscription_zero_requests ?? 0) > 0)
  && (t.subscription_zero_requests === undefined || (nonNegInt(t.subscription_zero_requests)
    && t.subscription_zero_requests <= (t.requests?.zero ?? 0)))
  && !!t.settled_micros && typeof t.settled_micros === "object" && !Array.isArray(t.settled_micros)
  && Object.entries(t.settled_micros).every(([c, v]) => currencyCode(c) && nonNegInt(v))
  && !!t.requests && typeof t.requests === "object" && !Array.isArray(t.requests)
  && Object.values(t.requests).every(nonNegInt)

export function validBillingReport(data: BillingReport | undefined): data is BillingReport {
  return !!data && typeof data === "object"
    && validTotals(data.totals)
    && !!data.by_group && typeof data.by_group === "object" && !Array.isArray(data.by_group)
    && Object.values(data.by_group).every(validTotals)
    && nonNegInt(data.count)
    && Array.isArray(data.requests)
    && data.requests.every((r) =>
      !!r && typeof r.request_id === "string" && typeof r.billing_group_id === "string"
      && typeof r.user_id === "string" && typeof r.principal_kind === "string"
      && typeof r.state === "string" && typeof r.started_at === "string"
      && Number.isFinite(Date.parse(r.started_at))
      && (r.run_id === undefined || typeof r.run_id === "string")
      && (r.cost_micros === undefined || nonNegInt(r.cost_micros))
      && (r.state !== "estimated" || (r.cost_micros !== undefined && !!r.currency))
      && (r.funding === undefined || validFunding(r.funding))
      && (r.subscription_estimate_micros === undefined || (r.funding?.mode === "subscription_quota"
        && r.cost_micros === 0 && r.state === "zero" && validMicros(r.subscription_estimate_micros)
        && Object.keys(r.subscription_estimate_micros).length === 1))
      && (r.currency === undefined || currencyCode(r.currency))
      && (r.native_cost_micros === undefined || nonNegInt(r.native_cost_micros))
      && (r.native_currency === undefined || currencyCode(r.native_currency))
      && (r.fx_rate_bps === undefined || nonNegInt(r.fx_rate_bps))
      && typeof r.admin_test === "boolean" && typeof r.quota_exempt === "boolean")
}

export function validBillingGroup(data: BillingGroupState | undefined): data is BillingGroupState {
  return !!data && typeof data === "object"
    && typeof data.primary_billing_group_id === "string"
    && typeof data.revision === "string"
}

/** Whether a known group can be assigned. The gateway refuses a pattern, and it trims the ID. */
export const isAssignableBillingGroup = (id: string) => id !== "" && id === id.trim() && !/[*?[\]]/.test(id)

/** Exact integer micro-units formatted to stored 6-decimal precision with billing currency. */
export function formatExactMicros(micros: number, currency: string): string {
  const safe = Math.max(0, Math.trunc(micros))
  const text = String(safe).padStart(7, "0")
  const whole = Number(text.slice(0, -6)).toLocaleString("en-US")
  const frac = text.slice(-6)
  return `${whole}.${frac} ${currency}`
}

/** Exact integer basis points formatted to 4 decimals, matching CSV x_tollarch_fx_rate. */
export function formatFxRate(bps: number): string {
  const safe = Math.max(0, Math.trunc(bps))
  const whole = Math.floor(safe / 10000)
  const frac = String(safe % 10000).padStart(4, "0")
  return `${whole}.${frac}`
}

/** Sorted currency entries from settled_micros (currencies never mix). */
export function currencyEntries(settled: Record<string, number>): [string, number][] {
  return Object.entries(settled).sort(([a], [b]) => a.localeCompare(b))
}

/** Count of requests in a BillingTotals bucket across all states. */
export function totalRequests(totals: BillingTotals): number {
  return Object.values(totals.requests).reduce((sum, n) => sum + n, 0)
}

/** Build the identical query string for both GET /admin/api/usage/billing and GET /admin/api/usage/export.csv. */
export function billingQueryPath(
  q: URLSearchParams,
  options: { defaultBounds: DefaultBounds; page?: number; csv?: boolean },
): string | null {
  if (!period(q)) return null
  const unbounded = !q.get("from") && !q.get("to")
  const all = unbounded && q.get("range") === "all"
  const useDefault = unbounded && !all
  const from = q.get("from") || (useDefault ? options.defaultBounds.from : "")
  const to = q.get("to") || (useDefault ? options.defaultBounds.to : "")
  const params = new URLSearchParams()
  if (all) params.set("range", "all")
  else {
    if (!from || !to) params.set("range", "open")
    if (from) params.set("from", from)
    if (to) params.set("to", to)
  }
  if (q.get("unallocated") === "true") {
    params.set("unallocated", "true")
  } else if (q.get("billing_group_id")) {
    params.set("billing_group_id", q.get("billing_group_id")!)
  }
  for (const key of ["user", "funding", "subscription", "model", "billing_state"]) {
    const value = key === "model" ? queryModelFilter(q) : q.get(key)
    if (value) params.set(key, value)
  }
  // The console labels only zeros outside subscription coverage as Known zero.
  if (q.get("billing_state") === "zero") params.set("subscription_zeros", "exclude")
  if (q.get("run_id")?.trim()) params.set("run_id", q.get("run_id")!.trim())
  if (q.get("tests") === "exclude") params.set("tests", "exclude")
  if (!options.csv && (options.page ?? 0) > 0) {
    params.set("offset", String((options.page ?? 0) * BILLING_PAGE_SIZE))
  }
  return (options.csv ? "/admin/api/usage/export.csv?" : "/admin/api/usage/billing?") + params.toString()
}
