import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { I18nProvider, type Locale } from "@/i18n"
import { zhCN } from "@/i18n/zh-CN"
import { LOCALES } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import { directory, membersCSV, validPeople, type MemberLimit, type Person } from "./data"
import { LastRefusal, MemberUsage, spentText, TestCost } from "./meter"

const limit: MemberLimit = {
  layer: "person", period: "monthly", currency: "CNY", limit: 500_000_000, spent: 120_000_000, held: 8_810_000,
  used_percent: 25, state: "ok", unpriced_requests: 0,
}
const person: Person = {
  user: "erin", name: "Erin", source: "sign-in", groups: ["staff"], calls: 3, spent: { CNY: 31.2 }, pending_cost_rows: 0,
  limits: [limit], limit_state: "ok", unpriced_requests: 0,
}
const withLimit = (change: Partial<MemberLimit>): Person => {
  const l = { ...limit, ...change }
  return { ...person, limits: [l], limit_state: l.state }
}
function render(view: React.FC<{ person: Person }>, p: Person, locale: Locale = "zh-CN") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const html = renderToStaticMarkup(h(I18nProvider, null, h(view, { person: p })))
  return { html, text: html.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|"), label: /aria-label="([^"]+)"/.exec(html)?.[1] }
}

const translate = ((key: keyof typeof zhCN, ...args: (string | number)[]) =>
  args.reduce<string>((text, arg, i) => text.replace(`{${i}}`, String(arg)), zhCN[key])) as Parameters<typeof spentText>[0]

describe("member usage", () => {
  beforeEach(() => { LOCALES["zh-CN"] = zhCN; setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } }) })
  afterEach(() => { vi.unstubAllGlobals(); setDisplayCurrency(undefined) })

  it("identifies the estimated part of personal spending even with another request unpriced", () => {
    const mixed = { ...person, estimated_requests: 1, unpriced_requests: 1 }
    expect(spentText(translate, mixed)).toBe("31.20 CNY，不完整 · 含 1 笔估算费用")
    expect(validPeople({ people: [{ ...mixed, estimated_requests: -1 }] })).toBe(false)
  })

  it("shows used and limit with held money, the percentage and the source", () => {
    const { text, label } = render(MemberUsage, person)
    expect(text).toBe("|128.81 / 500.00 CNY|25%|本月 · 个人上限|其中 8.81 CNY 是为进行中或费用未定的请求暂占的|")
    expect(label).toBe("128.81 / 500.00 CNY · 25% · 本月 · 个人上限")
    expect(render(MemberUsage, person, "en").text).toBe("|128.81 / 500.00 CNY|25%|This month · Personal limit|Includes 8.81 CNY held for requests in progress or without a final cost|")
    expect(render(MemberUsage, person, "en").label).toBe("128.81 / 500.00 CNY · 25% · This month · Personal limit")
    expect(render(MemberUsage, withLimit({ layer: "group", group: "Staff" })).text).toContain("每人上限 · Staff")
    expect(render(MemberUsage, withLimit({ layer: "everyone" })).text).toContain("全员默认上限")
    expect(render(MemberUsage, withLimit({ currency: "USD", limit: 10_000_000, spent: 1_000_000, held: 0, used_percent: 10 })).text).toContain("8.00 / 80.00 CNY")
  })

  it("names the period of a daily or weekly limit and never calls it unlimited", () => {
    const { text } = render(MemberUsage, withLimit({ period: "daily" }))
    expect(text).toContain("今日 · 个人上限")
    expect(text).not.toContain("没有上限")
    expect(render(MemberUsage, withLimit({ period: "weekly" }), "en").text).toContain("This week · Personal limit")
  })

  it("states that a shared amount belongs to the whole group", () => {
    const shared = withLimit({ layer: "group_pool", group: "Research" })
    // In a list every member of the group would repeat its amounts. The row names the group and leads to who used it.
    const row = render(MemberUsage, shared, "en")
    expect(row.text).toBe("|Shared limit of Research|25%|This month|")
    expect(render(MemberUsage, withLimit({ layer: "group_pool", group: "Research", remaining: 70_000 }), "en").text).toMatch(/\|This month · 0\.07 CNY left\|$/)
    expect(row.html).toContain('href="/people?groups&amp;budget=Research&amp;mode=pool"')
    expect(render(MemberUsage, withLimit({ layer: "group_pool", group: "Research", state: "near", used_percent: 99 })).text).toBe("|Research 的共用额度|99% 接近上限|本月|")
    expect(render(MemberUsage, withLimit({ layer: "group_pool", group: "Research", state: "unknown", spent: null, held: null, used_percent: null }), "en").text).toContain("|Usage unknown|")
    const Large = ({ person }: { person: Person }) => h(MemberUsage, { person, large: true })
    expect(render(Large, shared).text).toBe("|全组成员和服务账号合计 128.81\u00a0/\u00a0500.00 CNY|25%|本月 · 组共用额度 · Research|其中 8.81 CNY 是为进行中或费用未定的请求暂占的|")
    expect(render(Large, shared, "en").text).toBe("|All members and service accounts together 128.81\u00a0/\u00a0500.00 CNY|25%|This month · Shared group limit · Research|Includes 8.81 CNY held for requests in progress or without a final cost|")
  })

  it("says near and reached in words as well as color", () => {
    expect(render(MemberUsage, withLimit({ state: "near", used_percent: 83 })).text).toContain("83% 接近上限")
    expect(render(MemberUsage, withLimit({ state: "reached", used_percent: 100 })).text).toContain("100% 已达上限")
    expect(render(MemberUsage, withLimit({ state: "near", used_percent: 83 }), "en").label).toContain("Near limit")
  })

  it("tells no limit, a paused member and a failed read apart", () => {
    const none: Person = { ...person, limits: [], limit_state: "none" }
    expect(render(MemberUsage, none)).toMatchObject({ text: "|没有上限|", label: undefined })
    expect(render(MemberUsage, { ...none, limit_state: "exempt" }).text).toContain("没有上限，为该成员单独设置")
    expect(render(MemberUsage, { ...none, limit_state: "unknown" }).text).toBe("|上限读取失败|")
    expect(render(MemberUsage, { ...none, limit_state: undefined }).text).not.toContain("没有上限")
    expect(render(MemberUsage, withLimit({ state: "paused", limit: 0, used_percent: null })).text).toBe("|已暂停消费|本月 · 个人上限|")
    const unread = render(MemberUsage, withLimit({ state: "unknown", spent: null, held: null, used_percent: null }))
    expect(unread).toMatchObject({ text: "|上限 500.00 CNY|用量未知|本月 · 个人上限|", label: undefined })
  })

  it("distinguishes small spending and holds from an unused limit", () => {
    const base = { spent: 0, held: 0, used_percent: 0 }
    expect(render(MemberUsage, withLimit(base)).text).toContain("|0%|")
    for (const change of [{ spent: 1 }, { held: 4_000 }, { spent: 4_999_999 }]) {
      const small = withLimit({ ...base, ...change })
      expect(render(MemberUsage, small).text).toContain("|&lt; 1%|")
      expect(render(MemberUsage, small, "en").label).toContain(" · &lt; 1% · ")
    }
    expect(render(MemberUsage, withLimit({ ...base, spent: 5_000_000, used_percent: 1 })).text).toContain("|1%|")
  })

  it("does not put an upper bound on a partially counted share", () => {
    const partial = { used_is_lower_bound: true, unpriced_requests: 1, spent: 4_000, held: 0, used_percent: 0 }
    const { text, label } = render(MemberUsage, withLimit(partial))
    expect(text).toContain("|&gt; 0%|")
    expect(label).toContain(" · &gt; 0% · ")
    expect(render(MemberUsage, withLimit({ ...partial, spent: 0 })).text).toContain("|至少 0%|")
    expect(render(MemberUsage, withLimit({ ...partial, layer: "group_pool", group: "Research" }), "en").text).toContain("|&gt; 0%|")
  })

  it("never presents a total with unknown costs as exact", () => {
    const { text, label } = render(MemberUsage, withLimit({ unpriced_requests: 2, used_is_lower_bound: true }))
    expect(text).toBe("|128.81 / 500.00 CNY，不完整|至少 25%|本月 · 个人上限|其中 8.81 CNY 是为进行中或费用未定的请求暂占的|另有 2 笔已结束的请求费用未知|")
    expect(label).toContain("至少 25%")
    expect(spentText(translate, { ...person, unpriced_requests: 1 })).toBe("31.20 CNY，不完整")
  })

  it("takes money that a finished request still holds as covered", () => {
    const { text, label } = render(MemberUsage, withLimit({ unpriced_requests: 1, used_is_lower_bound: false }))
    expect(text).toBe("|128.81 / 500.00 CNY|25%|本月 · 个人上限|其中 8.81 CNY 是为进行中或费用未定的请求暂占的|另有 1 笔已结束的请求费用未知|")
    expect(label).not.toContain("至少")
  })

  it("says at the top of the page what is left and what is held", () => {
    const large = (change: Partial<MemberLimit>, locale: Locale = "zh-CN") => {
      vi.stubGlobal("localStorage", { getItem: () => locale })
      return renderToStaticMarkup(h(I18nProvider, null, h(MemberUsage, { person: withLimit(change), large: true }))).replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")
    }
    expect(large({ remaining: 371_190_000 })).toBe("|128.81 / 500.00 CNY|25% · 还剩 371.19 CNY|本月 · 个人上限|其中 8.81 CNY 是为进行中或费用未定的请求暂占的|")
    expect(large({ state: "near", used_percent: 86, remaining: 7_000_000, held: 0, unpriced_requests: 272 }, "en")).toContain("272 finished requests have an unknown cost and are not included in spent")
    expect(large({ remaining: undefined })).not.toContain("还剩")
  })

  it("says how much of what was spent the limit leaves out", () => {
    expect(render(MemberUsage, withLimit({ held: 0, not_counted: { USD: 0.5, EUR: 2 } })).text)
      .toBe("|128.81 / 500.00 CNY|25%|本月 · 个人上限|另有已花费的 4.00 CNY + 2.00 EUR 不计入此上限|".replace("128.81", "120.00"))
    expect(render(MemberUsage, withLimit({ held: 0, not_counted: { USD: 0.5 } }), "en").text).toContain("|Another 4.00 CNY spent does not count toward this limit|")
    for (const not_counted of [undefined, {}, { USD: 0 }] as Record<string, number>[]) expect(render(MemberUsage, withLimit({ not_counted })).text).not.toContain("不计入")
  })

  it("shows administrator tests beside what was spent, only when they cost something", () => {
    expect(render(TestCost, { ...person, test_cost: { CNY: 2 } }, "en").text)
      .toBe("|Administrator tests cost 2.00 CNY, not counted as spending or toward the limit|")
    expect(render(TestCost, { ...person, test_cost: { CNY: 2 } }).text)
      .toBe("|管理员测试花费 2.00 CNY，不计入已花费和上限|")
    expect(render(TestCost, { ...person, test_cost: {} }).text).toBe("")
    expect(spentText(translate, { ...person, test_cost: { CNY: 2 } })).toBe("31.20 CNY")
  })

  it("opens exactly the requests that are counted, where the list can select them", () => {
    const period = { starts_at: "2026-11-30T16:00:00Z", resets_at: "2026-12-31T16:00:00Z", unpriced_requests: 2 }
    const href = (change: Partial<MemberLimit>) => /href="([^"]+)"/.exec(render(MemberUsage, withLimit({ ...period, ...change })).html)?.[1].replaceAll("&amp;", "&")
    const [path, query] = href({})!.split("?")
    expect(path).toBe("/traces")
    expect(Object.fromEntries(new URLSearchParams(query))).toEqual({ user: "erin", cost: "uncounted", from: period.starts_at, to: period.resets_at })
    expect(href({ layer: "group", group: "staff" })).toBe(href({}))
    // The list cannot select a whole group, and without its period a limit has no list.
    const shared = render(MemberUsage, withLimit({ ...period, layer: "group_pool", group: "Research" }))
    expect(shared.text).toContain("另有 2 笔已结束的请求费用未知")
    expect(shared.html.match(/href="[^"]*"/g)).toEqual(['href="/people?groups&amp;budget=Research&amp;mode=pool"'])
    expect(href({ starts_at: undefined })).toBeUndefined()
    expect(href({ unpriced_requests: 0 })).toBeUndefined()
  })

  it("names a last request that a limit refused and leads to its record", () => {
    const Refused = ({ person }: { person: Person }) => h(LastRefusal, { refusal: person.last_refusal })
    const refused = render(Refused, { ...person, last_refusal: { request_id: "a/1", cause: "limit" } }, "en")
    expect(refused.text).toBe("|Last request refused · Limit reached|")
    expect(refused.html).toContain('href="/traces?id=a%2F1"')
    expect(render(Refused, { ...person, last_refusal: { request_id: "a", cause: "spending_paused" } }).text).toBe("|上次请求被拒 · 消费已暂停|")
    expect(render(Refused, { ...person, last_refusal: { request_id: "a", cause: "limit" } }).text).toBe("|上次请求被拒 · 额度用完|")
    expect(render(Refused, { ...person, last_refusal: { request_id: "a", cause: "key_limit" } }, "en").text).toBe("|Last request refused · Personal key limit|")
    const uncertain = { ...person, last_refusal: { request_id: "a/1", cause: "unknown" as const } }
    expect(validPeople({ people: [uncertain] })).toBe(true)
    expect(render(Refused, uncertain, "en").text).toBe("|Last request · unclear if a limit refused it|")
    const unknown = render(Refused, uncertain)
    expect(unknown.text).toBe("|无法确认上次请求是否因额度被拒|")
    expect(unknown.html).toContain('href="/traces?id=a%2F1"')
    expect(unknown.html).not.toContain("text-destructive")
    expect(render(Refused, person).text).toBe("")
    expect(validPeople({ people: [{ ...person, last_refusal: { request_id: "a", cause: "other" as "limit" } }] })).toBe(false)
  })

  it("spells a group as the page does, by its ID", () => {
    vi.stubGlobal("localStorage", { getItem: () => "en" })
    const groupName = (id: string) => ({ staff: "Staff" })[id] ?? "?"
    for (const layer of ["group", "group_pool"]) {
      const html = renderToStaticMarkup(h(I18nProvider, null, h(MemberUsage, { person: withLimit({ layer, group: "staff", label: "R&D-team" }), groupName })))
      expect(html).toMatch(/(Limit per member ·|Shared limit of) Staff/)
      expect(html).not.toContain("team")
    }
  })
})

it("lists members who need attention first", () => {
  const p = (user: string, state: Person["limit_state"], percent: number, spent = 0, disabled?: string): Person =>
    ({ ...person, user, limit_state: state, limits: [{ ...limit, used_percent: percent }], spent: { USD: spent }, disabled })
  const people = [p("low", "ok", 5, 1), p("high", "ok", 60, 9), p("none", "none", 0), p("near80", "near", 80, 90), p("gone", "reached", 100, 0, "2026-12-01"),
    p("near95", "near", 95, 2), p("reached", "reached", 100), p("paused", "paused", 0)]
  expect(directory(people, "", "").map((x) => x.user)).toEqual(["reached", "paused", "near95", "near80", "none", "high", "low", "gone"])
})

it("exports exact timestamps and rejects an unknown verdict", () => {
  expect(membersCSV([{ ...person, last_seen: "2026-12-22T06:20:15.123Z" }], "Admins")).toContain('"2026-12-22T06:20:15.123Z"')
  expect(validPeople({ people: [person], everyone_limit_set: true })).toBe(true)
  expect(validPeople({ people: [person], month_start: "2026-11-01T00:00:00Z" })).toBe(true)
  expect(validPeople({ people: [person], month_start: "soon" })).toBe(false)
  expect(validPeople({ people: [{ ...person, limit_state: "fine" as "ok" }] })).toBe(false)
  expect(validPeople({ people: [{ ...person, test_cost: { USD: -1 } }] })).toBe(false)
  expect(validPeople({ people: [{ ...person, limits: [{ ...limit, not_counted: { USD: "1" as unknown as number } }] }] })).toBe(false)
  expect(validPeople({ people: [{ ...person, limits: [{ ...limit, spent: -1 }] }] })).toBe(false)
  expect(validPeople({ people: [{ ...person, limits: [{ ...limit, starts_at: 5 as unknown as string }] }] })).toBe(false)
  expect(validPeople({ people: [{ ...person, limits: [{ ...limit, used_is_lower_bound: 1 as unknown as boolean }] }] })).toBe(false)
})
