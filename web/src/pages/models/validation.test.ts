import { describe, expect, it } from "vitest"
import { editRate } from "../vendors/account"
import { completePrice, configuredRole, editableRate, inheritsGrants, priceInput, priorityValue, protocolMismatch } from "./validation"

describe("saved route constraints", () => {
  it("warns only when creating or moving to an existing name", () => {
    const routes = [{ public_model: "existing" }, { public_model: "protected" }]
    expect(inheritsGrants(routes, "protected", "existing")).toBe(true)
    expect(inheritsGrants(routes, "protected")).toBe(true)
    expect(inheritsGrants(routes, "existing", "existing")).toBe(false)
    expect(inheritsGrants(routes, "new", "existing")).toBe(false)
  })

  it("distinguishes configured order and disabled peers from live health", () => {
    expect(configuredRole({ enabled: true }, 0, 1)).toBe("primary")
    expect(configuredRole({ enabled: true }, 1, 1)).toBe("backup")
    expect(configuredRole({ enabled: true }, 0, 3)).toBe("equal")
    expect(configuredRole({ enabled: false }, 0, 3)).toBe("disabled")
  })

  it("rejects invalid signed priorities independently of browser validation", () => {
    for (const s of ["", " ", "nan", "1e3", "0.5", "-2147483649", "2147483648"]) expect(priorityValue(s)).toBeNull()
    for (const n of [0, 30, -2147483648, 2147483647]) expect(priorityValue(String(n))).toBe(n)
  })

  it("matches only official Gemini paths after account path overrides", () => {
    const base = "HTTPS://GENERATIVELANGUAGE.GOOGLEAPIS.COM:443/v1beta/"
    expect(protocolMismatch("openai-chat", base)).toBe(true)
    expect(protocolMismatch("openai-chat", base + "openai", "/v1beta")).toBe(true)
    expect(protocolMismatch("gemini", base, "/v1beta/openai/")).toBe(true)
    expect(protocolMismatch("openai-chat", base, "/v1beta/openai")).toBe(false)
    expect(protocolMismatch("gemini", base)).toBe(false)
    expect(protocolMismatch("openai-chat", "https://proxy.example/v1beta")).toBe(false)
  })

  it("requires both server prices and preserves explicit zero", () => {
    const valid = { source: "rate_card", currency: "USD", input: 0, output: 0 }
    expect(completePrice(valid)).toBe(true)
    expect(completePrice({ ...valid, input: null })).toBe(false)
    expect(completePrice({ ...valid, output: null })).toBe(false)
    expect(completePrice({ ...valid, currency: "" })).toBe(false)
    expect(completePrice({ ...valid, output: NaN })).toBe(false)
    expect(completePrice(null)).toBe(false)
  })
})

it("fills a missing output price without clearing saved cache prices", () => {
  const saved = { currency: "USD", input_microdollars_per_1m: 2000000,
    cache_read_microdollars_per_1m: 250000, cache_write_microdollars_per_1m: 500000 }
  const field = (key: Parameters<typeof priceInput>[2]) => priceInput(saved, null, key)
  expect(field("output")).toBe("")
  expect(editRate(saved, field("input"), "3")).toEqual({ ...saved, output_microdollars_per_1m: 3000000 })
  const resolved = { currency: "USD", input: 4, output: 5, source: "catalog", cache_read: 6 }
  expect(priceInput({ ...saved, cache_read_microdollars_per_1m: 0 }, resolved, "cache_read")).toBe("0")
  expect(priceInput(undefined, resolved, "cache_read")).toBe("6")
  expect(priceInput(saved, resolved, "input")).toBe("2")
})

it("normalizes historical USD spellings and blocks lossy full-card writes", () => {
  for (const currency of ["usd", " UsD  ", "", undefined]) {
    const saved = { currency, cache_read_microdollars_per_1m: 150000 }
    expect(editableRate(saved)).toBe(true)
    expect(priceInput(saved, null, "cache_read")).toBe("0.15")
  }
  // A price keeps the currency it was entered in; only a malformed code is read-only.
  expect(editableRate({ currency: "CNY" })).toBe(true)
  expect(editableRate({ currency: "EURO" })).toBe(false)
  expect(editableRate({ cache_write_microdollars_per_1m: Number.MAX_SAFE_INTEGER + 1 })).toBe(false)
  expect(editableRate({ cache_write_microdollars_per_1m: -1 })).toBe(false)
})

it("validates catalog tiers and cache rules on saved prices", () => {
  const base = { currency: "USD", input_microdollars_per_1m: 1, output_microdollars_per_1m: 2,
    explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000,
    tiers: [{ above_tokens: 200_000, input_microdollars_per_1m: 2, output_microdollars_per_1m: 4 }] }
  expect(editableRate(base)).toBe(true)
  expect(editableRate({ ...base, cache_write_1h_bps: -1 })).toBe(false)
  expect(editableRate({ ...base, cache_write_1h_microdollars_per_1m: 2 ** 53 })).toBe(false)
  expect(editableRate({ ...base, explicit_cache_read_microdollars_per_1m: -1 })).toBe(false)
  expect(editableRate({ ...base, tiers: [{ above_tokens: 0, input_microdollars_per_1m: 2, output_microdollars_per_1m: 4 }] })).toBe(false)
  expect(editableRate({ ...base, tiers: [{ above_tokens: 200_000, input_microdollars_per_1m: 2 }] })).toBe(false)
})
