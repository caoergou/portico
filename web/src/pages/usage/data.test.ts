import { describe, expect, it } from "vitest"
import { verifiedModel } from "../tools/presets"
import {
  dailyPoint, groupedKeyOptions, knownTotal, publicNames, record, spent, sumBills, unitPrice, validDaily, validRecent, type Daily, type Recent,
} from "./data"

const display = publicNames({ models: [{ id: "m" }, { id: "org/m" }], show_providers: false })
const row: Recent = { request_id: "r", time: "2026-12-10T12:00:00Z", capability: "model:managed/m", latency_ms: 100, status: "ok" }
const dim = { dim: "input_tokens", quantity: 4, currency: "USD", cost: 0 }

describe("member usage", () => {
  it.each([false, true])("keeps retired slot history separate from a matching model suffix (providers=%s)", show_providers => {
    const name = "tollarch/coding", capability = "model:" + name
    const request = { ...row, capability, requested_model: name, is_slot: true }
    const day = { day: "2026-12-10", calls: 1, errors: 0, cost: { USD: 3 }, pending_cost_rows: 0, by_capability: { [capability]: 3 } }
    const daily = { daily: [day], by_capability: [{ ...day, capability }], slot_names: [name] }
    const directory = { show_providers, models: [{ id: "coding", name: "coding", availability: "ready" as const }] }
    const display = publicNames(directory, daily.slot_names)
    const denied = record({ ...request, status: "denied" }, display)
    expect(denied.model).toBe(name)
    expect(record(request, publicNames()).model).toBe(name)
    expect(dailyPoint(day, display).models.get(name)).toBe(3)
    expect(record({ ...row, capability }, display).model).toBe(show_providers ? name : "coding")
    const model = { id: "coding", protocols: [], claude: false }
    expect(verifiedModel(request, [model])).toBe("")
    expect(verifiedModel(request, [model, { ...model, id: name }])).toBe(name)
    expect(validRecent({ recent: [request] })).toBe(true)
    expect(validRecent({ recent: [{ ...request, requested_model: "private/key" }] })).toBe(false)
    expect(validDaily(daily)).toBe(true)
    expect(validDaily({ ...daily, slot_names: [""] })).toBe(false)
  })

  it("preserves hidden public model names, including slashes, without exposing suppliers", () => {
    expect(display("model:private/org/m")).toBe("org/m")
    expect(display("model:private/m")).toBe("m")
    expect(display("model:managed/m", "org/m")).toBe("org/m")
    expect(display("model:private/missing")).toBe("")
    expect(display("probe:internal")).toBe("")
  })

  // The gateway's charge verdict decides; the page never infers it from status or price fields.
  it("follows the gateway's charge verdict: not billed, unpriced and pending stay apart", () => {
    const notes = { pending: "Pending", unpriced: "Unpriced" }
    const r = record({ ...row, status: "denied", reason: "unpriced_model", charge: "not_billed", dims: [dim] }, display)
    expect(r).toMatchObject({ result: "unpriced", cost: {}, unbilled: true, pending_cost_rows: 0, unpriced_rows: 0 })
    const unsent = record({ ...row, status: "error", reason: "unsupported_format", charge: "not_billed" }, display)
    expect(unsent).toMatchObject({ unbilled: true, pending_cost_rows: 0 })
    const failed = record({ ...row, status: "error", cost_pending: true, charge: "pending" }, display)
    expect(failed.result).toBe("error")
    const unpriced = record({ ...row, cost_pending: true, charge: "unpriced", dims: [{ ...dim, price_status: "unknown" }] }, display)
    const total = sumBills([r, unsent, failed, unpriced])
    expect(total).toMatchObject({ calls: 4, pending_cost_rows: 1, unpriced_rows: 1 })
    expect(spent(failed, notes, "—")).toBe("Pending")
    expect(spent(unpriced, notes, "—")).toBe("Unpriced")
    expect(knownTotal(total)).toBe("—")
    expect(knownTotal(sumBills([r, unsent]))).toBe("$0.00")
    expect(validRecent({ recent: [{ ...row, charge: "not_billed" }] })).toBe(true)
    expect(validRecent({ recent: [{ ...row, charge: "free" as "pending" }] })).toBe(false)
  })

  it("shows unpriced beside known amounts, never prices unknown dimensions and preserves free rates", () => {
    const r = record({ ...row, charge: "unpriced", dims: [dim, { ...dim, cost: 12, price_status: "unknown" }, { ...dim, currency: "EUR", cost: 0.005 }] }, display)
    expect(spent(r, { pending: "Pending", unpriced: "Unpriced" }, "—")).toBe("$0.00 + < 0.01 EUR + Unpriced")
    expect(unitPrice(null, "USD")).toBe("—")
    expect(unitPrice(0, "USD")).toBe("$0.00")
    expect(unitPrice(0.004, "USD")).toBe("$0.004")
  })

  it("distinguishes missing tokens from zero, including cache usage in input", () => {
    const r = record({ ...row, dims: [dim, { ...dim, dim: "cache_read_tokens" }, { ...dim, dim: "output_tokens", quantity: 0 }] }, display)
    expect(r).toMatchObject({ input: 8, hit: 0.5, output: 0, tokens: 8 })
    expect(record(row, display)).toMatchObject({ input: null, hit: null, output: null, tokens: null })
  })

  it("rejects malformed datasets before rendering", () => {
    expect(validRecent({ recent: [{ ...row, time: "bad" }] })).toBe(false)
    expect(validRecent({ recent: [] })).toBe(true)
    expect(validDaily({ daily: [] } as unknown as Daily)).toBe(false)
  })

})

describe("key choices", () => {
  it("offer every listed key while the rows hold only the chosen one", () => {
    const listed = [{ id: "k-1", name: "laptop" }, { id: "k-2", name: "desktop" }]
    const { active, revoked } = groupedKeyOptions(listed, [{ id: "k-1", name: "laptop" }, { id: "k-old", name: "revoked" }], "k-1", "Unnamed")
    expect(active.map(k => [k.id, k.label])).toEqual([["k-2", "desktop"], ["k-1", "laptop"]])
    expect(revoked.map(k => [k.id, k.label])).toEqual([["k-old", "revoked"]])
    // Without the key list the chosen key still gives a choice.
    expect(groupedKeyOptions(undefined, [], "k-9", "Unnamed").ungrouped.map(k => [k.id, k.label])).toEqual([["k-9", "Unnamed"]])
  })

  it("groups keys into active and revoked and appends prefixes for duplicate names", () => {
    const listed = [
      { id: "k-1", name: "laptop", prefix: "tla_aaa111…" },
      { id: "k-2", name: "laptop", prefix: "tla_bbb222…" },
      { id: "k-3", name: "desktop", prefix: "tla_ccc333…" },
    ]
    const seen = [
      { id: "k-1", name: "laptop" },
      { id: "k-old-1234", name: "laptop" },
      { id: "k-rev-9999", name: "retired" },
    ]
    const grouped = groupedKeyOptions(listed, seen, "", "Unnamed")
    expect(grouped.active.map(k => [k.id, k.label])).toEqual([
      ["k-3", "desktop"],
      ["k-1", "laptop (tla_aaa111…)"],
      ["k-2", "laptop (tla_bbb222…)"],
    ])
    expect(grouped.revoked.map(k => [k.id, k.label])).toEqual([
      ["k-old-1234", "laptop (k-old-12)"],
      ["k-rev-9999", "retired"],
    ])
  })

  it("calls no key revoked while the list of keys is unknown", () => {
    const seen = [{ id: "k-1", name: "laptop" }, { id: "k-2-long-id", name: "laptop" }]
    const grouped = groupedKeyOptions(undefined, seen, "k-9", "Unnamed")
    expect(grouped).toMatchObject({ active: [], revoked: [] })
    expect(grouped.ungrouped.map(k => k.label)).toEqual(["laptop (k-1)", "laptop (k-2-long)", "Unnamed"])
    // An empty list is known: the member has no active key.
    expect(groupedKeyOptions([], seen, "", "Unnamed")).toMatchObject({ active: [], ungrouped: [], revoked: [{ id: "k-1" }, { id: "k-2-long-id" }] })
  })

  it("validates server-side usage fields including matched, summary, buckets, and most_expensive", () => {
    const valid = {
      recent: [row],
      matched: 650,
      summary: { calls: 650, unsuccessful: 140, cost: { USD: 12.5 }, pending_cost_rows: 1 },
      buckets: [{ day: "2026-12-10", calls: 100, errors: 5, cost: { USD: 2 }, pending_cost_rows: 0 }],
      most_expensive: { ...row, request_id: "expensive-1" },
    }
    expect(validRecent(valid)).toBe(true)
    expect(validRecent({ ...valid, matched: -1 })).toBe(false)
    expect(validRecent({ ...valid, summary: { ...valid.summary, unsuccessful: -1 } })).toBe(false)
    expect(validRecent({ ...valid, most_expensive: { ...row, time: "invalid" } })).toBe(false)
  })
})
