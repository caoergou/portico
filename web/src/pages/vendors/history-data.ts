import type { CostSummary } from "../overview/overview-data"
import type { Account, Directory, Route } from "./contract"

export type Speed = {
  total_p50_ms?: number | null
  non_stream_tps_p50?: number | null
  speed_status?: "known" | "few" | "no_stream" | "missing_usage" | "no_success" | "stream_failed" | "unmeasured"
  speed_samples?: number | null; ttft_p50_ms?: number | null; ttft_p95_ms?: number | null
  output_tps_p50?: number | null; output_tps_p95?: number | null
}
export type Attempts = Speed & CostSummary & {
  upstream_id: string; requests: number; success_rate: number | null
  // Of the attempts that say something about the provider.
  succeeded: number; failed: number
  p50_latency_ms?: number | null; p95_latency_ms?: number | null
  daily?: number[]; models?: (Speed & { upstream_model: string })[]
}
export type History = { upstreams: Attempts[]; daily_from?: string }

// A missing account invalidates totals. The attempts add up, their rates do not.
// Percentiles cannot be combined across multiple independent samples.
export function aggregate(accounts: Account[], stats: Map<string, Attempts>) {
  const rows = accounts.flatMap(a => stats.get(a.id) ?? [])
  if (!accounts.length || rows.length !== accounts.length) return
  const requests = rows.reduce((n, row) => n + row.requests, 0)
  const succeeded = rows.reduce((n, row) => n + row.succeeded, 0)
  const judged = rows.reduce((n, row) => n + row.failed, succeeded)
  const speed = rows.filter(row => (row.speed_samples ?? 0) > 0)
  const validCost = rows.every(row => row.cost && Object.entries(row.cost).every(([k, v]) => /^[A-Z]{3}$/.test(k) && Number.isFinite(v)))
  const cost: Record<string, number> | undefined = validCost ? {} : undefined
  if (cost) {
    for (const row of rows) {
      for (const [k, v] of Object.entries(row.cost)) cost[k] = (cost[k] ?? 0) + v
    }
  }
  const daily = Array.from({ length: 30 }, (_, i) => rows.reduce((n, row) => {
    const count = row.daily?.[i]
    return count != null && count >= 0 ? n + count : NaN
  }, 0))
  return {
    requests, daily, cost, pending: rows.reduce((n, row) => n + row.pending_cost_rows, 0),
    success: judged ? succeeded / judged : null,
    median: speed.length === 1 ? speed[0].ttft_p50_ms : null,
  }
}

export function role(route: Route, directory: Directory) {
  if (!route.enabled) return "disabled"
  const siblings = directory.channels?.filter(c => c.enabled && c.public_model === route.public_model && c.protocol === route.protocol) ?? []
  if (!siblings.some(c => c.id === route.id)) return "unknown"
  const ready = siblings.filter(c => directory.channel_status[c.id]?.state === "ready")
  const active = ready.length ? ready : siblings
  const highest = active.reduce((n, c) => Math.max(n, c.priority ?? 0), -Infinity)
  const tier = active.filter(c => (c.priority ?? 0) === highest)
  if (!tier.some(c => c.id === route.id)) return "backup"
  return tier.length > 1 ? "equal" : "primary"
}
