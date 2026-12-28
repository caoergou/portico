import { expect, it } from "vitest"
import { billingQueryPath } from "../traces/billing-data"
import { auditPath, validFunding } from "../traces/data"
import { callerSources } from "./caller-sources"

it.each(["bob+研发", "svc_runner"])("keeps %s, its spending window and the exact ring segment across both exports", user => {
  const bounds = { from: "2026-11-30T17:00:00Z", to: "2026-12-31T16:00:00Z" }
  const source = callerSources(user, bounds.from, bounds.to)
  const scope = { user, ...bounds }
  const query = (path: string) => new URL(path, "https://example.invalid").searchParams
  expect(Object.fromEntries(query(source.path))).toEqual({ ...scope, limit: "1", include_config: "0" })
  const funding = "sub_" + "a".repeat(32)
  const selected = query(source.records(funding))
  expect(Object.fromEntries(selected)).toEqual({ ...scope, funding })
  selected.set("model", "studio")
  for (const csv of [true, false]) {
    const traces = query(auditPath(selected, csv, 0)!)
    const billing = query(billingQueryPath(selected, { defaultBounds: bounds, csv })!)
    for (const [key, value] of selected) {
      expect(traces.get(key)).toBe(value)
      expect(billing.get(key)).toBe(value)
    }
  }
})

it("accepts only typed historical resource references", () => {
  const source = { mode: "subscription_quota", subscription_id: "sub_" + "a".repeat(32), approval_revision: 1 }
  expect(validFunding({ ...source, allowance_refs: ["weekly"] })).toBe(true)
  expect(validFunding({ ...source, allowance_refs: [2 as unknown as string] })).toBe(false)
  expect(validFunding({ ...source, approval_revision: -1 })).toBe(false)
})

it("keeps all retained dates and the public model of a legacy link in billing and FOCUS", () => {
  const defaultBounds = { from: "2026-12-01", to: "2026-12-31" }
  const q = new URLSearchParams({ user: "bob", subscription: "sub_demo", range: "all", capability: "model:managed/studio" })
  const params = (path: string) => Object.fromEntries(new URL(path, "https://example.invalid").searchParams)
  const audit = params(auditPath(q, true, 0)!)
  expect(audit).toEqual({ user: "bob", subscription: "sub_demo", model: "studio" })
  for (const csv of [true, false]) {
    expect(params(billingQueryPath(q, { defaultBounds, csv })!)).toEqual({ ...audit, range: "all" })
    expect(params(billingQueryPath(new URLSearchParams(), { defaultBounds, csv })!)).toEqual(defaultBounds)
  }
})

it.each(["from", "to"])("preserves a caller's open %s boundary through both billing exports", edge => {
  const defaultBounds = { from: "2026-12-01", to: "2026-12-31" }
  const scope = { [edge]: "2026-11-30", user: "bob", subscription: "sub_demo" }
  for (const csv of [true, false]) {
    const path = billingQueryPath(new URLSearchParams(scope), { defaultBounds, csv })!
    expect(Object.fromEntries(new URL(path, "https://example.invalid").searchParams)).toEqual({ ...scope, range: "open" })
  }
})
