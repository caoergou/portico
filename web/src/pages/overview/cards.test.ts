import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it, onTestFinished, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import { TimeZoneProvider } from "@/lib/time-zone"
import type { HealthVerdict, ProviderHealth } from "../status/health"
import { MemberUsage } from "../people/meter"
import { MembersCard, SpendCard, StatusLine } from "./cards"
import type { FlowStats, Group, Overview } from "./overview-data"

const members = (person: object, zone?: string, local = "UTC", month_start?: string, groups: Group[] = []) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(TimeZoneProvider, { local,
  children: createElement(MembersCard, { overview: { by_person: [{ user: "a", name: "A", calls: 1, cost: {}, pending_cost_rows: 0 }], budget: { month_start } } as unknown as Overview,
    people: [{ user: "a", groups: [], ...person }] as never, months: new Map([["a", { spent: {}, ...person }]]) as never,
    monthZone: zone, groups, showAll: false, onShowAll: () => {} }) })))

it("shows the same default group and saved names in member rows and shared warnings", () => {
  const pool = { ...limit, layer: "group_pool", group: "selfhost", label: "Previous name", state: "near", used_percent: 90 }
  const person = { groups: ["selfhost"], limits: [pool], limit_state: "near" }
  const plain = members(person, undefined, "UTC", undefined, [{ name: "selfhost" }])
  expect(plain).toContain('title="Default group"')
  expect(plain).toContain("Shared by Default group")
  for (const display_name of ["Build Team", "Selfhost", "selfhost"]) {
    const html = members(person, undefined, "UTC", undefined, [{ name: "selfhost", display_name }])
    expect(html).toContain(`title="${display_name}"`)
    expect(html).toContain(`Shared by ${display_name}`)
  }
})

it("names the zone of the budget month, only beside another zone", () => {
  expect(members({}, undefined, "Asia/Shanghai")).toContain("Budget this month (UTC)<")
  expect(members({}, undefined)).toContain("Budget this month<")
  expect(members({}, "Asia/Shanghai")).toContain("Budget this month (UTC+8)<")
})

it("says who shares the only limit of a member", () => {
  const pool = { layer: "group_pool", group: "eng", label: "Engineering", period: "daily", currency: "USD", spent: 1_000_000 }
  expect(members({ limits: [pool] })).toContain(">Shared by Engineering<")
  expect(members({ limits: [{ ...pool, label: undefined }] })).toContain(">Shared by Eng<")
  expect(members({ limits: [] })).toContain(">—<")
  expect(members({ limits: [pool], monthly_budget: { USD: 5 } })).not.toContain("Shared by")
})

it("says what refuses requests also while the directory is not there, or does not know the member", () => {
  const months = new Map([["a", { spent: { USD: 5 }, limit_state: "reached", limits: [{ ...limit, period: "daily", state: "reached" }] }]])
  for (const people of [null, [{ user: "other", groups: [] }]]) {
    const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(MembersCard, { people: people as never, months: months as never, groups: people && [],
      overview: { by_person: [{ user: "a", name: "A", calls: 1, cost: {}, pending_cost_rows: 0 }], budget: {} } as unknown as Overview, showAll: false, onShowAll: () => {} })))
    expect(html).toContain("Limit reached · Today")
    expect(html).not.toContain(">—<")
  }
})

it("compares only what counts with the budget, and says what does not", () => {
  const own = { ...limit, spent: 4_500_000, used_percent: 90, state: "near", not_counted: { USD: 1 } }
  const html = members({ spent: { USD: 5.5 }, monthly_budget: { USD: 5 }, limits: [own] })
  expect(html).toContain("$5.50 / $5.00")
  expect(html).toContain("$1.00 of it does not count")
  expect(html).not.toContain("text-destructive")
})

it("says that a part is in the amount above only when it is", () => {
  onTestFinished(() => setDisplayCurrency(undefined))
  setDisplayCurrency({ display: "CNY", rates: {} })
  const html = members({ spent: { USD: 2, EUR: 3 }, monthly_budget: { CNY: 100 },
    limits: [{ ...limit, currency: "CNY", limit: 100_000_000, spent: null, held: null, used_percent: null, state: "unknown", not_counted: { USD: 2, EUR: 3 } }] })
  expect(html).toContain("No confirmed amount / 100.00 CNY")
  expect(html).toContain("Another $2.00 + 3.00 EUR spent does not count toward this limit")
  expect(html).not.toContain("of it does not count")
  expect(html).not.toContain("<svg")

  // With the rate the part has the currency of the amount that holds it.
  setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
  const known = members({ spent: { USD: 2 }, monthly_budget: { CNY: 100 }, limits: [{ ...limit, currency: "CNY", limit: 100_000_000, not_counted: { USD: 1 } }] })
  expect(known).toContain("16.00 CNY / 100.00 CNY")
  expect(known).toContain("8.00 CNY of it does not count")
})

it("shows a limit as full as Members does, with the held amount", () => {
  onTestFinished(() => { vi.unstubAllGlobals() })
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const near = { ...limit, limit: 2_000_000, spent: 1_140_000, held: 840_000, used_percent: 99, state: "near", used_is_lower_bound: true } as const
  const person = { user: "a", spent: { USD: 1.14 }, monthly_budget: { USD: 2 }, limits: [near], limit_state: "near" }
  const overview = members(person)
  const list = renderToStaticMarkup(createElement(I18nProvider, null, createElement(MemberUsage, { person: person as never })))
  for (const html of [overview, list]) {
    expect(html).toContain("At least 99% Near limit")
    expect(html).toMatch(/<rect[^>]*width="99"[^>]*fill-warning/)
  }
  expect(overview).toContain("$1.14 / $2.00")
  expect(overview).toContain("Another $0.84 is held for requests in progress or without a final cost")
  expect(members({ ...person, limits: [{ ...near, held: 0 }] })).not.toContain("is held")
  vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
  expect(members(person)).toContain("另有 $0.84 是为进行中或费用未定的请求暂占的")
})

it("shows the limit that the gateway puts first, whatever the display currency is", () => {
  onTestFinished(() => { setDisplayCurrency(undefined); vi.unstubAllGlobals() })
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  setDisplayCurrency({ display: "USD", rates: { CNY: 0.14 } })
  const usd = { ...limit, limit: 100_000_000, spent: 22_600_000, used_percent: 22 }
  const cny = { ...usd, currency: "CNY", spent: 161_428_571, used_percent: 161, state: "reached" }
  const person = { user: "a", spent: { USD: 10, CNY: 90 }, monthly_budget: { USD: 100, CNY: 100 }, limits: [cny, usd], limit_state: "reached" }
  const list = renderToStaticMarkup(createElement(I18nProvider, null, createElement(MemberUsage, { person: person as never })))
  for (const html of [members(person), list]) {
    expect(html).toContain("$22.60 / $14.00")
    expect(html).toContain("161% Limit reached")
    expect(html).not.toContain("22%")
  }
})

it("says that spending is paused whichever limit does it", () => {
  onTestFinished(() => setDisplayCurrency(undefined))
  setDisplayCurrency({ display: "CNY", rates: {} })
  const paused = { ...limit, limit: 0, spent: null, held: null, used_percent: null, state: "paused" }
  const cny = { ...limit, currency: "CNY" }
  for (const limits of [[paused, cny], [cny], [{ ...paused, layer: "group_pool", group: "eng" }, cny]]) {
    const html = members({ monthly_budget: { USD: 0, CNY: 5 }, limits, limit_state: "paused" })
    expect(html).toContain("Spending paused")
    expect(html).not.toContain("5.00 CNY")
  }
})

it("never shows a limit or an amount that could not be read as fine", () => {
  const person = { spent: { USD: 95 }, monthly_budget: { USD: 100 }, limit_state: "unknown" }
  expect(members(person)).toContain("Limit could not be read")
  expect(members(person)).not.toContain("$100.00")
  const unread = members({ ...person, limits: [{ ...limit, limit: 100_000_000, spent: null, held: null, used_percent: null, state: "unknown" }] })
  expect(unread).toContain("$95.00 / $100.00")
  expect(unread).toContain("Usage unknown")
  expect(members({ ...person, limits: [limit], limit_state: "ok" })).not.toContain("Usage unknown")
})

it("says when the month started only when the gateway does", () => {
  expect(members({}, "Asia/Shanghai", "Asia/Shanghai", "2026-11-01T00:00:00Z")).toContain("so budgets count this month from 2026-11-01 08:00 UTC+8.")
  expect(members({}, "Asia/Shanghai")).not.toContain("budgets count")
  const spend = (month_start?: string) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(SpendCard, { range,
    overview: { ...range, calls: 1, errors: 0, error_rate: 0, cost: {}, pending_cost_rows: 0, active_people: 1, budget: { month_start } } as unknown as Overview })))
  expect(spend()).toContain("Monthly budgets follow the calendar month")
  expect(spend("2026-11-01T00:00:00Z")).not.toContain("calendar month")
})

it("opens the requests with an unknown cost without the tests, which it does not count", () => {
  const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(SpendCard, { range,
    overview: { ...range, calls: 2, errors: 0, error_rate: 0, cost: { USD: 1 }, pending_cost_rows: 1, active_people: 1 } as unknown as Overview })))
  expect(html).toContain('href="/traces?cost=unknown&amp;from=2026-12-01&amp;to=2026-12-24"')
})

it("gives the cost of tests a line of its own", () => {
  const card = (test_cost?: object) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(SpendCard, { range,
    overview: { ...range, calls: 1, errors: 0, error_rate: 0, cost: { USD: 1.23 }, pending_cost_rows: 0, active_people: 1, test_cost } as unknown as Overview })))
  expect(card({ USD: 0.2 })).toMatch(/\$1\.23<.*Administrators&#x27; tests cost \$0\.20, not included/)
  for (const none of [undefined, {}, { USD: 0 }]) expect(card(none)).not.toContain("tests cost")
})

const english = () => {
  onTestFinished(() => { vi.unstubAllGlobals() })
  vi.stubGlobal("localStorage", { getItem: () => "en" })
}
// The words with their colors, in the last column and below the name on a phone.
const cell = (html: string) => html.split("<td").at(-1) ?? ""
const colors = (html: string) => [...new Set(html.match(/(?:text|fill)-(?:destructive|warning)/g))].sort()

it("keeps a shared limit warning separate from the spend for the selected dates", () => {
  const pool = { ...limit, layer: "group_pool", label: "Data", period: "monthly", state: "near", used_percent: 90 }
  const row = { user: "a", name: "A", calls: 18, cost: { USD: 0.57 }, pending_cost_rows: 0 }
  const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(MembersCard, {
    overview: { by_person: [row], budget: {} } as unknown as Overview, people: null, groups: null,
    months: new Map([["a", { limits: [pool], limit_state: "near" }]]) as never, showAll: true, onShowAll: vi.fn(),
  })))
  const [, name, , spend] = html.split("<td")
  expect(name).toContain("Near limit · This month · Shared by Data")
  expect(spend).toContain("$0.57")
  expect(spend).not.toContain("<svg")
})

it("says what refuses requests now, for how long and who shares it, as Members does", () => {
  english()
  const month = { ...limit, limit: 50_000_000, spent: 5_000_000, used_percent: 10 }
  const reached = { ...limit, state: "reached", used_percent: 100, spent: 5_000_000 }
  const day = { ...reached, period: "daily" }, week = { ...reached, period: "weekly" }
  const pool = { ...day, layer: "group_pool", group: "eng", label: "Engineering" }
  const near = { ...month, spent: 45_000_000, used_percent: 90, state: "near" }
  for (const [limits, words, amount] of [
    [[day, month], ["Limit reached · Today"], "$5.00 / $50.00 · 10%"],
    [[week], ["Limit reached · This week"], ""],
    [[pool, month], ["Limit reached · Today · Shared by Engineering"], "$5.00 / $50.00"],
    [[pool], ["Limit reached · Today · Shared by Engineering"], ""],
    [[day, near], ["Limit reached · Today"], "$5.00 / $50.00 · 90%"],
    // The day is over sooner than the week and the month, so it is not said alone.
    [[day, { ...reached, used_percent: 100 }, week], ["100% Limit reached · This month", "Limit reached · Today", "Limit reached · This week"], "$5.00 / $5.00"],
    [[day, { ...day, currency: "CNY" }], ["Limit reached · Today"], ""],
  ] as const) {
    const person = { user: "a", spent: { USD: 5 }, limits, limit_state: "reached" }
    const html = members(person), last = cell(html)
    for (const word of words) expect(last).toContain(`>${word}<`)
    expect(last.match(/Limit reached/g)).toHaveLength(words.length)
    expect(last).toContain(amount)
    expect(last).not.toContain("—")
    // One verdict, one color: a monthly limit that is near does not warn beside a refusal.
    expect(new Set(colors(last).map((c) => c.split("-")[1]))).toEqual(new Set(["destructive"]))
    expect(last).not.toContain("Near limit")
    // A phone has no budget column and says it below the name.
    expect(html.split("<td")[1]).toMatch(/sm:hidden[^>]*text-destructive[^>]*>Limit reached · /)
    const list = renderToStaticMarkup(createElement(I18nProvider, null, createElement(MemberUsage, { person: person as never })))
    expect(list).toContain("Limit reached")
    expect(list).toContain("text-destructive")
  }
})

it("names another limit that is nearly reached or could not be added up", () => {
  english()
  const month = { ...limit, limit: 50_000_000, spent: 5_000_000, used_percent: 10 }
  const near = cell(members({ limits: [{ ...limit, period: "weekly", used_percent: 90, state: "near" }, month], limit_state: "near" }))
  expect(near).toContain(">Near limit · This week<")
  expect(colors(near)).toEqual(["text-warning"])
  const unread = { ...limit, period: "daily", spent: null, held: null, used_percent: null, state: "unknown" }
  for (const limits of [[unread, month], [unread]]) {
    const html = cell(members({ limits, limit_state: "unknown" }))
    expect(html).toContain(">Usage unknown · Today<")
    expect(colors(html)).toEqual(["text-warning"])
  }
  // A limit that is fine needs no words.
  const fine = members({ limits: [{ ...limit, period: "daily" }, month], limit_state: "ok" })
  expect(fine).toContain(" / $50.00")
  expect(colors(fine)).toEqual([])
  expect(cell(members({ limits: [{ ...limit, period: "daily" }], limit_state: "ok" }))).toContain(">—<")
})

const limit = { layer: "person", period: "monthly", currency: "USD", limit: 5_000_000, spent: 1_000_000, held: 0, used_percent: 20, state: "ok", unpriced_requests: 0 }
const range = { from: "2026-12-01", to: "2026-12-24" }
const lab: ProviderHealth = { connection: "lab<1>", name: "Lab", state: "degraded", models: 2, failing: 0, requests: 40, failures: 12, failure_rate: 0.3,
  top_cause: "rate_limited", p50_latency_ms: null, p95_latency_ms: null }
const fine: ProviderHealth = { ...lab, connection: "fine", name: "Fine", state: "working", failures: 0, failure_rate: 0, top_cause: undefined }
const verdict: HealthVerdict = { state: "degraded", from: "2026-12-23T08:00:00Z", to: "2026-12-24T08:00:00Z",
  provider_requests: 60, provider_failures: 12, failure_rate: 0.2, providers: [lab, fine] }
const healthy: HealthVerdict = { ...verdict, state: "healthy", provider_failures: 0, failure_rate: 0, providers: [fine] }

const text = (html: string) => html.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ")
const line = (health_verdict?: HealthVerdict, failure_level = "healthy") => renderToStaticMarkup(createElement(I18nProvider, null,
  createElement(StatusLine, { overview: { ...range, failure_level, error_rate: 0.3 } as Overview, flows: { alerts: [], health_verdict } as unknown as FlowStats })))

it("names the provider that needs a look and is green only while the gateway calls all healthy", () => {
  expect(line(healthy)).toContain("bg-success")
  expect(text(line(healthy))).toContain("All providers healthy")

  const worst = line(verdict)
  expect(text(worst)).toContain("Lab Failing often 12 of 40 requests failed in the last 24 hours (30%) Top cause: ")
  expect(worst).toContain('href="/vendors/lab%3C1%3E"')
  expect(worst).toContain('href="/traces?status=provider_failure&amp;type=model&amp;account=lab%3C1%3E&amp;from=2026-12-23T08%3A00%3A00Z&amp;to=2026-12-24T08%3A00%3A00Z"')

  // An older gateway, or one that could not read its records, gives no verdict.
  for (const html of [worst, line(undefined), line({ ...healthy, state: "unknown" }), line({ ...verdict, state: "failing", providers: [{ ...lab, state: "failing" }] }),
    line({ ...verdict, state: "warning", providers: [{ ...lab, state: "warning" }] }), line({ ...healthy, state: "insufficient_samples", provider_requests: 3 })]) {
    expect(html).not.toContain("bg-success")
    expect(html).not.toContain("healthy")
  }
})

it("says that a period had failures instead of a green line above them", () => {
  const html = line(healthy, "degraded")
  expect(html).not.toContain("bg-success")
  expect(text(html)).toContain("Providers work now · 30% of the requests in this period failed")
  expect(html).toContain('href="/traces?status=failure&amp;from=2026-12-01&amp;to=2026-12-24&amp;origin=all"')
  expect(line(healthy, "insufficient_samples")).toContain("bg-success")
})

it("colors the failure rate as the gateway rates it", () => {
  const rate = (failure_level: string) => {
    const overview = { ...range, failure_level, calls: 100, errors: 3, error_rate: 0.03, cost: {}, pending_cost_rows: 0, active_people: 1 } as unknown as Overview
    const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(SpendCard, { overview, range })))
    return html.match(/class="([^"]*)">3%</)?.[1]
  }
  expect(rate("degraded")).toContain("text-destructive")
  expect(rate("warning")).toContain("text-warning")
  for (const level of ["healthy", "insufficient_samples"]) expect(rate(level)).not.toMatch(/destructive|warning/)
})

it("keeps a zero-cost caller outside the first fifty reachable with the overview dates", () => {
  const rows = Array.from({ length: 51 }, (_, i) => ({
    user: "member-" + i, name: "Member " + i, calls: 1, cost: { USD: 50 - i }, pending_cost_rows: 0,
  }))
  const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(MembersCard, {
    overview: { ...range, by_person: rows, budget: {} } as unknown as Overview,
    people: null, months: new Map(), groups: [], showAll: true, onShowAll: vi.fn(),
  })))
  expect(html).toContain("user=member-50&amp;from=2026-12-01&amp;to=2026-12-24")
})
