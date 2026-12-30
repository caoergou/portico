import { createElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import { dayBounds, dayOf, startOfDay } from "@/lib/time"
import { TimeZoneProvider } from "@/lib/time-zone"
import { presetRange } from "../overview/overview-data"
import { Volume } from "../traces"
import { auditPath, period, type Summary, type Trace } from "./data"
import { publicNames, record } from "../usage/data"
import { Details } from "../usage/requests"
import { RequestView } from "./request"
import { Results } from "./results"
import { customDates, moveDays, selectedRange } from "./filters"

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

const trace = (at: number): Trace => ({
  request_id: "r" + at, time: new Date(at).toISOString(), user: "sam", capability: "model:m", requested_model: "m", status: "ok", latency_ms: 5,
})
function draw(node: ReactNode, local: string, locale = "en", utc = false) {
  vi.stubGlobal("localStorage", { getItem: (key: string) => key === "tollarch-time-zone" ? (utc ? "utc" : "") : locale })
  return renderToStaticMarkup(createElement(I18nProvider, null,
    createElement(TimeZoneProvider, { local, children: createElement(TooltipProvider, null, node) })))
}
const list = (rows: Trace[], local: string, locale?: string, utc?: boolean) =>
  draw(createElement(Results, { rows, names: new Map(), open: () => {} }), local, locale, utc)

// The day headings of the list, each with the requests below it.
function groups(html: string) {
  return html.split("<tr").slice(2).reduce<{ day: string; text: string; ids: string[] }[]>((found, tr) => {
    const day = /data-day="([^"]+)"/.exec(tr)?.[1]
    if (day) found.push({ day, text: tr.replace(/^[^>]*>|<[^>]+>/g, "|"), ids: [] })
    else found.at(-1)!.ids.push(/data-request-id="([^"]+)"/.exec(tr)![1])
    return found
  }, [])
}
const ask = (now: number, zone: string) => new URLSearchParams({ range: "today", ...dayBounds(presetRange("today", dayOf(now, zone)), zone) })

describe("Today", () => {
  it.each([
    ["UTC+8 at 10:21", "Asia/Shanghai", "2026-12-23T02:21:10Z", 24],
    ["UTC+8 at 07:00", "Asia/Shanghai", "2026-12-22T23:00:00Z", 24],
    ["UTC", "UTC", "2026-12-23T10:21:00Z", 24],
    ["a half-hour offset", "Asia/Kolkata", "2026-12-22T19:10:00Z", 24],
    ["a day of 23 hours", "America/New_York", "2026-03-08T20:00:00Z", 23],
    ["a day of 25 hours", "America/New_York", "2026-11-02T03:30:00Z", 25],
    ["a day that starts at 01:00", "America/Santiago", "2026-09-06T14:00:00Z", 23],
  ])("returns the rows under its heading: %s", (_, zone, clock, hours) => {
    const now = Date.parse(clock)
    vi.useFakeTimers({ toFake: ["Date"], now })
    // One request every half hour for two and a half days, newest first.
    const rows = Array.from({ length: 120 }, (_, i) => trace(now - i * 1_800_000))
    const { from, to } = period(ask(now, zone))!
    expect((to! - from!) / 3_600_000).toBe(hours)
    const answered = rows.filter((r) => Date.parse(r.time) >= from! && Date.parse(r.time) < to!).map((r) => r.request_id)
    const shown = groups(list(rows, zone))
    expect(shown[0].text).toContain("Today · ")
    expect(shown[1].text).toContain("Yesterday · ")
    expect(shown[0].ids).toEqual(answered)
    expect(answered.length).toBeGreaterThan(0)
    expect(shown.flatMap((g) => g.ids)).toHaveLength(rows.length)
  }, 20_000)

  it("includes the request that the list shows at 02:41 on the same day", () => {
    const now = Date.parse("2026-12-23T02:21:10Z"), at = Date.parse("2026-12-22T18:41:07Z")
    vi.useFakeTimers({ toFake: ["Date"], now })
    const { from, to } = period(ask(now, "Asia/Shanghai"))!
    expect(at >= from! && at < to!).toBe(true)
    const html = list([trace(at)], "Asia/Shanghai", "zh-CN")
    expect(html).toContain("时间（UTC+8）")
    expect(html).toContain(">02:41:07<")
    // Below the desktop width the heading of the day names the zone.
    expect(groups(html)[0].text).toMatch(/今天 · 12 月 23 日 · UTC\+8\|.*\|今天 · 12 月 23 日\|/)
    const utc = list([trace(at)], "Asia/Shanghai", "zh-CN", true)
    expect(utc).toContain("时间（UTC）")
    expect(utc).toContain(">18:41:07<")
    expect(utc).not.toContain("02:41:07")
    expect(groups(utc)[0].text).toContain("昨天 · 12 月 22 日 · UTC|")
  })
})

it("names both offsets in the heading of a day when the clocks change", () => {
  // 1 November in New York: 00:30 is UTC-4, 12:00 is UTC-5.
  const html = list([trace(Date.parse("2026-11-01T17:00:00Z")), trace(Date.parse("2026-11-01T04:30:00Z")), trace(Date.parse("2026-10-31T04:30:00Z"))], "America/New_York")
  expect(groups(html).map((g) => g.text.match(/UTC[^|]*/)?.[0])).toEqual(["UTC-5 / UTC-4", "UTC-4"])
})

it("gives a time on a phone the free space around it to tap, and none of another line", () => {
  const button = /<button[^>]*class="([^"]*)"[^>]*><time/g
  const row: Trace = { ...trace(Date.parse("2026-12-22T18:41:07Z")), attempts: [{ status: "ok" }] }
  const html = list([row], "UTC")
  const classes = [...html.matchAll(button)].map(([, c]) => c.split(" "))
  // The line of the member is above it. Below it are the 12px at the end of the row, or a note.
  const phone = classes.find((c) => c.includes("max-md:after:top-0"))
  expect(phone).toContain("max-md:after:-bottom-3")
  const noted = [...list([{ ...row, status: "unknown" }], "UTC").matchAll(button)].map(([, c]) => c.split(" "))
  expect(noted.some((c) => c.includes("max-md:after:inset-y-0"))).toBe(true)
  for (const c of [...classes, ...noted].flat()) expect(c).not.toMatch(/after:-top-/)
  expect(noted.flat()).not.toContain("max-md:after:-bottom-3")
  expect(html).toMatch(/<td[^>]*class="[^"]*max-md:pb-3/)
  expect(classes.flat()).not.toContain("max-md:after:-inset-y-3.5")
})

it("ends the area to tap an address on a phone at the lines above and below", () => {
  const html = list([{ ...trace(Date.parse("2026-12-22T18:41:07Z")), client_ip: "8.8.8.8", client_ip_location: { country: "US" } }], "UTC")
  const classes = [...html.matchAll(/<button[^>]*class="([^"]*)"[^>]*>8\.8\.8\.8</g)].map(([, c]) => c.split(" "))
  expect(classes.length).toBeGreaterThan(0)
  for (const c of classes) {
    expect(c).toContain("max-md:after:inset-y-0")
    expect(c.join(" ")).not.toMatch(/after:-(inset-y|top|bottom)-/)
  }
})

it("writes one zone in the record of a request, and the member's view of it", () => {
  const at = Date.parse("2026-12-22T18:41:07Z")
  const row: Trace = { ...trace(at), hold: { currency: "USD", amount: 1, held_until: "2026-12-23T18:41:07Z" }, observed: { kind: "ok" } }
  const entry = record({ request_id: "r", time: row.time, capability: "model:m", status: "ok", latency_ms: 5 }, publicNames())
  for (const node of [createElement(RequestView, { row, names: new Map() }), createElement(Details, { row: entry, cost: "$1", embedded: true })]) {
    expect(draw(node, "Asia/Shanghai")).toContain("2026-12-23 02:41:07 UTC+8")
    const utc = draw(node, "Asia/Shanghai", "en", true)
    expect(utc).toContain("2026-12-22 18:41:07 UTC")
    expect(utc).not.toMatch(/UTC\+8|02:41/)
  }
  expect(draw(createElement(RequestView, { row, names: new Map() }), "Asia/Shanghai")).toContain("released 2026-12-24 02:41:07 UTC+8")
})

describe("a link with a date filter", () => {
  const now = Date.parse("2026-12-23T02:21:10Z")
  it("asks for the same requests for every reader, and tells another reader the exact times", () => {
    const link = ask(now, "Asia/Shanghai")
    expect(auditPath(link)).toBe("/admin/api/audit?limit=50&include_config=0&from=2026-12-22T16%3A00%3A00Z&to=2026-12-23T16%3A00%3A00Z")
    expect(auditPath(link, true)).toBe("/admin/api/audit.csv?from=2026-12-22T16%3A00%3A00Z&to=2026-12-23T16%3A00%3A00Z")
    expect(selectedRange(link, dayOf(now, "Asia/Shanghai"), "Asia/Shanghai")).toBe("today")
    expect(selectedRange(link, dayOf(now, "America/New_York"), "America/New_York")).toBe("custom")
    expect(customDates(link, dayOf(now, "America/New_York"), "America/New_York"))
      .toMatchObject({ from: "2026-12-22 11:00:00 UTC-5", to: "2026-12-23 11:00:00 UTC-5" })
    // A reader on the same clock sees days.
    const day = new URLSearchParams({ range: "custom", ...dayBounds({ from: "2026-12-20", to: "2026-12-22" }, "Asia/Shanghai") })
    expect(customDates(day, "2026-12-23", "Asia/Singapore")).toEqual({ from: "2026-12-20", to: "2026-12-22", calendar: { from: "2026-12-20", to: "2026-12-22" } })
  })

  it("keeps the meaning of an old link: its dates are UTC days", () => {
    const old = new URLSearchParams("from=2026-12-23&to=2026-12-23")
    expect(period(old)).toEqual({ from: Date.parse("2026-12-23T00:00:00Z"), to: Date.parse("2026-12-24T00:00:00Z") })
    expect(auditPath(old)).toContain("&from=2026-12-23&to=2026-12-23")
    expect(customDates(old, "2026-12-23", "Asia/Shanghai")).toMatchObject({ from: "2026-12-23 08:00:00 UTC+8", to: "2026-12-24 08:00:00 UTC+8" })
  })

  it("refuses times that the gateway would refuse", () => {
    for (const q of ["from=2026-12-23T00:00", "from=2026-02-29T00:00:00Z", "from=2026-12-23T08:00:00Z&to=2026-12-23T08:00:00Z", "to=now"]) {
      expect(auditPath(new URLSearchParams(q)), q).toBeNull()
    }
  })
})

describe("switching zones", () => {
  const now = Date.parse("2026-12-22T23:00:00Z") // 23 December, 07:00 in UTC+8
  it("keeps the preset and the picked day, on the other clock", () => {
    expect(moveDays(ask(now, "Asia/Shanghai"), now, "Asia/Shanghai", "UTC")).toEqual({ from: "2026-12-22T00:00:00Z", to: "2026-12-23T00:00:00Z" })
    expect(moveDays(ask(now, "UTC"), now, "UTC", "Asia/Shanghai")).toEqual({ from: "2026-12-22T16:00:00Z", to: "2026-12-23T16:00:00Z" })
    const picked = new URLSearchParams({ range: "custom", ...dayBounds({ from: "2026-12-20", to: "2026-12-20" }, "Asia/Shanghai") })
    expect(moveDays(picked, now, "Asia/Shanghai", "UTC")).toEqual({ from: "2026-12-20T00:00:00Z", to: "2026-12-21T00:00:00Z" })
    expect(moveDays(new URLSearchParams("to=2026-12-20"), now, "UTC", "Asia/Shanghai")).toEqual({ to: "2026-12-20T16:00:00Z" })
  })
  it("leaves exact times and an open list alone", () => {
    expect(moveDays(ask(now, "Asia/Kolkata"), now, "Asia/Shanghai", "UTC")).toBeNull()
    expect(moveDays(new URLSearchParams("status=error"), now, "Asia/Shanghai", "UTC")).toBeNull()
  })
})

describe("the volume chart", () => {
  const bars = (from: string, hours: number, size = 1): Summary => ({ calls: hours, failed: 0, unknown: 0, buckets: Array.from({ length: hours / size }, (_, i) => ({
    time: new Date(Date.parse(from) + i * size * 3_600_000).toISOString(), end: new Date(Date.parse(from) + (i + 1) * size * 3_600_000).toISOString(), calls: 1, failed: 0, unknown: 0 })) })
  const chart = (summary: Summary, zone: string, locale?: string) => draw(createElement(Volume, { summary }), zone, locale)
  it("marks midnight where the range crosses a day of the zone", () => {
    const night = bars("2026-12-22T12:00:00Z", 6)
    const html = chart(night, "Asia/Shanghai")
    expect(html.match(/data-midnight="[^"]+"/g)).toEqual(['data-midnight="2026-12-23"'])
    expect(html).toContain(">Midnight<")
    expect(html).toContain("Dec 22 20:00 – Dec 22 21:00 UTC+8")
    expect(chart(night, "UTC")).not.toMatch(/data-midnight|Midnight/)
    // With a half-hour offset, midnight is in the middle of the bar.
    expect(chart(bars("2026-12-22T14:00:00Z", 6), "Asia/Kolkata")).toMatch(/data-midnight="2026-12-23" x1="5" x2="5"/)
    expect(chart(night, "Asia/Shanghai", "zh-CN")).toContain("12 月 22 日 20:00 – 12 月 22 日 21:00 UTC+8")
  })
  it("asks for bars that begin at the reader's midnight when no start is chosen", () => {
    const start = startOfDay("2026-12-23", "Asia/Shanghai")
    expect(auditPath(new URLSearchParams("status=error"), false, 0, null, start)).toContain("&day_start=2026-12-22T16%3A00%3A00.000Z")
    for (const path of [auditPath(new URLSearchParams("from=2026-12-22"), false, 0, null, start), auditPath(new URLSearchParams(), true, 0, null, start)]) {
      expect(path).not.toContain("day_start")
    }
  })
  it("needs no mark when a bar is a whole day, or several", () => {
    expect(chart(bars("2026-12-19T16:00:00Z", 96, 24), "Asia/Shanghai")).not.toContain("data-midnight")
    expect(chart(bars("2026-12-19T16:00:00Z", 144, 72), "Asia/Shanghai")).not.toContain("data-midnight")
  })
  it("shows that a bar of a day or more does not start at midnight", () => {
    const marks = (html: string) => [...html.matchAll(/data-midnight="([^"]+)" x1="([\d.]+)"/g)].map(([, day, x]) => [day, Number(x).toFixed(2)])
    // Days of a reader in UTC+8, opened in New York: every bar starts at 11:00.
    const other = chart(bars("2026-12-19T16:00:00Z", 48, 24), "America/New_York")
    expect(marks(other)).toEqual([["2026-12-20", "5.42"], ["2026-12-21", "5.42"]])
    expect(other).toContain(">Midnight<")
    // The clocks go back on 1 November, so the bars after it start at 23:00.
    expect(marks(chart(bars("2026-10-31T04:00:00Z", 96, 24), "America/New_York"))).toEqual([["2026-11-02", "0.42"], ["2026-11-03", "0.42"]])
    // The day has 23 hours when the clocks go forward: its bar ends at 01:00 of the next day.
    expect(marks(chart(bars("2026-03-07T05:00:00Z", 72, 24), "America/New_York"))).toEqual([["2026-03-09", "9.58"], ["2026-03-10", "9.58"]])
    // A bar of several days has one mark, at its first midnight.
    expect(marks(chart(bars("2026-12-19T16:00:00Z", 72, 72), "UTC"))).toEqual([["2026-12-20", "1.11"]])
  })
})
