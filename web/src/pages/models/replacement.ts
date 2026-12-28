import { currencyCode } from "@/lib/currency"
import { portalJSON } from "@/lib/portal"
import { strings, type Price } from "./data"
import { sameFallbacks, slotsPath, type Slot } from "./slot-data"

export type Plan = {
  current: Slot
  primary_model: string
  fallback_models: string[]
  rollback?: true
}

type Provider = { id: string; name: string; ready: boolean; context: number; price?: Price }
export type Target = { model: string; groups: string[]; ready: boolean; exempt: boolean; routes: Provider[] }
type Caller = { name: string; service: boolean; client: string; requests: number; raw?: string }
type Traffic = { members: number; services: number; callers: Caller[]; failures: number; last_failure?: string }
export const checks = ["access", "tools", "streaming", "context", "continuation"] as const
const states = ["verified", "unknown", "incompatible", "unused"] as const
export const reasons = ["unavailable", "tools", "streaming", "context", "continuation", "access", "billing", "subscription", "restricted", "rollback_unverified", "protocol", "evidence", "pending"] as const
export type Review = {
  name: string; revision: number; token: string; allowed: boolean; reasons: string[]
  current: Target[]; proposed: Target[]; traffic: Traffic; max_input: number
  checks: Record<typeof checks[number], typeof states[number]>
}

const count = (n: number) => Number.isSafeInteger(n) && n >= 0
const rate = (n: number | null) => n === null || Number.isFinite(n) && n >= 0
const provider = (p: Provider) => typeof p.id === "string" && typeof p.name === "string" && typeof p.ready === "boolean" &&
  count(p.context) && (p.price == null || currencyCode(p.price.currency) && typeof p.price.source === "string" &&
    rate(p.price.input) && rate(p.price.output))

// A review authorizes one exact change, including the order of both lists.
function order(rows: Target[], primary: string, fallback: string[] = []) {
  return Array.isArray(rows) && sameFallbacks(rows.map(r => r.model), [primary, ...fallback]) && rows.every(r =>
    strings(r.groups) && typeof r.ready === "boolean" && typeof r.exempt === "boolean" && Array.isArray(r.routes) && r.routes.every(provider))
}

export function reviewChange({ current, primary_model, fallback_models, rollback }: Plan, signal: AbortSignal) {
  const { name, revision } = current
  return portalJSON<Review>(slotsPath + "/review", {
    method: "POST", signal, body: { name, revision, primary_model, fallback_models, rollback },
    validate: r => r.name === name && r.revision === revision && typeof r.allowed === "boolean" && strings(r.reasons) &&
      (r.allowed ? typeof r.token === "string" && !!r.token && !r.reasons.length : !!r.reasons.length) &&
      order(r.current, current.primary_model, current.fallback_models) && order(r.proposed, primary_model, fallback_models) &&
      Object.keys(r.checks).length === checks.length && checks.every(k => states.includes(r.checks[k])) &&
      count(r.max_input) && count(r.traffic.members) &&
      count(r.traffic.services) && count(r.traffic.failures) && (r.traffic.last_failure === undefined || typeof r.traffic.last_failure === "string") &&
      Array.isArray(r.traffic.callers) && r.traffic.callers.every(c => typeof c.name === "string" &&
        typeof c.service === "boolean" && typeof c.client === "string" && count(c.requests) && (c.raw === undefined || typeof c.raw === "string")),
  })
}
