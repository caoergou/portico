import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { keyName, masked, mergeAllowedModels, parseUsdMicros, resolveExpiry, uniqueKeyName, validKeys, validPath, type Key } from "./data"
import { KeyLimits } from "../keys"
import { Resources } from "./tools"

it("masks even a malformed long prefix without duplicating an existing ellipsis", () => {
  expect(masked("sample…")).toBe("sample…")
  expect(masked("123456789123hidden")).toBe("123456789123…")
})

it("keeps invalid key lists and path traversals out of management actions", () => {
  expect(validKeys({ keys: [] })).toBe(true)
  expect(validKeys({ keys: [{ id: "abc", name: "example", prefix: "abc", created: "invalid" }] })).toBe(false)
  expect(validKeys({
    keys: [{
      id: "scoped-1",
      name: "ci-runner",
      prefix: "tla_123456",
      expires_at: "2027-01-15T00:00:00Z",
      allowed_models: ["tollarch/coding", "claude-*"],
      sub_budget_micros: 10_000_000,
      ip_allowlist_cidr: "203.0.113.0/24",
    }],
  })).toBe(true)
  expect(validKeys({ keys: [{ id: "bad", name: "bad", prefix: "tla", sub_budget_micros: -1 }] })).toBe(false)
  for (const id of ["", ".", "..", "a/b", "..\\test", null]) expect(validPath(id)).toBe(false)
  expect(validPath("id a")).toBe(true)
})

it("labels a key by operating system and date without sending user agent details", () => {
  expect(keyName("Windows (private detail)", new Date("2026-11-01T12:00:00Z"), "UTC")).toBe("windows-2026-11-01")
})

it("numbers the suggested name when a key made the same day already uses it", () => {
  const today = keyName("Linux", new Date("2026-12-16T09:00:00Z"), "UTC")
  expect(uniqueKeyName(today, [])).toBe("linux-2026-12-16")
  const second = uniqueKeyName(today, ["linux-2026-12-16"])
  expect(second).toBe("linux-2026-12-16-2")
  expect(uniqueKeyName(today, ["LINUX-2026-12-16", second])).toBe("linux-2026-12-16-3")
})

it("accepts this month's use per key and refuses a malformed one", () => {
  const key = { id: "k", name: "laptop", prefix: "tla_1", last_used_ip: "203.0.113.7" }
  expect(validKeys({ keys: [{ ...key, month: { calls: 3, cost: { USD: 1.5, CNY: 6 }, pending_cost_rows: 1 } }] })).toBe(true)
  expect(validKeys({ keys: [key] })).toBe(true)
  for (const month of [{ calls: -1, cost: {}, pending_cost_rows: 0 }, { calls: 1, cost: { usd: 1 }, pending_cost_rows: 0 },
    { calls: 1, cost: [], pending_cost_rows: 0 }, { calls: 1, cost: {}, pending_cost_rows: 0.5 }]) {
    expect(validKeys({ keys: [{ ...key, month } as never] })).toBe(false)
  }
})

it("does not call a key unlimited when its limits cannot be read", () => {
  const key = { id: "k", name: "laptop", prefix: "tla_1" }
  const shown = (item: Key) => renderToStaticMarkup(
    createElement(I18nProvider, { children: createElement(KeyLimits, { item, now: 0 }) }),
  )
  expect(shown(key)).toContain("No limit")
  expect(validKeys({ keys: [{ ...key, limits_unreadable: true }] })).toBe(true)
  expect(shown({ ...key, limits_unreadable: true })).toContain("cannot be read")
  expect(shown({ ...key, limits_unreadable: true })).not.toContain("No limit")
})

it("converts scoped sub-budgets, expiration presets and model allowlists accurately", () => {
  expect(parseUsdMicros("")).toBeNull()
  expect(parseUsdMicros("10")).toBe(10_000_000)
  expect(parseUsdMicros("0.0015")).toBe(1500)
  expect(parseUsdMicros("-5")).toBe("invalid")
  expect(parseUsdMicros("abc")).toBe("invalid")

  const now = Date.parse("2026-12-15T00:00:00Z")
  expect(resolveExpiry("never", "", now, "UTC")).toBeNull()
  expect(resolveExpiry("7", "", now, "UTC")).toBe("2026-12-22T00:00:00.000Z")
  expect(resolveExpiry("custom", "2026-12-31", now, "UTC")).toBe("2026-12-31T23:59:59.000Z")
  expect(resolveExpiry("custom", "2026-12-01", now, "UTC")).toBe("invalid")

  expect(mergeAllowedModels(["m1", "m2"], " m2 , tollarch/* , ")).toEqual(["m1", "m2", "tollarch/*"])
})

it("hides the empty tools and skills section when Capability Hub has no entries and no open query", () => {
  const baseProfile = { principal: { user: "alice" }, public_url: "https://gateway.test", capabilities: [{ kind: "model" }] }
  const hidden = renderToStaticMarkup(
    createElement(I18nProvider, { children: createElement(Resources, { profile: baseProfile, page: "member-tools", search: "", refresh: () => undefined }) }),
  )
  expect(hidden).toBe("")

  const deepLinked = renderToStaticMarkup(
    createElement(I18nProvider, { children: createElement(Resources, { profile: baseProfile, page: "member-tools", search: "open=missing-tool", refresh: () => undefined }) }),
  )
  expect(deepLinked).toContain("Tools and skills")
})

afterEach(() => { vi.unstubAllGlobals() })

it("shows a key's limit and expiry wording in Chinese", () => {
  vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
  const item: Key = {
    id: "scoped", name: "scoped", prefix: "tla_1",
    sub_budget_micros: 12_500_000, sub_budget_currency: "USD", expires_at: "2099-01-15T00:00:00Z",
  }
  const shown = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(KeyLimits, { item, now: 0 }) }))
  expect(shown).toContain("累计上限")
  expect(shown).toContain("有效期至")
  expect(renderToStaticMarkup(createElement(I18nProvider, { children: createElement(KeyLimits, { item: { ...item, expires_at: undefined, sub_budget_micros: undefined }, now: 0 }) }))).toContain("不限")
  expect(renderToStaticMarkup(createElement(I18nProvider, { children: createElement(KeyLimits, { item: { ...item, limits_unreadable: true }, now: 0 }) }))).toContain("读不到这把密钥的限制")
})
