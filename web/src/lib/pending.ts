import { currencyCode } from "@/lib/currency"
import type { HealthVerdict } from "@/pages/status/health"
import type { Account, Routes } from "@/pages/overview/overview-data"

// The window the page announces after an administrator decides something, so
// the sidebar badge can read its count again.
export const PENDING_CHANGED = "tollarch:pending-changed"

export const formatCount = (value: number, locale: string) => value.toLocaleString(locale)

// --- what still waits for the administrator --------------------------------

export const PENDING_URL = "/admin/api/pending"

type PendingItem = { kind: string; id?: string; reasons?: string[] }
/** What the gateway says is waiting. An entry is one item of the inbox. */
export type Pending = { actionable: PendingItem[]; watch: PendingItem[]; unknown: string[] }

const items = (list: unknown) => Array.isArray(list) && list.every((item) => typeof item?.kind === "string")
export const validPending = (data: Pending) => items(data?.actionable) && items(data.watch) &&
  Array.isArray(data.unknown) && data.unknown.every((kind) => typeof kind === "string")

// What the inbox lists without a count in the sidebar. A kind that this version
// does not know can belong to the count.
export const WATCH_KINDS = new Set(["tool_change", "service_account_owner"])

// The number the sidebar and Overview show, or null when it is not known to be complete.
export const pendingCount = (pending: Pending | null | undefined): number | null =>
  !pending || pending.unknown.some((kind) => !WATCH_KINDS.has(kind)) ? null : pending.actionable.length

export const unknownWatchKinds = (pending: Pending | null | undefined): string[] =>
  !pending ? [] : pending.unknown.filter((kind) => WATCH_KINDS.has(kind))

// The routes that the gateway says an administrator has to look at.
export const failingRoutes = (routes: Routes | null | undefined) =>
  (routes?.channels ?? []).filter((route) => routes?.channel_status?.[route.id]?.failing)

// Models that are on while a provider of theirs has no price.
export const unpricedModels = (routes: Routes | null | undefined) =>
  Object.values(routes?.model_summaries ?? {}).filter((m) => m.unpriced_effect).sort((a, b) => a.public_model.localeCompare(b.public_model))

// Older gateways send only the first currency. Keep that one first
// even while a rolling upgrade serves both forms of the directory.
export function missingRateCodes(model: { missing_rate?: string; missing_rates?: string[] }) {
  const rates = Array.isArray(model.missing_rates) ? model.missing_rates : []
  return [...new Set([model.missing_rate, ...rates].filter(currencyCode))]
}

// Models that are on with a price that no spending limit can count.
export const ratelessModels = (routes: Routes | null | undefined) =>
  Object.values(routes?.model_summaries ?? {}).filter((m) => missingRateCodes(m).length > 0).sort((a, b) => a.public_model.localeCompare(b.public_model))

export function hasNoProviders(accounts: Account[] | null | undefined): boolean {
  return Array.isArray(accounts) && accounts.length === 0
}

export function hasZeroPublishedRoutes(accounts: Account[] | null | undefined, routes?: Routes | null): boolean {
  if (!Array.isArray(accounts) || accounts.length === 0) return false
  if (routes) return (routes.channels?.length ?? 0) === 0
  return accounts.every((c) => Array.isArray((c as { deployments?: unknown }).deployments) && ((c as { deployments?: unknown[] }).deployments?.length ?? 0) === 0)
}

export function providerSummary(verdict: HealthVerdict | undefined, accounts: Account[] | null | undefined, routes?: Routes) {
  const configured = verdict?.providers.some(p => p.from_config)
  return {
    noProviders: !configured && hasNoProviders(accounts),
    noRoutes: !configured && hasZeroPublishedRoutes(accounts, routes),
    untested: verdict?.providers.some(p => p.state === "untested"),
  }
}
