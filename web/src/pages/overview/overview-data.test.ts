import { describe, expect, it } from "vitest"

import { pendingCount, validPending } from "@/lib/pending"
import { addDays, addMonths, calendarDate, calendarDay, dayFromDate, isDay, startOfMonth, utcToday } from "@/lib/time"
import {
  buildSankey,
  capabilityLabel,
  confirmedUSD,
  endOfMonth,
  failingRoutes,
  fitLabel,
  formatUSD,
  groupLabel,
  hasOtherCurrency,
  isLiveHour,
  liveReading,
  memberLimits,
  memberMonthlyLimits,
  memberMonths,
  modelName,
  overviewGroupNames,
  presetRange,
  rangeChoice,
  rangeFromSearch,
  rangeSearch,
  spanDays,
  validOverviewStatus,
  validSpendDays,
  type FlowRow,
  type FlowStats,
  type LiveStats,
  type Overview,
  type OverviewStatus,
  type PersonTotal,
  type Person,
  type Group,
  type SankeyLabels,
} from "./overview-data"

const TODAY = "2026-12-11"
const LABELS: SankeyLabels = { other: "Other", noGroup: "No group", unknownClient: "Unrecognized", client: (name) => ({ cursor: "Cursor" })[name] ?? name, adminGroup: "Admins" }

const flow = (over: Partial<FlowRow> = {}): FlowRow => ({
  group: "eng",
  user: "bob",
  client: "claude-code",
  model: "gpt-4o",
  connection: "acct-1",
  outcome: "ok",
  calls: 1,
  usd: 1,
  ...over,
})

const stats = (flows: FlowRow[]): FlowStats => ({
  from: `${TODAY}T00:00:00Z`,
  to: `${TODAY}T23:59:59Z`,
  flows,
  failovers: [],
  accounts: [{ id: "acct-1", name: "OpenAI" }],
  probes: 0,
  alerts: [],
})

const person = (user: string, name: string): PersonTotal => ({
  user,
  name,
  calls: 1,
  cost: { USD: 1 },
  pending_cost_rows: 0,
})

describe("the range in the address bar", () => {
  it("answers each preset from the day the page was opened", () => {
    expect(presetRange("today", TODAY)).toEqual({ from: "2026-12-11", to: "2026-12-11" })
    expect(presetRange("7d", TODAY)).toEqual({ from: "2026-12-05", to: "2026-12-11" })
    expect(presetRange("month", TODAY)).toEqual({ from: "2026-12-01", to: "2026-12-11" })
    expect(presetRange("last-month", TODAY)).toEqual({ from: "2026-11-01", to: "2026-11-30" })
  })

  it("keeps a month that ends in February whole", () => {
    expect(endOfMonth("2026-02-10")).toBe("2026-02-28")
    expect(endOfMonth("2024-02-10")).toBe("2024-02-29")
    expect(addMonths("2026-01-01", -1)).toBe("2025-12-01")
    expect(addDays("2026-01-01", -1)).toBe("2025-12-31")
    expect(startOfMonth("2026-12-11")).toBe("2026-12-01")
  })

  it("counts both ends of the range", () => {
    expect(spanDays({ from: "2026-12-11", to: "2026-12-11" })).toBe(1)
    expect(spanDays({ from: "2026-12-01", to: "2026-12-11" })).toBe(11)
    expect(spanDays({ from: "2026-11-01", to: "2026-12-11" })).toBe(41)
  })

  it("reads a valid range out of the query and falls back to the month", () => {
    expect(rangeFromSearch("?from=2026-10-02&to=2026-10-09", TODAY)).toEqual({ from: "2026-10-02", to: "2026-10-09" })
    expect(rangeFromSearch("?from=2026-10-02&to=2026-10-02", TODAY)).toEqual({ from: "2026-10-02", to: "2026-10-02" })
    for (const search of ["", "?", "?from=2026-10-09&to=2026-10-02", "?from=2026-10-02", "?to=2026-10-02", "?from=2026-02-30&to=2026-03-01", "?from=yesterday&to=today"]) {
      expect(rangeFromSearch(search, TODAY), search).toEqual({ from: "2026-12-01", to: "2026-12-11" })
    }
  })

  it("keeps five years and falls back for more, as the gateway does", () => {
    expect(rangeFromSearch("?from=2021-12-11&to=2026-12-11", TODAY)).toEqual({ from: "2021-12-11", to: "2026-12-11" })
    expect(rangeFromSearch("?from=2021-12-10&to=2026-12-11", TODAY)).toEqual({ from: "2026-12-01", to: "2026-12-11" })
  })

  it("writes the range back as the two query parameters the API reads", () => {
    expect(rangeSearch({ from: "2026-10-02", to: "2026-10-09" })).toBe("?from=2026-10-02&to=2026-10-09")
    expect(rangeFromSearch(rangeSearch({ from: "2026-10-02", to: "2026-10-09" }), TODAY)).toEqual({ from: "2026-10-02", to: "2026-10-09" })
  })

  it("names the preset a range matches and calls anything else custom", () => {
    expect(rangeChoice({ from: "2026-12-05", to: "2026-12-11" }, TODAY)).toBe("7d")
    expect(rangeChoice({ from: "2026-11-01", to: "2026-11-30" }, TODAY)).toBe("last-month")
    expect(rangeChoice({ from: "2026-12-01", to: "2026-12-11" }, TODAY)).toBe("month")
    expect(rangeChoice({ from: "2026-12-11", to: "2026-12-11" }, TODAY)).toBe("today")
    expect(rangeChoice({ from: "2026-10-02", to: "2026-10-09" }, TODAY)).toBe("custom")
  })
})

describe("calendar days", () => {
  it("accepts only real days", () => {
    expect(isDay("2026-12-11")).toBe(true)
    expect(isDay("2026-02-29")).toBe(false)
    expect(isDay("2026-13-01")).toBe(false)
    expect(isDay("2026-12-1")).toBe(false)
    expect(isDay("")).toBe(false)
  })

  it("counts UTC days, the way the ledger does", () => {
    expect(utcToday(new Date("2026-12-11T23:30:00Z"))).toBe("2026-12-11")
    expect(dayFromDate(new Date("2026-12-11T00:05:00Z"))).toBe("2026-12-11")
  })

  it("keeps a day on its own date in the viewer's calendar", () => {
    // A UTC instant lands on the neighbouring day east of UTC; the calendar
    // draws local days, so the day is built from its parts.
    for (const day of ["2026-01-01", "2026-12-11", "2026-03-29"]) {
      const date = calendarDate(day)
      expect(date.getFullYear(), day).toBe(Number(day.slice(0, 4)))
      expect(date.getMonth() + 1, day).toBe(Number(day.slice(5, 7)))
      expect(date.getDate(), day).toBe(Number(day.slice(8, 10)))
      expect(calendarDay(date), day).toBe(day)
    }
  })
})

describe("amounts", () => {
  it("shows a confirmed amount only when nothing is missing", () => {
    expect(confirmedUSD({ USD: 12.5 }, 0)).toBe(12.5)
    expect(confirmedUSD({}, 0)).toBe(0)
    expect(confirmedUSD({ USD: 0 }, 0)).toBe(0)
    // A pending row leaves the total incomplete; the part that is known stays
    // visible beside the count of rows waiting for a price.
    expect(confirmedUSD({ USD: 12.5 }, 3)).toBe(12.5)
    expect(confirmedUSD({}, 3)).toBeNull()
    expect(confirmedUSD({ USD: 0 }, 3)).toBeNull()
    // A price in another currency is not a dollar figure.
    expect(confirmedUSD({ CNY: 40 }, 0)).toBeNull()
    expect(confirmedUSD({ USD: 0, CNY: 40 }, 0)).toBeNull()
    expect(confirmedUSD({ USD: 12.5, CNY: 40 }, 0)).toBeNull()
    expect(confirmedUSD({ USD: 12.5, CNY: 40 }, 3)).toBeNull()
    expect(confirmedUSD(undefined, 0)).toBeNull()
    expect(hasOtherCurrency({ USD: 1 })).toBe(false)
    expect(hasOtherCurrency({ USD: 1, CNY: 2 })).toBe(true)
    expect(hasOtherCurrency(undefined)).toBe(false)
  })

  it("writes dollars with two decimals and never a fraction of a cent", () => {
    expect(formatUSD(0)).toBe("$0.00")
    expect(formatUSD(412.6)).toBe("$412.60")
    expect(formatUSD(1234.5)).toBe("$1,234.50")
    expect(formatUSD(0.004)).toBe("< $0.01")
  })

  it("reads a model name out of a ledger capability", () => {
    expect(modelName("model:managed/gpt-4o")).toBe("gpt-4o")
    expect(modelName("model:gpt-4o")).toBe("gpt-4o")
  })

  it("shows a group slug the way the portal does", () => {
    expect(groupLabel("eng", "Admins")).toBe("Eng")
    expect(groupLabel("data-team", "Admins")).toBe("Data Team")
    expect(groupLabel("tollarch-local-admin", "Admins")).toBe("Admins")
    expect(groupLabel("  ", "Admins")).toBe("")
  })

  it("prefers a saved name and uses the localized default only for selfhost", () => {
    const name = overviewGroupNames([
      { name: "selfhost", display_name: "  Selfhost  " },
      { name: "data-team", display_name: "  Analytics  " },
    ], "Admins", "默认分组")
    expect(name("selfhost")).toBe("Selfhost")
    expect(name("data-team")).toBe("Analytics")
    expect(name("selfhost-tools")).toBe("Selfhost Tools")
    expect(name("tollarch-local-admin")).toBe("Admins")
    expect(overviewGroupNames(null, "Admins", "默认分组")("selfhost")).toBe("selfhost")
    expect(overviewGroupNames([{ name: "selfhost", display_name: "  " }], "Admins", "Default")("selfhost")).toBe("Default")
  })
})

describe("the request flow map", () => {
  it("keeps group totals separate when names match and distinguishes unknown from no group", () => {
    const group = overviewGroupNames([{ name: "eng", display_name: "Default" }, { name: "selfhost" }], "Admins", "Default", [LABELS.other])
    const model = buildSankey(stats([
      flow({ group: "eng", calls: 5 }),
      flow({ group: "eng", calls: 2 }),
      flow({ group: "selfhost", calls: 4 }),
      flow({ group: "eng", group_unknown: true, calls: 3 }),
      flow({ group: "", calls: 1 }),
    ]), [], "group", "calls", { ...LABELS, group, groupUnknown: "Unknown group" })
    const left = model.nodes.filter((node) => node.column === 0)
    const totals = [["Default (eng)", 7], ["Default (selfhost)", 4], ["Unknown group", 3], ["No group", 1]]
    expect(left.map((node) => [node.label, node.value])).toEqual(totals)
    expect(model.rows.map((row) => [row.source, row.value])).toEqual(totals)
    expect(new Set(model.rows.map((row) => row.key)).size).toBe(4)
  })

  it("distinguishes a configured space from a request with no group", () => {
    const group = overviewGroupNames([{ name: " " }], "Admins", "Default")
    const model = buildSankey(stats([flow({ group: " " }), flow({ group: "" })]), [], "group", "calls", { ...LABELS, group })
    expect(model.rows.map((row) => row.source).sort()).toEqual(["No group", "U+0020"])
  })

  it("distinguishes saved names that look like generated labels or historical groups", () => {
    const group = overviewGroupNames([
      { name: "selfhost" },
      { name: "default-group", display_name: "Default group" },
      { name: "literal", display_name: "Default group (default-group)" },
      { name: "eng", display_name: "Research" },
    ], "Admins", "Default group", [], ["research"])
    expect(group("literal")).toBe("Default group (default-group)")
    expect(new Set(["literal", "selfhost", "default-group", "eng", "research"].map((id) => group(id))).size).toBe(5)
  })

  it("keeps a group named Other apart from the folded groups and lists each of their totals", () => {
    const group = overviewGroupNames([
      { name: "eng", display_name: "Other" },
      { name: "a", display_name: "Small" },
      { name: "b", display_name: "Small" },
    ], "Admins", "Default", [LABELS.other])
    const model = buildSankey(stats([
      flow({ group: "eng", calls: 990 }),
      flow({ group: "a", calls: 11 }),
      flow({ group: "b", calls: 10 }),
    ]), [], "group", "calls", { ...LABELS, group })
    expect(model.nodes.filter((node) => node.column === 0)).toMatchObject([
      { label: "Other (eng)", value: 990, other: false, parts: [] },
      { label: "Other", value: 21, other: true, parts: [{ label: "Small (a)", value: 11 }, { label: "Small (b)", value: 10 }] },
    ])
    expect(model.rows.map((row) => [row.source, row.value])).toEqual([["Other (eng)", 990], ["Other", 21]])
  })

  it("keeps requests that were never sent out of the picture and counts them by cause", () => {
    const model = buildSankey(
      stats([flow({ calls: 7 }), flow({ outcome: "unsent", cause: "limit", calls: 1, connection: "", usd: 0 }), flow({ outcome: "unsent", cause: "format", calls: 2, connection: "", usd: 0 }), flow({ user: "x", outcome: "unsent", cause: "format", calls: 2, connection: "", usd: 0 })]),
      [],
      "group",
      "calls",
      LABELS,
    )
    expect(model.served).toBe(7)
    expect(model.unsent).toEqual([{ cause: "format", calls: 4 }, { cause: "limit", calls: 1 }])
    expect(model.running).toBe(0)
    expect(model.nodes.map((node) => node.label)).toEqual(["Eng", "gpt-4o", "OpenAI"])
    expect(model.links).toHaveLength(2)
    expect(model.links.every((link) => link.value === 7)).toBe(true)
  })

  it("words a service account as the gateway answers, never by its ID while it has a name", () => {
    const model = buildSankey(stats([flow({ user: "svc_1", service_account: { name: "Report job" } }), flow({ user: "u1" })]), [], "user", "calls",
      { ...LABELS, service: (id, account) => `${account.name ?? id} · Service account` })
    const labels = model.nodes.map((node) => node.label)
    expect(labels).toContain("Report job · Service account")
    expect(labels).not.toContain("svc_1")
  })

  it("carries each line's value through the reordering", () => {
    const model = buildSankey(
      stats([
        flow({ group: "eng", model: "gpt-4o", calls: 5, usd: 5 }),
        flow({ group: "design", model: "claude", calls: 9, usd: 9 }),
      ]),
      [],
      "group",
      "calls",
      LABELS,
    )
    const total = model.links.reduce((sum, link) => sum + link.value, 0)
    expect(total).toBe(28)
    expect(model.nodes.reduce((sum, node) => sum + node.value, 0)).toBe(42)
    for (const link of model.links) {
      expect(model.nodes[link.target].column - model.nodes[link.source].column).toBe(1)
    }
  })

  it("folds a line under two percent into one other node", () => {
    const model = buildSankey(
      stats([flow({ group: "eng", calls: 990 }), flow({ group: "interns", calls: 10 })]),
      [],
      "group",
      "calls",
      LABELS,
    )
    const left = model.nodes.filter((node) => node.column === 0)
    expect(left.map((node) => node.label)).toEqual(["Eng", "Other"])
    expect(left.find((node) => node.other)?.value).toBe(10)
  })

  it("caps the columns and sinks other to the bottom", () => {
    const flows = Array.from({ length: 9 }, (_, i) => flow({ group: `g${i}`, model: `m${i}`, calls: 100 - i, usd: 1 }))
    const model = buildSankey(stats(flows), [], "group", "calls", LABELS)
    const left = model.nodes.filter((node) => node.column === 0)
    const middle = model.nodes.filter((node) => node.column === 1)
    expect(left).toHaveLength(7)
    expect(middle).toHaveLength(9)
    expect(left.at(-1)?.other).toBe(true)
    expect(middle.at(-1)?.other).toBe(true)
    expect(left.slice(0, -1).map((node) => node.value)).toEqual([100, 99, 98, 97, 96, 95])
  })

  it("measures spend when asked, and marks failed requests on the nodes", () => {
    const model = buildSankey(
      stats([flow({ calls: 4, usd: 2.5 }), flow({ outcome: "error", calls: 1, usd: 0 })]),
      [person("bob", "Bob")],
      "user",
      "usd",
      LABELS,
    )
    expect(model.nodes.map((node) => node.label)).toEqual(["Bob", "gpt-4o", "OpenAI"])
    expect(model.nodes.every((node) => node.value === 2.5)).toBe(true)
    expect(model.nodes.every((node) => node.failed === 1)).toBe(true)
  })

  it("names a member and an unrecognized client", () => {
    const model = buildSankey(
      stats([flow({ user: "bob", client: "" }), flow({ user: "carol", client: "cursor", calls: 2, usd: 2 })]),
      [person("bob", "Bob")],
      "client",
      "calls",
      LABELS,
    )
    expect(model.nodes.filter((node) => node.column === 0).map((node) => node.label).sort()).toEqual(["Cursor", "Unrecognized"])
  })
})

describe("what the flow map collects", () => {
  it("keeps one row per requester, model and supplier for the table and the phone list", () => {
    const model = buildSankey(
      stats([
        flow({ group: "eng", model: "gpt-4o", calls: 5, usd: 5 }),
        flow({ group: "eng", model: "gpt-4o", calls: 2, usd: 2 }),
        flow({ group: "design", model: "claude", calls: 9, usd: 9 }),
      ]),
      [],
      "group",
      "calls",
      LABELS,
    )
    expect(model.rows).toEqual([
      { key: '["group:design","claude","acct-1"]', source: "Design", model: "claude", target: "OpenAI", value: 9 },
      { key: '["group:eng","gpt-4o","acct-1"]', source: "Eng", model: "gpt-4o", target: "OpenAI", value: 7 },
    ])
  })

  it("names what an other node stands for", () => {
    const flows = Array.from({ length: 9 }, (_, i) => flow({ group: `g${i}`, model: "m", calls: 100 - i, usd: 1 }))
    const model = buildSankey(stats(flows), [], "group", "calls", LABELS)
    const other = model.nodes.find((node) => node.column === 0 && node.other)
    expect(other?.value).toBe(94 + 93 + 92)
    expect(other?.parts.map((part) => part.label)).toEqual(["G6", "G7", "G8"])
    expect(model.nodes.filter((node) => !node.other).every((node) => node.parts.length === 0)).toBe(true)
  })
})

describe("what still waits for the administrator", () => {
  it("lists the routes that the gateway marks, whatever their state", () => {
    const routes = {
      channels: [{ id: "d1", enabled: true }, { id: "d2", enabled: true }, { id: "d3", enabled: false }],
      channel_status: { d1: { state: "cooldown" }, d2: { state: "ready" }, d3: { state: "disabled", failing: true } },
    }
    expect(failingRoutes(routes).map((route) => route.id)).toEqual(["d3"])
    expect(failingRoutes(null)).toEqual([])
  })

  it("counts one for each entry in the sidebar badge, and nothing that is only watched", () => {
    const pending = {
      actionable: [{ kind: "access_request", id: "r1" }, { kind: "guardrail" }, { kind: "route", id: "d1" }, { kind: "model", id: "a", reasons: ["unpriced", "missing_rate"] }],
      watch: [{ kind: "tool_change", id: "docs/search" }], unknown: [],
    }
    expect(validPending(pending)).toBe(true)
    expect(pendingCount(pending)).toBe(4)
    expect(pendingCount({ ...pending, unknown: ["tool_change", "service_account_owner"] })).toBe(4)
  })

  it("shows no number that may be incomplete", () => {
    const none = { actionable: [{ kind: "guardrail" }], watch: [], unknown: [] }
    for (const kind of ["access_request", "guardrail", "route", "model", "a_later_kind"]) expect(pendingCount({ ...none, unknown: [kind] }), kind).toBeNull()
    expect(pendingCount(null)).toBeNull()
    for (const bad of [null, {}, { ...none, unknown: undefined }, { ...none, watch: undefined }, { ...none, actionable: [{}] }]) {
      expect(validPending(bad as never), JSON.stringify(bad)).toBe(false)
    }
  })
})

describe("member limits", () => {
  const groups: Group[] = [
    { name: "eng", budget: { USD: 100 } },
    { name: "data", budget: { USD: 80, CNY: 500 } },
    { name: "admins" },
  ]
  const people: Person[] = [
    { user: "bob", name: "Bob", groups: ["eng", "data"] },
    { user: "carol", name: "Carol", groups: ["admins"] },
  ]

  it("takes the largest limit of a person's groups and names where it comes from", () => {
    const limits = memberLimits(people, groups)
    expect(limits.get("bob")).toEqual({ limit: 100, source: "eng", otherCurrency: true })
    expect(limits.get("carol")).toEqual({ limit: null, source: "", otherCurrency: false })
  })
})

describe("the last hour", () => {
  const bucket = (requests: number, errors = 0, failovers = 0) => ({ requests, errors, failovers })
  // Attempts differ from requests: a request that switched to a backup sent two.
  const live = (requests: LiveStats["requests"]): LiveStats => ({
    from: "2026-12-11T11:00:00Z",
    to: "2026-12-11T12:00:00Z",
    bucket_seconds: 60,
    overall: requests.map((b) => ({ requests: b.requests * 2, errors: b.requests, failovers: 0 })),
    requests,
    upstreams: [],
  })
  const hour = Array.from({ length: 60 }, (_, i) => bucket(i % 4, i % 4 === 0 ? 1 : 0, i % 10 === 0 ? 1 : 0))

  it("sums the hour and reads the failure rate off it", () => {
    const reading = liveReading(live(hour))
    expect(reading.requests).toBe(hour.reduce((sum, b) => sum + b.requests, 0))
    expect(reading.failovers).toBe(6)
    expect(reading.rate).toBeCloseTo(15 / hour.reduce((sum, b) => sum + b.requests, 0))
    expect(reading.times[0]).toBe(Date.parse("2026-12-11T11:00:00Z"))
  })

  it("reports an unknown hour rather than an empty one", () => {
    const reading = liveReading(live(hour.slice(0, 59)))
    expect(reading.requests).toBeNull()
    expect(reading.rate).toBeNull()
    expect(reading.buckets.every((b) => b === null)).toBe(true)
    expect(liveReading({ ...live(hour), bucket_seconds: 30 }).times[0]).toBeNull()
  })

  it("accepts only an hour of whole minutes", () => {
    expect(isLiveHour(live(hour))).toBe(true)
    expect(isLiveHour(live(hour.slice(0, 30)))).toBe(false)
    expect(isLiveHour({ ...live(hour), bucket_seconds: 30 })).toBe(false)
    expect(isLiveHour({ ...live(hour), to: "2026-12-11T13:00:00Z" })).toBe(false)
  })
})

describe("what a member asked for", () => {
  it("reads a model as the id its members know and leaves anything else alone", () => {
    expect(capabilityLabel("model:gpt-4o")).toBe("gpt-4o")
    expect(capabilityLabel("model:managed/claude-opus")).toBe("claude-opus")
    expect(capabilityLabel("tool:web_search")).toBe("tool:web_search")
  })
})

describe("daily spend validation", () => {
  const day = { day: "2026-12-08", calls: 2, errors: 1, cost: { USD: 0.005 },
    by_capability: { "model:managed/chat": 0.002, "model:legacy": 0.003 }, pending_cost_rows: 1 }

  it("preserves empty buckets, unknown prices, foreign currency and partial costs", () => {
    const idle = { day: "2024-02-29", calls: 0, errors: 0, cost: {}, pending_cost_rows: 0 }
    expect(validSpendDays([])).toBe(true)
    expect(validSpendDays([idle])).toBe(true)
    expect(validSpendDays([{ ...idle, calls: 1, pending_cost_rows: 1 }])).toBe(true)
    expect(validSpendDays([{ ...idle, calls: 1, cost: { EUR: 1 } }])).toBe(true)
    expect(validSpendDays([day])).toBe(true)
  })

  it("rejects the full series if one day or count cannot be read", () => {
    for (const malformed of [null, undefined, "2026-12-08", {}, { ...day, day: undefined },
      { ...day, day: "2026-02-29" }, { ...day, day: "bad" }, { ...day, calls: -1 },
      { ...day, errors: 0.5 }, { ...day, pending_cost_rows: "1" }, { ...day, errors: 3 }]) {
      expect(validSpendDays([day, malformed])).toBe(false)
    }
    expect(validSpendDays(null)).toBe(false)
  })

  it("does not interpret broken amounts as zero or invent a series from an array", () => {
    for (const bad of [null, [], "5", 2, { USD: null }, { USD: "1" }, { USD: Infinity }, { USD: -1 },
      { "model:bad": NaN }, { a: Number.MAX_VALUE, b: Number.MAX_VALUE }]) {
      expect(validSpendDays([{ ...day, cost: bad }])).toBe(false)
      expect(validSpendDays([{ ...day, by_capability: bad }])).toBe(false)
    }
  })
})

describe("the length of a label in the request flow", () => {
  it("leaves a label that fits and one with no room to shorten", () => {
    expect(fitLabel("Report export", 17)).toBe("Report export")
    expect(fitLabel("Report export", 5)).toBe("Report export")
  })

  it("keeps both ends of a long label", () => {
    const short = fitLabel("Deleted service account · …0e296", 17)
    expect(short).toMatch(/^Deleted.*….*296$/)
    expect(short.length).toBeLessThanOrEqual(17)
  })

  it("counts a Chinese character as almost two Latin ones", () => {
    expect(fitLabel("已删除的服务账号", 17)).toBe("已删除的服务账号")
    const short = fitLabel("已删除的服务账号 · …0e296", 17)
    expect(short).toMatch(/^已删除的服.*….*296$/)
    expect(short.length).toBeLessThanOrEqual(13)
  })

  it("drops the kind of a service account before it cuts a word", () => {
    expect(fitLabel("报表任务 · Service account", 17, "报表任务")).toBe("报表任务")
    expect(fitLabel("Job · Service account", 30, "Job")).toBe("Job · Service account")
    expect(fitLabel("Export of all invoices · Service account", 17, "Export of all invoices")).toMatch(/^Export.*….*ices$/)
    const { nodes } = buildSankey(stats([flow({ user: "svc_1", service_account: { name: "Report job" } }), flow({ user: "svc_2", service_account: { deleted: true } }), flow({ user: "u1" })]), [], "user", "calls",
      { ...LABELS, service: (id, account) => `${account.name ?? id} · Service account` })
    expect(nodes.filter((n) => n.column === 0).map((n) => n.short)).toEqual(["Report job", undefined, undefined])
  })
})

describe("compact overview status validation and member spend merge", () => {
  const validStatus: OverviewStatus = {
    channels: [],
    channel_status: {},
    preset_credentials: {},
    accounts: [],
    people: [],
    groups: [],
    pending_requests: 0,
    drifted_count: 0,
  }

  it("rejects malformed overview status payloads instead of treating missing fields as empty or zero", () => {
    expect(validOverviewStatus(validStatus)).toBe(true)
    expect(validOverviewStatus({ ...validStatus, groups: [{ name: "eng" }, { name: "selfhost", display_name: "Team" }] })).toBe(true)
    for (const bad of [
      null,
      { ...validStatus, accounts: null },
      { ...validStatus, channels: undefined },
      { ...validStatus, channel_status: [] },
      { ...validStatus, people: null },
      { ...validStatus, groups: null },
      { ...validStatus, groups: [null] },
      { ...validStatus, groups: [{ name: "eng", display_name: 12 }] },
      { ...validStatus, pending_requests: -1 },
      { ...validStatus, drifted_count: 0.5 },
    ]) {
      expect(validOverviewStatus(bad as unknown as OverviewStatus)).toBe(false)
    }
  })

  it("accepts absent counts and refuses damaged ones", () => {
    expect(validOverviewStatus({ ...validStatus, pending_requests: undefined, drifted_count: undefined })).toBe(true)
    expect(validOverviewStatus({ ...validStatus, pending_requests: null } as unknown as OverviewStatus)).toBe(false)
  })

  it("adds the month's personal spend, keeps a known zero and leaves the rest unknown", () => {
    const overview = {
      by_person: [{ user: "alice", name: "alice", calls: 4, cost: { USD: 50 }, pending_cost_rows: 0 }],
      budget: {
        month: "2026-12",
        near_budget: [{ user: "carol", name: "carol", currency: "USD", spent: 85, limit: 100 }],
        members: [{ user: "alice", spent: { USD: 42 }, pending_cost_rows: 1 }, { user: "bob", spent: {}, pending_cost_rows: 0 }],
      },
    } as unknown as Overview
    const spent = (today: string) => {
      const months = memberMonths(overview, today)
      return ["alice", "bob", "carol"].map((user) => [months.get(user)?.spent, months.get(user)?.pending_cost_rows])
    }
    expect(spent("2026-12-31")).toEqual([[{ USD: 42 }, 1], [{}, 0], [undefined, undefined]])
    expect(spent("2027-01-01")).toEqual([[undefined, undefined], [undefined, undefined], [undefined, undefined]])
    expect(memberMonths(null, "2026-12-31").size).toBe(0)
  })

  it("does not carry a verdict into a new month when a limit has no end", () => {
    const limits = [{ layer: "person", period: "daily", currency: "USD", limit: 5, spent: 5, used_percent: 100, state: "reached" }]
    const state = (today: string) => memberMonths({ budget: { month: "2026-12", members: [{ user: "bob", limits, limit_state: "reached" }] } } as unknown as Overview, today).get("bob")?.limit_state
    expect(state("2026-12-31")).toBe("reached")
    expect(state("2027-01-01")).toBe("unknown")
  })

  it("does not fall back to the limits of groups while others are unread", () => {
    const groups: Group[] = [{ name: "eng", budget: { USD: 10 } }]
    const limit = (extra: Partial<Person>) => memberMonthlyLimits([{ user: "a", name: "a", groups: ["eng"], ...extra }], groups).get("a")
    expect(limit({})?.limit).toBe(10)
    expect(limit({ groups_unknown: true, monthly_budget_unknown: true })).toMatchObject({ limit: null, unknown: true })
    expect(limit({ groups_unknown: true })).toMatchObject({ limit: null })
  })
})
