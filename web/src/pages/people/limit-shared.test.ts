import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it } from "vitest"

import { I18nProvider, translate } from "@/i18n"
import { TimeZoneProvider } from "@/lib/time-zone"
import { setDisplayCurrency } from "@/lib/currency"
import type { MemberLimit, Person, Quota } from "./data"
import { blockedReason, everyoneSummaryText, LimitClockAndCurrency } from "./limit-shared"

const en = (key: Parameters<typeof translate>[1], ...args: (string | number)[]) => translate("en", key, ...args)
const zh = (key: Parameters<typeof translate>[1], ...args: (string | number)[]) => translate("zh-CN", key, ...args)
const groupName = (id: string) => id === "eng" ? "Engineering" : id

const basePerson = (overrides: Partial<Person> = {}): Person => ({
  user: "alice",
  name: "Alice",
  source: "local_account",
  groups: ["eng"],
  calls: 1,
  spent: { USD: 10 },
  pending_cost_rows: 0,
  ...overrides,
})

const limitRow = (overrides: Partial<MemberLimit>): MemberLimit => ({
  layer: "person",
  period: "monthly",
  currency: "USD",
  limit: 100_000_000,
  spent: 100_000_000,
  held: 0,
  remaining: 0,
  used_percent: 100,
  state: "reached",
  unpriced_requests: 0,
  ...overrides,
})

describe("blockedReason", () => {
  it("names personal pause, group pause, shared limit exhaustion, and personal/group/everyone caps", () => {
    expect(blockedReason(en, basePerson({ limit_state: "paused", limits: [limitRow({ layer: "person", state: "paused", limit: 0 })] }), groupName))
      .toBe("Personal spending paused")
    expect(blockedReason(en, basePerson({ limit_state: "paused", limits: [limitRow({ layer: "group", group: "eng", state: "paused", limit: 0 })] }), groupName))
      .toBe("Paused by group · Engineering")
    expect(blockedReason(en, basePerson({ limit_state: "reached", limits: [limitRow({ layer: "group_pool", group: "eng", state: "reached" })] }), groupName))
      .toBe("Shared group limit exhausted · Engineering")
    expect(blockedReason(en, basePerson({ limit_state: "reached", limits: [limitRow({ layer: "person", state: "reached" })] }), groupName))
      .toBe("Personal limit reached")
    expect(blockedReason(en, basePerson({ limit_state: "reached", limits: [limitRow({ layer: "group", group: "eng", state: "reached" })] }), groupName))
      .toBe("Group limit per member reached · Engineering")
    expect(blockedReason(en, basePerson({ limit_state: "reached", limits: [limitRow({ layer: "everyone", state: "reached" })] }), groupName))
      .toBe("Default limit for everyone reached")
  })

  it("renders Chinese copy for blocked reasons and returns empty for non-blocked members", () => {
    expect(blockedReason(zh, basePerson({ limit_state: "paused", limits: [limitRow({ layer: "group", group: "eng", state: "paused", limit: 0 })] }), groupName))
      .toBe("分组已暂停消费 · Engineering")
    expect(blockedReason(en, basePerson({ limit_state: "ok", limits: [limitRow({ state: "ok", used_percent: 10 })] }), groupName))
      .toBe("")
    expect(blockedReason(en, basePerson({ limit_state: "unknown", limits: [] }), groupName))
      .toBe("")
  })

  it("picks the blocking row even if another non-blocking row appears first", () => {
    const person = basePerson({
      limit_state: "reached",
      limits: [
        limitRow({ layer: "person", state: "near", used_percent: 90 }),
        limitRow({ layer: "group_pool", group: "eng", state: "reached" }),
      ],
    })
    expect(blockedReason(en, person, groupName)).toBe("Shared group limit exhausted · Engineering")
  })
})

describe("amounts held for requests", () => {
  afterEach(() => setDisplayCurrency(undefined))
  const reason = (change: Partial<MemberLimit>) => {
    setDisplayCurrency({ display: "USD", rates: {} })
    return blockedReason(en, basePerson({ limit_state: "reached", limits: [limitRow(change)] }), groupName)
  }

  it("are named when the limit would have room without them", () => {
    expect(reason({ spent: 60_000_000, held: 40_000_000 })).toBe("Personal limit reached · $40.00 of it is held for requests without a final cost")
  })
  it("are left out when what was spent reaches the limit, or is not known", () => {
    expect(reason({ spent: 100_000_000, held: 5_000_000 })).toBe("Personal limit reached")
    expect(reason({ spent: null, held: 5_000_000 })).toBe("Personal limit reached")
  })
})

describe("everyoneSummaryText", () => {
  afterEach(() => setDisplayCurrency(undefined))

  it("formats active periods in order and returns empty when none are set", () => {
    setDisplayCurrency({ display: "USD", rates: {} })
    const quota: Quota = {
      revision: 1,
      limits: [
        { period: "daily", currency: "USD", amount: 10_000_000 },
        { period: "monthly", currency: "USD", amount: 500_000_000 },
      ],
    }
    expect(everyoneSummaryText(en, quota)).toBe("Monthly $500.00 · Daily $10.00")
    expect(everyoneSummaryText(en, { revision: 1, limits: [] })).toBe("")
    expect(everyoneSummaryText(en, undefined)).toBe("")
    // An amount of zero refuses everyone. It is not "none set".
    expect(everyoneSummaryText(en, { revision: 1, limits: [{ period: "monthly", currency: "USD", amount: 0 }] })).toBe("Monthly $0.00")
    expect(everyoneSummaryText(en, { revision: 1, limits: [{ period: "monthly", currency: "", amount: 0, unlimited: true }] })).toBe("")
  })
})

describe("LimitClockAndCurrency", () => {
  const render = (props: Parameters<typeof LimitClockAndCurrency>[0]) =>
    renderToStaticMarkup(h(I18nProvider, null, h(TimeZoneProvider, { local: "Asia/Tokyo", children: h(LimitClockAndCurrency, props) })))

  it("shows stored original currency and conversion note only when different from input currency", () => {
    const same = render({ inputCurrency: "USD", storedCurrencies: ["USD"], limitsZone: "UTC" })
    expect(same).toContain("Amounts entered in USD")
    expect(same).toContain("Resets in UTC")
    expect(same).not.toContain("Stored in")
    expect(same).not.toContain("Converted at the configured exchange rate")

    const diff = render({ inputCurrency: "CNY", storedCurrencies: ["USD", "EUR"], limitsZone: "Asia/Shanghai", resets: [{ period: "monthly", at: "2026-12-31T16:00:00Z" }] })
    expect(diff).toContain("Amounts entered in CNY")
    expect(diff).toContain("Stored in USD · EUR")
    expect(diff).toContain("Converted at the configured exchange rate")
    expect(diff).toContain("Resets in UTC+8")
    expect(diff).toContain("Resets on Jan 1, 01:00 UTC+9")
  })

  it("does not throw when given an offset string instead of an IANA zone name", () => {
    const html = render({ inputCurrency: "USD", storedCurrencies: [], limitsZone: "UTC+8", resets: [{ period: "monthly", at: "2026-12-31T16:00:00Z" }] })
    expect(html).toContain("Resets in UTC+8")
    expect(html).toContain("Resets on Jan 1, 01:00 UTC+9")
  })
})
