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
  alerts: Alert[]
  events: RequestEvent[]
  health_verdict?: HealthVerdict
  guardrail_alert?: GuardrailAlertData
}

export function filtered(events: RequestEvent[], filter: Filter) {
  return filter === "all" ? events : events.filter((event) => event.kind === filter)
}

export function tracePath(requestId: string) {
  return "/traces?" + new URLSearchParams({ id: requestId })
}

/** The provider that an alert is about. */
export const alertProvider = (a: Pick<Alert, "connection" | "name">) => a.connection ? `/vendors?connection=${encodeURIComponent(a.connection)}`
  : a.name ? `/vendors?${new URLSearchParams({ q: a.name })}` : "/vendors"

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
export type AlertImpact = {
  connection: string
  model: string
  direct_fails: boolean
  fixed_names: FixedName[]
  /** The providers that answer the model now. The alert's own provider is one of them when another of its endpoints does. */
  backups: { connection: string; name: string }[]
}
export type Alert = AlertImpact & {
  name: string
  state: string
  reason?: string
  /** When this model became off on this account; absent when unknown. */
  disabled_at?: string
  remaining_seconds: number
  members_affected: boolean
}
export type AlertItem = Alert

// Keep the gateway's priority order, including when another alert separates
// two models. Only a paused key ties alerts to the same account-wide problem.
export function alertGroups(alerts: Alert[]) {
  const groups: Alert[][] = []
  const paused = new Map<string, Alert[]>()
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

export function fixedNameImpact(a: Pick<AlertImpact, "fixed_names">, t: (key: MessageKey, ...args: (string | number)[]) => string) {
  return a.fixed_names.map(f => f.served_by
    ? t("status.impact.fixed_backup", f.name, f.served_by)
    : t("status.impact.fixed_fails", f.name))
}

export const validImpact = (a: AlertImpact & { disabled_at?: string }) => typeof a?.model === "string" && typeof a.direct_fails === "boolean" &&
  Array.isArray(a.fixed_names) && a.fixed_names.every(f =>
    typeof f?.name === "string" && (f.served_by === undefined || typeof f.served_by === "string")) &&
  Array.isArray(a.backups) && a.backups.every(b => typeof b?.connection === "string" && typeof b.name === "string") &&
  (a.disabled_at === undefined || typeof a.disabled_at === "string" && Number.isFinite(Date.parse(a.disabled_at)))

// What members see while the alert lasts, as the gateway decided it: each fixed
// name on its backup or failing, then direct calls to the model.
export function impactText(a: AlertImpact, t: (key: MessageKey, ...args: (string | number)[]) => string, locale: string) {
  const parts = fixedNameImpact(a, t)
  const others = new Set(a.backups.filter(b => b.connection !== a.connection && b.name).map(b => b.name))
  // Without a fixed name there is only one way to ask for the model.
  parts.push(parts.length ? t(a.direct_fails ? "status.impact.direct_fails" : "status.impact.direct_works", a.model)
    : a.direct_fails ? t("status.impact.fixed_fails", a.model)
    : others.size ? t("status.impact.served_by", a.model, new Intl.ListFormat(locale).format(others))
    : t("status.impact.none", a.model))
  return parts
}
