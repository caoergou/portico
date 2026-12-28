import { createElement as h, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import type { BudgetRefusal } from "@/components/budget-refusal"
import { I18nProvider } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import { TimeZoneProvider } from "@/lib/time-zone"
import { validAudit, type Trace } from "../traces/data"
import { RequestView } from "../traces/request"
import { publicNames, record, validRecent } from "./data"
import { Details } from "./requests"

afterEach(() => {
  vi.unstubAllGlobals()
  setDisplayCurrency(undefined)
})

const row = { request_id: "req-724", time: "2026-12-21T10:15:00Z", user: "bob", status: "denied",
  capability: "model:m", latency_ms: 0, charge: "not_billed" as const }
const shared = { layer: "group_pool", period: "week", resets_at: "2026-12-28T00:00:00+08:00" } as const
const amounts = { currency: "CNY", limit_micros: "10000000", spent_micros: "9999999", held_micros: "0", needed_micros: "2" }
const full = { ...shared, ...amounts, owner_id: "eng&A", owner_name: "Engineering <img>" }

function render(children: ReactNode, locale: string) {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, { children: h(TimeZoneProvider, { local: "UTC", children }) }))
}
function admin(budget_refusal?: BudgetRefusal, extra?: Partial<Trace>) {
  const trace = { ...row, cause: "limit", observed: { kind: "not_sent" }, budget_refusal, ...extra }
  expect(validAudit({ rows: [trace], matched: 1 })).toBe(true)
  return render(h(RequestView, { row: trace, names: new Map() }), "zh-CN")
}
function member(budget_refusal?: BudgetRefusal) {
  const recent = { ...row, reason: "budget_exceeded", budget_refusal }
  expect(validRecent({ recent: [recent] })).toBe(true)
  return render(h(Details, { row: record(recent, publicNames()), cost: "Not billed", embedded: true }), "en")
}

it("shows the recorded limit's currency down to the last micro-unit, not today's conversion", () => {
  setDisplayCurrency({ display: "USD", rates: { CNY: 0.125 } })
  const html = admin(full)
  for (const part of ["组共用额度", "每周", "Engineering &lt;img&gt;", "10.00 CNY", "9.999999 CNY", "0.00 CNY",
    "0.000002 CNY", "2026-12-27 16:00:00 UTC", 'href="/people?groups&amp;budget=eng%26A&amp;mode=pool"']) expect(html).toContain(part)
  expect(html).not.toMatch(/额度用完|<img>/)
  const own = member({ ...amounts, layer: "person", period: "day", held_micros: "1" })
  for (const part of ["Personal limit", "Daily", "9.999999 CNY", "0.000001 CNY", "0.000002 CNY"]) expect(own).toContain(part)
  expect(own).not.toContain("/people")
  const large = member({ ...amounts, layer: "person", period: "day", spent_micros: "9007199254740993", needed_micros: "9223372036854775807" })
  expect(large).toContain("9,007,199,254.740993 CNY")
  expect(large).toContain("9,223,372,036,854.775807 CNY")
})

it("shows only the member's shared limit verdict and reset without inventing amounts", () => {
  const html = member(shared)
  expect(html).toContain("Shared group limit")
  expect(html).toContain("Weekly")
  expect(html).toContain("2026-12-27 16:00:00 UTC")
  expect(html).not.toMatch(/Already reserved|Limit at the time|Engineering|CNY|\$0|\/people|reached a limit/)
})

it("opens the affected limit, distinguishing the group's two policies and a service key's owner", () => {
  expect(admin({ ...full, layer: "group" })).toContain("budget=eng%26A&amp;mode=limits")
  expect(admin(shared)).not.toContain("查看当前上限")
  expect(admin({ layer: "everyone", period: "month" })).toContain('href="/people?groups"')
  const paused = admin({ layer: "person", period: "day", paused: true, owner_id: "bob" })
  expect(paused).toContain('href="/people/bob"')
  expect(paused).toContain("个人上限已暂停")
  const key = admin({ layer: "key", period: "total", owner_id: "key-17", ...amounts },
    { user: "svc&2", service_account: { name: "Reports" }, cause: "key_limit" })
  expect(key).toContain('href="/people?services=svc%262&amp;budget_key=key-17"')
  expect(key).not.toMatch(/重置/)
  expect(admin({ layer: "key", period: "total", owner_id: "key&21", ...amounts }))
    .toContain('href="/people/bob?budget_key=key%2621"')
})

it("only calls an explicitly unrecorded decision missing, including while a task receipt loads", () => {
  expect(member({ unrecorded: true })).toMatch(/Limit reached.*not recorded/)
  expect(admin({ unrecorded: true })).toContain("额度用完 · 当时未记录额度明细")
  expect(member()).not.toContain("budget-refusal")
  expect(admin(undefined, { error: "principal_rate_limited" })).not.toContain("budget-refusal")
})

it("rejects malformed evidence rather than reporting an amount of zero", () => {
  for (const bad of [
    { held_micros: -1 }, { held_micros: "-1" }, { spent_micros: 1.1 }, { spent_micros: "1.1" },
    { limit_micros: 0 }, { currency: undefined }, { resets_at: "?" },
  ]) {
    const invalid = { ...row, budget_refusal: { ...full } }
    // Corrupt a valid response at runtime, before either page validates it.
    Object.assign(invalid.budget_refusal, bad)
    expect(validRecent({ recent: [invalid] })).toBe(false)
    expect(validAudit({ rows: [invalid], matched: 1 })).toBe(false)
  }
})
