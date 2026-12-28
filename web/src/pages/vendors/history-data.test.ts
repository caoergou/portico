import { expect, it } from "vitest"
import type { Account, Directory, Route } from "./contract"
import { validHistory } from "./list"
import { aggregate, role, type Attempts, type History } from "./history-data"

it("adds up what the attempts showed and refuses incomplete totals or combined percentiles", () => {
  const accounts = [{ id: "a" }, { id: "b" }] as Account[]
  const a = { upstream_id: "a", requests: 9, success_rate: 1, succeeded: 9, failed: 0, pending_cost_rows: 1, cost: { USD: 2 },
    daily: [5], speed_samples: 3, ttft_p50_ms: 125 }
  const rows = new Map<string, Attempts>([["a", a]])
  expect(aggregate(accounts, rows)).toBeUndefined()
  rows.set("b", { ...a, upstream_id: "b", requests: 3, success_rate: 0, succeeded: 0, failed: 1, speed_samples: 0 })
  const totals = aggregate(accounts, rows)
  // Two attempts of the second account say nothing about it, such as canceled ones.
  expect(totals).toMatchObject({ success: 0.9, requests: 12, median: 125, cost: { USD: 4 }, pending: 2 })
  expect(totals?.daily[0]).toBe(10)
  expect(totals?.daily[1]).toBeNaN()
  rows.set("b", { ...a, upstream_id: "b" })
  expect(aggregate(accounts, rows)).toMatchObject({ median: null })
  const silent = { ...a, success_rate: null, succeeded: 0, failed: 0 }
  expect(aggregate(accounts, new Map([["a", silent], ["b", { ...silent, upstream_id: "b" }]]))).toMatchObject({ requests: 18, success: null })
  expect(validHistory({ upstreams: [a] })).toBe(true)
  expect(validHistory({ upstreams: [{ ...a, failed: undefined }] } as unknown as History)).toBe(false)
})

it("ranks available routes first", () => {
  const a = { id: "a", priority: 9, enabled: true, public_model: "Model" } as Route
  const b = { ...a, id: "b", priority: 1 }
  const data = { channels: [a, b], channel_status: {
    a: { state: "cooldown", cooldown_until: "2026-06-15T00:00:00Z" }, b: { state: "ready" },
  } } as unknown as Directory
  expect(role(a, data)).toBe("backup")
  expect(role(b, data)).toBe("primary")
  data.channel_status.b = { state: "cooldown", cooldown_until: "2026-06-16T00:00:00Z" }
  b.priority = a.priority
  expect(role(b, data)).toBe("equal")
})
