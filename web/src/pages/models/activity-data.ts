import { validServiceAccount, type ServiceAccount } from "@/components/service-account"
import { addDays, dayStarts, startOfDay, UTC } from "@/lib/time"
import type { CostSummary } from "../overview/overview-data"
import { validAudit, type Trace } from "../traces/data"
import type { Speed } from "../vendors/history-data"

export type ModelSelection = { model: string; account: string }
type Bounds = { from: string; to: string }
/** A request with the name of who sent it, unless the directory does not have them any more. */
type Sent = Trace & { name?: string }
export type Activity = Bounds & Speed & CostSummary & {
  /** Each request is in one of the six counts after it. The success rate is about the first two. */
  requests: number; successful: number; failed: number; canceled: number; rejected: number; unsent: number; running: number
  /** How often a request was sent on to a backup. */
  failovers: number
  /** Without a share, too few requests reported it. */
  cached_input_share: number | null; cache_input_reports: number
  total_p95_ms: number | null; median_cost_microdollars: number | null
  buckets: (CostSummary & { time: string; end: string; calls: number; failed: number })[]
  members: (CostSummary & { user: string; name?: string; service_account?: ServiceAccount; requests: number })[]
  causes: { cause: string; requests: number }[]
  accounts: { id: string; name: string }[]
  rows: Sent[]; failed_rows: Sent[]
}

export const activityPeriod = (value: string | null): "24h" | "7d" | "30d" => value === "24h" || value === "30d" ? value : "7d"
const attempt = ({ account }: ModelSelection): Record<string, string> => account ? { attempt_account: account } : {}
export const activityURL = (s: ModelSelection, period: string, days: string[] = []) => {
  const params = new URLSearchParams({ model: s.model, period, ...attempt(s) })
  for (const at of days) params.append("day_start", at)
  return "/admin/api/stats/model?" + params
}

/** When the days of the reader start around a period, so that each bar is one of them.
 * The gateway sets the period and counts UTC days by itself. */
export function periodDays(period: string, today: string, zone: string) {
  if (period === "24h" || zone === UTC) return []
  const midnight = (days: number) => startOfDay(addDays(today, days), zone)
  return dayStarts(midnight(period === "30d" ? -31 : -8), midnight(2), zone)
}

// Pass through the exact instants returned by the server, including fractions.
export const recordsURL = (s: ModelSelection, { from, to }: Bounds, extra: Record<string, string> = {}) =>
  "/traces?" + new URLSearchParams({ resolved_model: s.model, from, to, ...attempt(s), ...extra })

/** Selects what the page counts as failed: at the chosen account, or with no answer from any. */
export const failedOnly = ({ account }: ModelSelection) => ({ status: account ? "provider_failure" : "unanswered" })

/** The names of the senders. It is never empty, because an empty one means "not known yet"
 * to the record of a request, and here who has no name is a former member. */
export const activityNames = (a?: Activity) => new Map([["", ""], ...[a?.members, a?.rows, a?.failed_rows].flatMap(list =>
  (list ?? []).flatMap(({ user, name }): [string, string][] => name ? [[user, name]] : []))])

const count = (n: number) => Number.isSafeInteger(n) && n >= 0
const value = (n: number) => Number.isFinite(n) && n >= 0
const validCost = (v: CostSummary) => !!v?.cost && typeof v.cost === "object" && !Array.isArray(v.cost)
  && Object.values(v.cost).every(value) && count(v.pending_cost_rows)
const instant = (v: string) => typeof v === "string" && Number.isFinite(Date.parse(v))
export function validActivity(v: Activity) {
  return validCost(v) && instant(v.from) && instant(v.to) && Date.parse(v.from) < Date.parse(v.to)
    && [v.successful, v.failed, v.canceled, v.rejected, v.unsent, v.running, v.failovers, v.cache_input_reports].every(count)
    && v.requests === v.successful + v.failed + v.canceled + v.rejected + v.unsent + v.running
    && (v.speed_samples == null || count(v.speed_samples))
    && [v.total_p50_ms, v.total_p95_ms, v.ttft_p50_ms, v.output_tps_p50, v.non_stream_tps_p50,
      v.median_cost_microdollars, v.cached_input_share].every(n => n == null || value(n))
    && Array.isArray(v.buckets) && v.buckets.every(b => validCost(b) && instant(b.time) && instant(b.end)
      && [b.calls, b.failed].every(count))
    && Array.isArray(v.members) && v.members.every(m => validCost(m) && validServiceAccount(m.service_account) && typeof m.user === "string" && count(m.requests))
    && Array.isArray(v.causes) && v.causes.every(c => typeof c?.cause === "string" && count(c.requests))
    && Array.isArray(v.accounts) && v.accounts.every(a => typeof a?.id === "string" && typeof a.name === "string")
    && validAudit({ matched: v.requests, rows: v.rows }) && validAudit({ matched: v.failed, rows: v.failed_rows })
    && [v.members, v.rows, v.failed_rows].every(list => list.every(({ name }) => name === undefined || typeof name === "string"))
}
