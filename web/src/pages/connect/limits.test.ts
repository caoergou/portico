import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it, onTestFinished, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import { TimeZoneProvider } from "@/lib/time-zone"
import { Limits } from "./limits"
import { validLimits, type Limit } from "./data"

const daily: Limit = { period: "daily", layer: "person", currency: "USD", limit: 5000000, spent: 4000000,
  held: 1000000, remaining: 0, resets_at: "2026-12-14T00:00:00+08:00" }
function limits(limits: Limit[], keyOnly = false) {
  return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Limits, {
    data: { limits }, keyOnly, loading: false, error: null, reload: () => undefined,
  }) }))
}

it("translates only a confirmed unnamed group and preserves the saved name and key", () => {
  const group: Limit = { ...daily, layer: "group", label: "selfhost", default_group: true }
  expect(validLimits({ limits: [group] })).toBe(true)
  expect(limits([group])).toContain("Limit per member · Default group")
  expect(limits([{ ...group, layer: "group_pool" }])).toContain("Shared group limit · Default group")
  for (const layer of ["group", "group_pool", "key"] as const) {
    const html = limits([{ ...daily, layer, label: "selfhost" }])
    expect(html).toContain("selfhost")
    expect(html).not.toContain("Default group")
  }
  expect(validLimits({ limits: [{ ...group, default_group: "true" as never }] })).toBe(false)
  expect(validLimits({ limits: [{ ...group, layer: "key" }] })).toBe(false)
})

it("keeps a paused default group separate from a group named selfhost", () => {
  const paused: Limit = { ...daily, layer: "group", limit: 0, spent: 0, held: 0, label: "selfhost" }
  const html = limits([paused, { ...paused, default_group: true }, { ...paused, default_group: true, period: "monthly" }])
  expect(html.match(/Spending paused/g)).toHaveLength(2)
  expect(html).toContain("Default group")
  expect(html).toContain("selfhost")
})

it("offers the jump to the models only when several cards stand above them", () => {
  expect(limits([daily])).not.toContain("Jump to models")
  expect(limits([daily, { ...daily, period: "monthly" }])).toContain("Jump to models")
  // Paused limits of one source share a card.
  const paused = { ...daily, limit: 0, spent: 0, held: 0, remaining: 0 }
  expect(limits([paused, { ...paused, period: "monthly" }])).not.toContain("Jump to models")
})

it("puts held balances first, formats micro amounts separately and hides limits for key sign-in", () => {
  const html = limits([{ ...daily, currency: "EUR", remaining: 5000, period: "monthly" }, daily])
  expect(html).toMatch(/\$0\.00 left today.*Resets.*\$5\.00 of \$5\.00 used.*\$1\.00.*reserved for unfinished requests.*Personal.*Active requests/)
  expect(html).toContain("&lt; 0.01 EUR left this month")
  expect(limits([{ ...daily, spent: null, remaining: null, held: null }])).not.toContain("$0.00")
  const covered = limits([{ ...daily, unpriced_requests: 1, used_is_lower_bound: false }])
  expect(covered).toContain("1 finished request has an unknown cost")
  expect(covered).not.toContain("too high")
  const partial = limits([{ ...daily, held: 0, remaining: 1000000, unpriced_requests: 2, used_is_lower_bound: true }])
  expect(partial).toMatch(/\$1\.00.*\$4\.00/)
  expect(partial).toContain("2 finished requests have an unknown cost, so the amount left may be too high.")
  expect(limits([{ ...daily, unpriced_requests: 1, used_is_lower_bound: true }])).toContain("1 finished request has an unknown cost, so the amount left may be too high.")
  // An earlier replica does not say whether the amount is complete.
  expect(limits([{ ...daily, unpriced_requests: 1 }])).toContain("the amount left may be too high")
  expect(limits([{ ...daily, unpriced_requests: 0 }])).not.toContain("unknown cost")
  // The number opens the same requests in My usage. A shared limit counts others too.
  const period = { ...daily, unpriced_requests: 2, starts_at: "2026-12-13T00:00:00+08:00" }
  const href = /href="(\/usage[^"]+)"/.exec(limits([period]))![1].replaceAll("&amp;", "&")
  expect(Object.fromEntries(new URLSearchParams(href.split("?")[1]))).toEqual({ cost: "uncounted", from: period.starts_at, to: period.resets_at })
  expect(limits([{ ...period, layer: "group_pool" }])).not.toContain("href")
  expect(limits([{ ...period, layer: "key", period: "total", starts_at: undefined }])).not.toContain("href")
  expect(limits([daily], true)).toContain("Sign in with your account")
  expect(limits([])).toContain("No spending limit")
})

it("says who ends a pause instead of a reset time, and keeps the text of a limit that is used up", () => {
  const month: Limit = { ...daily, period: "monthly", spent: 300000, held: 0, remaining: 0, limit: 300000, resets_at: "2027-01-01T00:00:00Z" }
  const everyoneZero = limits([{ ...month, layer: "everyone", limit: 0 }])
  expect(everyoneZero).toContain("Default spending limit is zero")
  expect(everyoneZero).toContain("The default spending limit for everyone is zero")
  expect(everyoneZero).not.toContain("Spending paused")
  const used = limits([month])
  expect(used).toContain("Used up, new requests are refused")
  expect(used).toContain("Resets Jan 1")
  for (const layer of ["person", "group"] as const) {
    const paused = limits([{ ...month, layer, limit: 0 }])
    expect(paused).toMatch(/Spending paused.*Ask an administrator to resume spending/)
    expect(paused).not.toMatch(/Resets|Used up|refused/)
  }
  // An exchange rate that is missing does not hide the pause, which comes first.
  const unknown: Limit = { ...month, limit: 0, spent: null, held: null, remaining: null }
  expect(limits([unknown])).toMatch(/Spending paused(?!.*exchange rate)/)
  expect(limits([month, unknown])).toMatch(/Spending paused.*Used up/)
  // The limit of a key cannot be paused, and nobody can raise it.
  const key = limits([{ ...month, layer: "key", period: "total", limit: 0 }])
  expect(key).toMatch(/Used up, new requests are refused.*Use a key with a higher limit/)
  expect(key).not.toMatch(/paused|administrator/)
})

it("says when the month started only when the gateway does", () => {
  const draw = (monthStart?: string) => renderToStaticMarkup(createElement(I18nProvider, { children: createElement(TimeZoneProvider, { local: "Asia/Shanghai", children: createElement(Limits, {
    data: { limits: [] }, keyOnly: false, loading: false, error: null, reload: () => undefined, monthStart }) }) }))
  expect(draw("2026-11-01T00:00:00Z")).toContain("so this month counts from 2026-11-01 08:00 UTC+8.")
  expect(draw()).not.toContain("counts from")
})

it("shows when a limit resets on the selected clock, and nothing else moves", () => {
  onTestFinished(() => { vi.unstubAllGlobals() })
  const draw = (zone: string) => {
    vi.stubGlobal("localStorage", { getItem: (key: string) => key === "tollarch-time-zone" ? zone : "en" })
    return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(TimeZoneProvider, { local: "Asia/Shanghai", children: createElement(Limits, {
      data: { limits: [{ ...daily, resets_at: "2027-01-01T00:00:00Z" }] }, keyOnly: false, loading: false, error: null, reload: () => undefined,
    }) }) }))
  }
  expect(draw("")).toContain("Resets Jan 1, 08:00")
  expect(draw("utc")).toBe(draw("").replace("Jan 1, 08:00", "Jan 1, 00:00"))
})

const month: Limit = { ...daily, period: "monthly", layer: "group", label: "Staff", currency: "CNY",
  limit: 360000000, spent: 1180000, held: 840000, remaining: 357980000 }

it("names the actual balance and reserved share without listing other periods or rounding down to zero", () => {
  const html = limits([month])
  expect(html).toContain("357.98 CNY left this month")
  expect(html).toContain("2.02 CNY of 360.00 CNY used")
  expect(html).toContain("0.84 CNY of it reserved for unfinished requests")
  expect(html).toMatch(/aria-label="[^"]*Monthly limit[^"]*less than 1%[^"]*"/)
  expect(html).toContain("Staff")
  expect(html).not.toMatch(/0% used|Available|No limit:|open-periods|Runs out first|Weekly|Daily/)
})

it("says how much of what was spent the limit leaves out", () => {
  expect(limits([{ ...month, not_counted: { USD: 0.05 } }])).toContain("Another $0.05 spent does not count toward this limit")
  expect(limits([month])).not.toContain("does not count")
  expect(validLimits({ limits: [{ ...month, not_counted: { USD: -1 } }] })).toBe(false)
})

it("separates near, temporarily held, used up, paused and unknown money", () => {
  const near = limits([{ ...daily, remaining: 1000000, held: 0 }])
  expect(near).toContain("Near limit")
  expect(near).not.toContain("reserved")
  expect(limits([{ ...daily, remaining: 1000001, held: 0, spent: 3999999 }])).not.toContain("Near limit")
  expect(limits([daily])).toContain("Active requests")
  expect(limits([{ ...daily, spent: daily.limit, held: 0 }])).toContain("Used up, new requests are refused")
  expect(limits([{ ...daily, limit: 0, spent: 0, held: 0 }])).toContain("Spending paused")
  const pending = limits([{ ...daily, remaining: null, held: null, spent: null }])
  expect(pending).toContain("Pending")
  expect(pending).not.toMatch(/Used up|reserved|role="img"/)
})

it("puts what stops requests first, and shows a pause once without a reset", () => {
  const open: Limit = { ...daily, spent: 1000000, held: 0, remaining: 4000000 }
  const unknown: Limit = { ...open, period: "monthly", remaining: null, spent: null, held: null }
  const usedUp: Limit = { ...open, period: "weekly", spent: 5000000, remaining: 0 }
  const order = (rows: Limit[]) => [...limits(rows).matchAll(/data-period="(\w+)"/g)].map(m => m[1])
  expect(order([open, unknown])).toEqual(["monthly", "daily"])
  expect(order([open, unknown, usedUp])).toEqual(["weekly", "monthly", "daily"])
  expect(order([open, usedUp, { ...usedUp, period: "monthly" }])).toEqual(["weekly", "monthly", "daily"])
  expect(limits([open, unknown])).toMatch(/New requests are refused.*exchange rate is missing.*\$4\.00 left today/)
  const paused = limits(["CNY", "USD"].map(currency => ({ ...open, period: "monthly", currency, limit: 0, spent: 0, remaining: 0 })))
  expect(paused.match(/<article/g)).toHaveLength(1)
  expect(paused).toMatch(/Spending paused.*Ask an administrator to resume spending/)
  expect(paused.replace(/<[^>]*>/g, " ")).not.toMatch(/Resets|\bused\b|\bleft\b/)
})

it("adds up after a conversion", () => {
  onTestFinished(() => setDisplayCurrency(undefined))
  setDisplayCurrency({ display: "CNY", rates: { CNY: 0.14 } })
  const row: Limit = { ...daily, limit: 5000000, spent: 4000, held: 0, remaining: 4996000 }
  expect(limits([row])).toMatch(/35\.69 CNY left today.*0\.02 CNY of 35\.71 CNY used/)
  expect(limits([{ ...row, spent: 100, remaining: 4999900 }])).toContain("&lt; 0.01 CNY of 35.71 CNY used")
})

it("identifies the first binding limit, shared spending and a key without inventing its reset", () => {
  const key: Limit = { ...daily, layer: "key", label: "Laptop", period: "total", spent: 4900000, held: 0, remaining: 100000 }
  const shared: Limit = { ...daily, layer: "group_pool", label: "Engineering", spent: 3500000, held: 0, remaining: 1500000 }
  expect(limits([shared, key])).toContain("Laptop")
  expect(limits([shared, key])).toMatch(/Runs out first.*Engineering/)
  expect(limits([key])).not.toContain("Resets")
  expect(limits([shared])).toMatch(/Shared group limit.*Engineering|Engineering.*Shared group limit/)
  expect(limits([shared])).toContain("used by the group")
  expect(limits([shared, month])).not.toContain("Runs out first")
  expect(limits([shared, { ...key, remaining: null }])).not.toContain("Runs out first")
})

it("compares only converted balances and leaves ties without a first-place claim", () => {
  const personal = { ...daily, remaining: 2000000, spent: 3000000, held: 0 }
  const team = { ...month, remaining: 10000000, spent: 350000000, held: 0 }
  expect(limits([personal, team])).not.toContain("Runs out first")
  onTestFinished(() => setDisplayCurrency(undefined))
  setDisplayCurrency({ display: "USD", rates: { CNY: 0.14 } })
  expect(limits([personal, team])).toMatch(/\$1\.40 left this month.*Runs out first.*\$2\.00 left today/)
  expect(limits([personal, { ...personal, period: "weekly" }])).not.toContain("Runs out first")
})

it("uses the supplied display name as text and keeps a partial total pending", () => {
  const html = limits([{ ...month, group_name: "<img src=x>", label: "hidden-id", spent: null }])
  expect(html).toContain("&lt;img src=x&gt;")
  expect(html).not.toMatch(/hidden-id|<img|role="img"/)
  expect(html).toContain("Pending")
  expect(html).toContain("0.84 CNY reserved for unfinished requests")
})
