import { portalJSON } from "@/lib/portal"

// One provider row is every route of one account and one provider model. The API
// formats are a detail of the row. Stored routes keep their IDs and history.
type Routed = { id: string; priority: number; revision: number; enabled: boolean; upstream_model: string }
export type Row<R extends Routed = Routed> = {
  key: string
  connection: string
  upstream: string
  routes: R[]
  priority: number
  enabled: "all" | "some" | "none"
}

export function providerRows<R extends Routed>(routes: R[], account: (route: R) => string | undefined): Row<R>[] {
  const rows = new Map<string, Row<R>>()
  for (const route of routes) {
    const connection = account(route) ?? ""
    const key = connection + "\u0000" + route.upstream_model
    const row = rows.get(key) ?? { key, connection, upstream: route.upstream_model, routes: [], priority: route.priority, enabled: "none" }
    row.routes.push(route)
    row.priority = Math.max(row.priority, route.priority)
    rows.set(key, row)
  }
  for (const row of rows.values()) {
    const on = row.routes.filter((r) => r.enabled).length
    row.enabled = on === row.routes.length ? "all" : on ? "some" : "none"
  }
  // Rows with the same priority keep the order of the gateway.
  return [...rows.values()].sort((a, b) => b.priority - a.priority)
}

// Whether the model keeps a provider without this row. A route without a known
// account can belong to this one, so it does not count.
export const otherRemains = (rows: Row[], connection: string, upstream: string) =>
  rows.some((row) => !!row.connection && (row.connection !== connection || row.upstream !== upstream))

// Rows at the same priority share requests, so they share a place: 0 is the first
// choice, 1 the first backup. Only the order matters, never the number.
export function places(rows: Row[]) {
  const levels = [...new Set(rows.map((r) => r.priority))]
  return rows.map((r) => levels.indexOf(r.priority))
}

export type RouteRef = { id: string; revision: number; priority: number }

// Move one row and give every route a priority that follows the new order. All
// routes of one row get the same priority.
export function orderPlan(rows: Row[], from: number, to: number): RouteRef[] {
  if (from === to || !rows[from] || !rows[to]) return []
  const next = rows.slice()
  const [moved] = next.splice(from, 1)
  next.splice(to, 0, moved)
  return next.flatMap((row, i) => row.routes.map((r) => ({ id: r.id, revision: r.revision, priority: next.length - 1 - i })))
}

export function saveOrder(model: string, routes: RouteRef[]) {
  return portalJSON<{ ok: boolean }>("/admin/api/channels/order", {
    method: "POST", body: { model, routes }, validate: (r) => r?.ok === true,
  })
}

// Removal archives every route of the row in one write, after disabling them.
export function removeRow(row: Row, removalGroups?: string[] | null) {
  return portalJSON<{ ok: boolean }>("/admin/api/channels/archive", {
    method: "POST", body: { removal_groups: removalGroups ?? [], routes: row.routes.map(({ id, revision, priority }) => ({ id, revision, priority })) },
    validate: (r) => r?.ok === true,
  })
}
