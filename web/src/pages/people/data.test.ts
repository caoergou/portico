import { expect, it } from "vitest"

import { translate } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import {
  belowName, budgetPresets, decimal, directory, formatMicrosUSD, grantPath, groupPoolMeters, linkURL, memberMonthlyCap, memberMonthlyUSD, membersCSV,
  parseMicros, permissionLabel, poolWrite, presetForMonthly, presetsForCurrency, quotaWrite, validBudgetPools, validEntitlements,
  validKeys, validPeople, validQuota, weekStartUTC, type BudgetPool, type Person, type Quota,
} from "./data"

const saved: Quota = { revision: 5, limits: [
  { period: "monthly", currency: "USD", amount: 50000000 },
  { period: "daily", currency: "EUR", amount: 2000000 },
] }
it("changes only the edited fields and treats zero as an explicit limit", () => {
  const capped = quotaWrite(saved, { monthlyUSD: "0" })
  expect(capped).toEqual({ revision: 5, limits: [saved.limits[1], { period: "monthly", currency: "USD", amount: 0 }] })
  expect(quotaWrite(saved, { monthlyUSD: "" })?.limits).toEqual([saved.limits[1]])
  const newer = { revision: 6, limits: [...saved.limits, { ...saved.limits[0], period: "weekly" as const }] }
  expect(quotaWrite(newer, { monthlyUSD: "3.005" })).toEqual({ revision: 6, limits: [
    saved.limits[1], newer.limits[2], { ...saved.limits[0], amount: 3005000 },
  ] })
  expect(saved.limits[0].amount).toBe(50000000)
})

it("round-trips exact millionths without permitting truncation", () => {
  for (const amount of [0,1,10,999999,1000000,Number.MAX_SAFE_INTEGER]) {
    expect(quotaWrite({ revision: 0, limits: [] }, { monthlyUSD: decimal(amount) })?.limits[0].amount).toBe(amount)
    expect(parseMicros(decimal(amount))).toBe(amount)
  }
  for (const text of ["1.2e4","-1"," ","0.0000001","9007199254.740992","NaN","∞"]) {
    expect(quotaWrite(saved, { monthlyUSD: text })).toBeNull()
    if (text.trim() !== "") expect(parseMicros(text)).toBeNull()
  }
  expect(parseMicros("")).toBe(0)
  expect(validQuota({ revision: -1, limits: [] })).toBe(false)
  expect(validQuota({ revision: 4, limits: [...saved.limits, saved.limits[0]] })).toBe(false)
})

it("shows the ID of a member whose email is the name", () => {
  expect(belowName({ user: "bob", name: "Bob", email: "bob@demo.invalid" })).toBe("bob@demo.invalid")
  expect(belowName({ user: "bob", name: "bob@demo.invalid", email: "bob@demo.invalid" })).toBe("bob")
  expect(belowName({ user: "bob", name: "Bob" })).toBe("bob")
})

it("accepts only absolute account links for the matching action", () => {
  const good = "https://auth.example.test/invite/accept#abc"
  expect(linkURL(good, "accept")).toBe(good)
  expect(linkURL(good, "reset")).toBe("")
  for (const url of ["javascript:bad", "/invite/accept#abc", good.replace("auth.", "bad@auth."),
    good.replace("#", "?leak#"),good.replace("#abc", "")]) expect(linkURL(url, "accept")).toBe("")
})

it("preserves grant segments and rejects unexpected or unsafe identifiers", () => {
  const grant = { user: "name@org", capability: "model:managed/a+b", revision: "rev1", at: "", by: "b" }
  const path = "/admin/api/grants/name%40org/model%3Amanaged/a%2Bb"
  expect(grantPath(grant)).toBe(path+"?revision=rev1")
  expect(grantPath(grant, "id+1")).toBe(path+"?request=id%2B1")
  expect(validEntitlements({ groups: [], grants: [grant] })).toBe(true)
  expect(validEntitlements({ groups: [], grants: [{ ...grant, revision: "" }] })).toBe(false)
  expect(validEntitlements({ groups: [], grants: [{ ...grant, capability: "model:managed/../b" }] })).toBe(false)
})

it("filters the directory, sorts confirmed totals and guards spreadsheet cells", () => {
  const base: Person = { user: "a", name: ' =A1"test', source: "config", spent: {}, pending_cost_rows: 1, calls: 2, groups: null }
  const active = { ...base, name: "Jane", email: "+j@org", user: "j", groups: ["team"], spent: { USD: 10 } }
  const people = [base,active]
  expect(validPeople({ people })).toBe(true)
  expect(validPeople({ people: [{ ...base, calls: NaN }] })).toBe(false)
  expect(directory(people,"","")).toEqual([active,base])
  expect(directory(people,"team","@ORG")).toEqual([active])
  expect(membersCSV(people,"Admins")).toContain('"' + "' =A1" + '""test"')
  expect(membersCSV(people,"Admins")).toContain("'+j@org")
})

it("localizes every permission kind without dropping a supplier constraint", () => {
  const en = (value: string) => permissionLabel(value, (key,...args) => translate("en", key,...args))
  const zh = (value: string) => permissionLabel(value, (key,...args) => translate("zh-CN", key,...args))
  expect(en("tool:web-search")).toBe("Web search")
  expect(zh("tool:web-search")).toBe("联网搜索")
  expect(en("*")).toBe("Everything")
  expect(zh("*")).toBe("全部能力")
  for (const [kind, english, chinese] of [
    ["model", "models", "模型"], ["tool", "APIs", "接口"], ["mcp", "MCP servers", " MCP 服务"],
    ["skill", "skills", "技能"], ["sandbox", "sandboxes", "沙箱"],
  ]) {
    expect(en(kind + ":*")).toBe("All " + english)
    expect(zh(kind + ":*")).toBe("全部" + chinese)
    expect(en(kind + ":vendor/*")).toBe("All " + english + " from vendor")
    expect(zh(kind + ":vendor/*")).toBe("vendor 的全部" + chinese)
  }
  expect(zh("model:managed/Studio")).toBe("Studio")
  expect(zh("model:upstream/*")).not.toContain("upstream")
  expect(en("model:upstream/*")).not.toContain("upstream")
  expect(en("model:managed/*")).not.toBe(en("model:upstream/*"))
  expect(en("other:vendor/*")).toBe("other:vendor/*")
  expect(zh("sandbox:vendor/unit")).toBe("sandbox:vendor/unit")
})

it("validates group shared budget pools, classifies thresholds and formats payloads", () => {
  const pool: BudgetPool = {
    group_id: "eng",
    name: "Engineering",
    shared_pool_enabled: true,
    shared_pool_daily_micros: 10_000_000,
    shared_pool_weekly_micros: 50_000_000,
    shared_pool_monthly_micros: 200_000_000,
    spent_daily_micros: 4_000_000,
    held_daily_micros: 1_000_000,
    spent_weekly_micros: 42_500_000,
    daily_state: "ok",
    weekly_state: "near",
    monthly_state: "reached",
  }
  expect(validBudgetPools({ pools: [pool] })).toBe(true)
  expect(validBudgetPools({ pools: [{ ...pool, group_id: ".." }] })).toBe(false)
  expect(validBudgetPools({ pools: [{ ...pool, daily_state: "later" as never }] })).toBe(false)
  expect(formatMicrosUSD(5_000_000)).toBe("$5.00")

  const meters = groupPoolMeters(pool, { monthly: 210 })
  expect(meters.map((m) => [m.period, Math.round(m.pct), m.tone])).toEqual([
    ["daily", 50, "success"],
    ["weekly", 85, "warning"],
    ["monthly", 105, "destructive"],
  ])
  expect(groupPoolMeters({ ...pool, shared_pool_enabled: false }, { monthly: 10 })).toEqual([])

  expect(poolWrite("Engineering", true, { daily: "15.5", weekly: "" }, pool)).toEqual({
    name: "Engineering",
    shared_pool_enabled: true,
    shared_pool_daily_micros: 15_500_000,
    shared_pool_weekly_micros: 0,
    shared_pool_monthly_micros: 200_000_000,
  })
  expect(poolWrite("Engineering", true, { daily: "-3" }, pool)).toBeNull()
})

it("resolves member monthly USD caps and UTC week starts", () => {
  const person: Person = { user: "bob", name: "Bob", source: "config", groups: ["eng"], calls: 3, spent: { USD: 12 }, pending_cost_rows: 0 }
  const groups = [{ name: "eng", admin: false, members: ["bob"], allow: null, budget: { USD: 40 } }]
  expect(memberMonthlyUSD(person, groups, new Map(), new Map())).toBe(40)
  expect(memberMonthlyUSD(person, groups, new Map(), new Map([["eng", 60]]))).toBe(60)
  expect(memberMonthlyUSD(person, groups, new Map([["bob", 25]]), new Map([["eng", 60]]))).toBe(25)
  expect(weekStartUTC("2026-12-15")).toBe("2026-12-14")
  expect(weekStartUTC("2026-12-13")).toBe("2026-12-07")
})

it("offers monthly-only presets and matches the monthly value to a preset", () => {
  expect(budgetPresets.map((p) => p.id)).toEqual(["50", "150", "400", "unlimited"])
  expect(budgetPresets.map((p) => p.monthly)).toEqual(["50", "150", "400", ""])
  expect(budgetPresets.every((p) => !("daily" in p) && !("weekly" in p))).toBe(true)

  const presets = presetsForCurrency("USD")
  expect(presetForMonthly(presets, "50")?.id).toBe("50")
  expect(presetForMonthly(presets, " 150.00 ")?.id).toBe("150")
  expect(presetForMonthly(presets, "400")?.id).toBe("400")
  expect(presetForMonthly(presets, "")?.id).toBe("unlimited")
  expect(presetForMonthly(presets, "60")).toBeUndefined()
  expect(presetForMonthly(presets, "0")).toBeUndefined()
  expect(presetForMonthly(presets, "abc")).toBeUndefined()

  setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
  try {
    const cny = presetsForCurrency("CNY")
    expect(cny.map((p) => p.id)).toEqual(["50", "150", "400", "unlimited"])
    expect(cny.map((p) => p.monthly)).toEqual(["400", "1200", "3200", ""])
    expect(cny.map((p) => p.label)).toEqual(["400 CNY", "1,200 CNY", "3,200 CNY", undefined])
    expect(presetForMonthly(cny, "1200")?.id).toBe("150")
  } finally {
    setDisplayCurrency(undefined)
  }
})

import { isValidIpAllowlist } from "../keys/data"
import { memberLimits } from "../overview/overview-data"
import { amountsWrite, formPeriods, hasZeroAmountInput, validPausable, type PausableQuota } from "./data"

it("leads period forms with monthly, and rejects ambiguous manual zero inputs", () => {
  expect(formPeriods).toEqual(["monthly", "weekly", "daily"])
  expect(hasZeroAmountInput(["", "15", "0.25"])).toBe(false)
  expect(hasZeroAmountInput(["0"])).toBe(true)
  expect(hasZeroAmountInput([" 0.00 "])).toBe(true)

  expect(poolWrite("Engineering", true, { monthly: "0" })).toBeNull()
  expect(amountsWrite({ revision: 2, limits: [] }, "USD", { monthlyUSD: "0" })).toBeNull()
  expect(amountsWrite({ revision: 3, limits: [] }, "USD", { monthlyUSD: "75" })).toEqual({
    revision: 3,
    limits: [{ period: "monthly", currency: "USD", amount: 75_000_000 }],
  })
})

it("takes the pause from the gateway and never from an amount", () => {
  const limits = [{ period: "monthly" as const, currency: "", amount: 0, unlimited: true }]
  expect(validPausable({ revision: 1, limits, paused: false })).toBe(true)
  expect(validPausable({ revision: 1, limits: null, paused: true })).toBe(true)
  // "No limit" together with an amount is a broken answer.
  expect(validQuota({ revision: 1, limits: [{ ...limits[0], amount: 5 }] })).toBe(false)
  expect(validPausable({ revision: 1, limits: [{ ...limits[0], amount: 5 }], paused: false })).toBe(false)
  // Limits that are missing without a pause are a broken answer, not "no limits".
  expect(validPausable({ revision: 1, limits: null, paused: false })).toBe(false)
  expect(validPausable({ revision: 1, limits } as unknown as PausableQuota)).toBe(false)
})

it("surfaces saved SQLite monthly_budget on /people and /overview ahead of legacy group fallbacks", () => {
  const bob: Person = {
    user: "bob",
    name: "Bob",
    source: "config",
    groups: ["selfhost"],
    calls: 4,
    spent: { USD: 18.42 },
    pending_cost_rows: 0,
    monthly_budget: { USD: 50 },
  }
  const groups = [{ name: "selfhost", admin: false, members: ["bob"], allow: null }]
  expect(memberMonthlyUSD(bob, groups, new Map(), new Map())).toBe(50)
  expect(memberLimits([bob], groups).get("bob")).toEqual({ limit: 50, source: "personal", otherCurrency: false })

  const pausedBob: Person = { ...bob, monthly_budget: { USD: 0 } }
  expect(memberMonthlyUSD(pausedBob, groups, new Map(), new Map())).toBe(0)
  expect(memberLimits([pausedBob], groups).get("bob")).toEqual({ limit: 0, source: "personal", otherCurrency: false })
})

it("validates personal key IP and CIDR allowlists inline before submission", () => {
  for (const good of ["", "  ", "203.0.113.7", "203.0.113.0/24", "10.0.0.1, 192.168.1.0/24, 2001:db8::/32", "::1"]) {
    expect(isValidIpAllowlist(good)).toBe(true)
  }
  for (const bad of ["999.999.999.999", "203.0.113.0/33", "2001:db8::/129", "10.0.0.1%eth0", ",", "not-an-ip", "01.2.3.4"]) {
    expect(isValidIpAllowlist(bad)).toBe(false)
  }
})

it("distinguishes personal override caps from group default caps across currencies", () => {
  const groups = [{ name: "product", admin: false, members: ["carol", "dave"], allow: null, budget: { USD: 120 } }]
  const carol: Person = {
    user: "carol",
    name: "Carol Design",
    source: "config",
    groups: ["product"],
    calls: 3,
    spent: { USD: 0.05 },
    pending_cost_rows: 0,
    monthly_budget: { USD: 100 },
  }
  const dave: Person = {
    user: "dave",
    name: "Dave",
    source: "config",
    groups: ["product"],
    calls: 1,
    spent: { USD: 0.02 },
    pending_cost_rows: 0,
  }
  expect(memberMonthlyCap(carol, groups, new Map(), new Map())).toEqual({ amount: 100, currency: "USD", source: "personal" })
  expect(memberMonthlyCap(dave, groups, new Map(), new Map())).toEqual({ amount: 120, currency: "USD", source: "group" })
  expect(memberMonthlyCap({ ...carol, monthly_budget: { USD: 0 } }, groups, new Map(), new Map())).toEqual({ amount: 0, currency: "USD", source: "personal" })
  expect(memberMonthlyCap({ ...carol, monthly_budget: { CNY: 300 } }, groups, new Map(), new Map())).toEqual({ amount: 300, currency: "CNY", source: "personal" })
  expect(memberMonthlyCap({ ...dave, monthly_budget: { USD: 120 } }, groups, new Map(), new Map())).toEqual({ amount: 120, currency: "USD", source: "group" })
  expect(memberMonthlyCap({ ...dave, monthly_budget: { USD: 120 }, monthly_budget_source: { USD: "personal" } }, groups, new Map(), new Map())).toEqual({ amount: 120, currency: "USD", source: "personal" })
  expect(memberMonthlyCap({ ...dave, groups: [] }, groups, new Map(), new Map())).toBeNull()
})

it("accepts scoped key limits and rejects malformed ones", () => {
  const base = { id: "k", name: "laptop", prefix: "tla_1" }
  expect(validKeys({ keys: [{ ...base, expires_at: null, sub_budget_micros: null, sub_budget_currency: null }] })).toBe(true)
  expect(validKeys({ keys: [{ ...base, expires_at: "2027-01-15T00:00:00Z", allowed_models: ["tollarch/coding", "demo-*"], sub_budget_micros: 10_000_000, sub_budget_currency: "USD", ip_allowlist_cidr: "203.0.113.0/24", limits_unreadable: false }] })).toBe(true)
  expect(validKeys({ keys: [{ ...base, allowed_models: ["tollarch/coding"] }] })).toBe(true)
  expect(validKeys({ keys: [{ ...base, ip_allowlist_cidr: "203.0.113.0/24" }] })).toBe(true)
  expect(validKeys({ keys: [{ ...base, limits_unreadable: true }] })).toBe(true)
  expect(validKeys({ keys: [{ ...base, expires_at: "tomorrow" }] })).toBe(false)
  expect(validKeys({ keys: [{ ...base, allowed_models: [" "] }] })).toBe(false)
  expect(validKeys({ keys: [{ ...base, allowed_models: [1] } as never] })).toBe(false)
  expect(validKeys({ keys: [{ ...base, sub_budget_micros: -1 }] })).toBe(false)
  expect(validKeys({ keys: [{ ...base, sub_budget_currency: "usd" }] })).toBe(false)
  expect(validKeys({ keys: [{ ...base, ip_allowlist_cidr: 7 } as never] })).toBe(false)
  expect(validKeys({ keys: [{ ...base, limits_unreadable: "yes" } as never] })).toBe(false)
})
