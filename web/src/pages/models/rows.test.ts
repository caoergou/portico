import { expect, it } from "vitest"
import { orderPlan, places, providerRows } from "./rows"

const route = (id: string, account: string, upstream: string, priority: number, enabled = true) =>
  ({ id, account, upstream_model: upstream, priority, revision: 2, enabled })

it("groups the API formats of one provider model into one row ordered by priority", () => {
  const routes = [route("a1", "a", "m", 1), route("a2", "a", "m", 3), route("b1", "b", "m", 5, false), route("a3", "a", "n", 3)]
  const rows = providerRows(routes, r => r.account)
  expect(rows.map(r => [r.connection, r.upstream, r.routes.map(x => x.id), r.priority, r.enabled])).toEqual([
    ["b", "m", ["b1"], 5, "none"], ["a", "m", ["a1", "a2"], 3, "all"], ["a", "n", ["a3"], 3, "all"],
  ])
  expect(places(rows)).toEqual([0, 1, 1])
  expect(providerRows([route("x", "a", "m", 1), route("y", "a", "m", 1, false)], r => r.account)[0].enabled).toBe("some")
})

it("moves a row and gives every route of a row the same priority", () => {
  const rows = providerRows([route("a1", "a", "m", 7), route("a2", "a", "m", 2), route("b1", "b", "m", 5)], r => r.account)
  expect(orderPlan(rows, 0, 1)).toEqual([
    { id: "b1", revision: 2, priority: 1 }, { id: "a1", revision: 2, priority: 0 }, { id: "a2", revision: 2, priority: 0 },
  ])
  expect(orderPlan(rows, 0, 0)).toEqual([])
  expect(orderPlan(rows, 1, 2)).toEqual([])
})
