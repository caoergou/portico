import type { GuardrailAlertData } from "@/components/guardrail-alert"
import type { ServiceAccount } from "@/components/service-account"
import type { MessageKey } from "@/i18n/en"
import { costWords } from "@/lib/charge"
import { formatMoney, inDisplay } from "@/lib/currency"
import type { HealthVerdict } from "./health"

export const accountsPath = "/admin/api/connections"

export const filters = ["all", "failover", "probe", "quota", "failure", "denied"] as const
export type Filter = typeof filters[number]

export type RequestEvent = {
  request_id: string
  time: string
  model: string
  user?: string
  /** Empty when no member has the ID in user any more. */
  user_name?: string
  service_account?: ServiceAccount
  client?: string
  kind: Exclude<Filter, "all">
  status: "ok" | "error" | "denied" | "unknown"
  cost: Record<string, number>
  pending: boolean
  unbilled: boolean
  /** The gateway's verdict when the cost is not a known amount. Older gateways do not send it. */
  charge?: string
  cause?: string
  attempts: { name: string; status: RequestEvent["status"]; failure_class?: string; http_status?: number; latency_ms: number }[]
}

export type Snapshot = {
  as_of: string
  truncated: boolean
  alerts: (AlertImpact & {
    connection: string
    name: string
    state: string
    reason?: string
    remaining_seconds: number
    members_affected: boolean
  })[]
  events: RequestEvent[]
  health_verdict?: HealthVerdict
  guardrail_alert?: GuardrailAlertData
}

export type AlertItem = Snapshot["alerts"][number]

// Keep the gateway's priority order, including when another alert separates
// two models. Only a paused key ties alerts to the same account-wide problem.
export function alertGroups(alerts: AlertItem[]) {
  const groups: AlertItem[][] = []
  const paused = new Map<string, AlertItem[]>()
  for (const alert of alerts) {
    if (alert.state !== "credential_paused" || !alert.connection) {
      groups.push([alert])
      continue
    }
    const group = paused.get(alert.connection)
    if (group) {
      group.push(alert)
    } else {
      const rows = [alert]
      paused.set(alert.connection, rows)
      groups.push(rows)
    }
  }
  return groups
}

export function filtered(events: RequestEvent[], filter: Filter) {
  return filter === "all" ? events : events.filter((event) => event.kind === filter)
}

export function tracePath(requestId: string) {
  return "/traces?" + new URLSearchParams({ id: requestId })
}

/** The filters of a link to the records. Without a period of its own it asks for all dates, not for the default of the page. */
export const allDates = (query: Record<string, string>) => query.from || query.to ? query : { ...query, range: "all" }

/** The administrators' tests that match, which the records leave out by default. */
export const testsPath = (query: Record<string, string>) => "/traces?" + new URLSearchParams({ ...allDates(query), origin: "test" })

/** What the request cost, in the words of the other pages. */
export const eventCostText = (e: RequestEvent, t: Parameters<typeof costWords>[3]) =>
  costWords(Object.entries(inDisplay(e.cost)).map(([currency, amount]) => formatMoney(amount, currency)), e.charge, !e.pending && !e.unbilled, t)

// Show known subtotals alongside the pending marker. An absent price is never zero.
export function eventCost(event: Pick<RequestEvent, "cost" | "pending">, pending: string, unknown: string) {
  const parts = Object.entries(inDisplay(event.cost)).map(([currency, amount]) => formatMoney(amount, currency))
  if (event.pending) parts.push(pending)
  return parts.join(" + ") || unknown
}

// A fixed model name that uses the alert's model; served_by names the model
// that answers it now, and is absent when its requests fail.
export type FixedName = { name: string; served_by?: string }
export type AlertImpact = { model: string; direct_fails: boolean; fixed_names: FixedName[] }

export const validImpact = (a: AlertImpact) => typeof a?.model === "string" && typeof a.direct_fails === "boolean" &&
  Array.isArray(a.fixed_names) && a.fixed_names.every(f =>
    typeof f?.name === "string" && (f.served_by === undefined || typeof f.served_by === "string"))

// What members see while the alert lasts, as the gateway decided it: each fixed
// name on its backup or failing, then direct calls to the model.
export function impactText(a: AlertImpact, t: (key: MessageKey, ...args: (string | number)[]) => string) {
  return [...fixedNameImpact(a, t), a.direct_fails ? t("status.impact.direct_fails", a.model) : t("status.standby")]
}

export function fixedNameImpact(a: AlertImpact, t: (key: MessageKey, ...args: (string | number)[]) => string) {
  return a.fixed_names.map(f => f.served_by
    ? t("status.impact.fixed_backup", f.name, f.served_by)
    : t("status.impact.fixed_fails", f.name))
}
