import { afterEach, beforeEach, describe, expect, it } from "vitest"

import { setDisplayCurrency } from "@/lib/currency"
import { listPath, memberIn, readView } from "./address"
import { choiceOf, fieldText, keptLimits, limitsFor, policyPath, validPolicy, type MemberPolicy, type StoredLimit } from "./policy"

const limit = (period: StoredLimit["period"], currency: string, amount: number): StoredLimit => ({ period, currency, amount })
const free = (period: StoredLimit["period"]): StoredLimit => ({ period, currency: "", amount: 0, unlimited: true })
const allFree = [free("monthly"), free("weekly"), free("daily")]

describe("the limits a choice stands for", () => {
  beforeEach(() => setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } }))
  afterEach(() => setDisplayCurrency(undefined))

  it("reads the default, amounts and no limit from what is saved", () => {
    expect(choiceOf([])).toBe("default")
    expect(choiceOf(allFree)).toBe("none")
    expect(choiceOf([free("monthly")])).toBe("amount")
    expect(choiceOf([limit("daily", "USD", 1)])).toBe("amount")
  })

  it("writes each choice", () => {
    const own = [limit("monthly", "CNY", 5_000_000)]
    expect(limitsFor("default", own, { monthly: "9" })).toEqual({ limits: [] })
    expect(limitsFor("none", own, {})).toEqual({ limits: allFree })
    expect(limitsFor("amount", [], { monthly: "500" })).toEqual({ limits: [limit("monthly", "CNY", 500_000_000)] })
    // One period without a limit can go back to the default alone, or get an amount.
    const mixed = [free("monthly"), limit("weekly", "CNY", 25_000_000)]
    expect(limitsFor("amount", mixed, {})).toEqual({ limits: mixed })
    expect(limitsFor("amount", mixed, { monthly: "" })).toEqual({ limits: [limit("weekly", "CNY", 25_000_000)] })
    expect(limitsFor("amount", mixed, { monthly: "9" })).toEqual({ limits: [limit("weekly", "CNY", 25_000_000), limit("monthly", "CNY", 9_000_000)] })
    // Coming from no limit at all, a period without an amount goes back to the default.
    expect(limitsFor("amount", allFree, { monthly: "7" })).toEqual({ limits: [limit("monthly", "CNY", 7_000_000)] })
  })

  it("keeps every saved entry that was not edited, in its own currency", () => {
    // 50 USD show as 400 CNY; EUR has no rate; the week is free.
    const saved = [limit("monthly", "USD", 50_000_000), limit("monthly", "EUR", 9_000_000), free("weekly"), limit("daily", "CNY", 3_000_000)]
    expect(fieldText(saved, "monthly")).toBe("400")
    expect(keptLimits(saved)).toEqual([saved[1]])
    expect(limitsFor("amount", saved, { daily: "4" })).toEqual({ limits: [...saved.slice(0, 3), limit("daily", "CNY", 4_000_000)] })
    expect(limitsFor("amount", saved, { monthly: "400" })).toEqual({ limits: saved })
    expect(limitsFor("amount", saved, { monthly: "480" })).toEqual({ limits: [...saved.slice(2), limit("monthly", "CNY", 480_000_000)] })
    expect(limitsFor("amount", saved, { monthly: "" })).toEqual({ limits: saved.slice(1) })
    // An amount ends the free week; an untouched one stays free.
    expect(limitsFor("amount", saved, { weekly: "8" })).toEqual({ limits: [saved[0], saved[1], saved[3], limit("weekly", "CNY", 8_000_000)] })
    // Two currencies in one period: the field stands for one, the other is named and kept.
    const both = [limit("monthly", "USD", 1_000_000), limit("monthly", "CNY", 2_000_000)]
    expect(fieldText(both, "monthly")).toBe("2")
    expect(keptLimits(both)).toEqual([both[0]])
    expect(limitsFor("amount", both, { monthly: "3" })).toEqual({ limits: [both[0], limit("monthly", "CNY", 3_000_000)] })
  })

  it("replaces an entry without a rate in the period that gets an amount, and in no other", () => {
    const saved = [limit("monthly", "EUR", 9_000_000), limit("weekly", "GBP", 3_000_000)]
    expect(limitsFor("amount", saved, { monthly: "5" })).toEqual({ limits: [saved[1], limit("monthly", "CNY", 5_000_000)] })
    expect(limitsFor("amount", saved, {})).toEqual({ limits: saved })
  })

  it("refuses an amount of zero, text and nothing at all", () => {
    for (const text of ["0", "0.0", "abc", "-1", "1.1234567", "1e3"]) expect(limitsFor("amount", [], { monthly: text }), text).toEqual({ problem: "invalid", period: "monthly" })
    expect(limitsFor("amount", [], {})).toEqual({ problem: "empty" })
    expect(limitsFor("amount", [limit("monthly", "CNY", 1)], { monthly: " " })).toEqual({ problem: "empty" })
  })
})

describe("the answer of the gateway", () => {
  const level = { status: "none" as const, limits: [] }
  const policy: MemberPolicy = {
    revision: 1, timezone: "UTC", paused: false, limits: [], groups: [{ id: "eng", name: "eng" }], groups_unknown: false, shared: [], next_request_refused: false, missing_exchange_rates: [],
    periods: (["monthly", "weekly", "daily"] as const).map((period) => ({ period, personal: level, group: level, everyone: level, source: "none", in_effect: [] })),
  }
  it("is refused when a verdict is missing or unknown to the page", () => {
    expect(validPolicy(policy)).toBe(true)
    expect(validPolicy({ ...policy, limits: null, paused: true, shared: null, next_request_refused: null })).toBe(true)
    expect(validPolicy({ ...policy, periods: policy.periods.slice(1) })).toBe(false)
    expect(validPolicy({ ...policy, periods: policy.periods.map((p) => ({ ...p, source: "key" as "none" })) })).toBe(false)
    expect(validPolicy({ ...policy, next_request_refused: undefined as unknown as null })).toBe(false)
    expect(validPolicy({ ...policy, shared: undefined as unknown as null })).toBe(false)
  })
  it("is asked for with the proposal, which an empty list is too", () => {
    expect(policyPath("a/b")).toBe("/admin/api/limits/members/a%2Fb/policy")
    expect(policyPath("a", [])).toBe("/admin/api/limits/members/a/policy?limits=%5B%5D")
  })
})

describe("addresses", () => {
  it("hold the filters of the list and nothing that is at its default", () => {
    expect(listPath({ q: "", group: "", show: "all", page: 0 })).toBe("/people")
    const view = { q: "bo & co", group: "eng", show: "near", page: 2 }
    expect(listPath(view)).toBe("/people?q=bo+%26+co&group=eng&show=near&page=3")
    expect(readView(listPath(view).slice("/people".length))).toEqual(view)
    expect(readView("?page=-4")).toEqual({ q: "", group: "", show: "all", page: 0 })
  })
  it("name one member, whatever the ID holds", () => {
    expect(memberIn("/people")).toBeNull()
    expect(memberIn("/people/")).toBeNull()
    expect(memberIn("/people/team%2Fbob%40example.com/")).toBe("team/bob@example.com")
    expect(memberIn("/people/100%")).toBe("100%")
  })
})
