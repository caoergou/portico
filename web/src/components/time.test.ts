import { createElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { TimeZoneProvider } from "@/lib/time-zone"
import { bothZones, Time, TimeDetails, useRecentZone } from "./time"

afterEach(() => { vi.unstubAllGlobals() })

const value = "2026-12-22T18:41:07Z", now = Date.parse("2026-12-23T02:21:10Z")
function draw(node: ReactNode, local = "Asia/Shanghai", utc = false, locale = "en") {
  vi.stubGlobal("localStorage", { getItem: (key: string) => key === "tollarch-time-zone" ? (utc ? "utc" : "") : locale })
  return renderToStaticMarkup(createElement(I18nProvider, null, createElement(TimeZoneProvider, { local, children: node })))
}
const text = (html: string) => html.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")

it("shows both zones and the age, whatever zone is selected", () => {
  for (const utc of [false, true]) {
    const html = draw(createElement(TimeDetails, { value, now }), "Asia/Shanghai", utc)
    expect(text(html)).toBe("|2026-12-23 02:41:07 UTC+8|2026-12-22 18:41:07 UTC|7 hours ago|")
    expect(html).toContain('aria-label="Copy time"')
  }
  expect(text(draw(createElement(TimeDetails, { value, now }), "Asia/Shanghai", false, "zh-CN"))).toContain("|7 小时前|")
  // Status text is there for the reader before anything is copied.
  expect(draw(createElement(TimeDetails, { value, now }))).toContain('role="status"')
  // A browser in UTC has one clock.
  expect(bothZones(value, "UTC")).toEqual(["2026-12-22 18:41:07 UTC"])
})

it("names the zone when a time stands alone, and offers the details when it is short", () => {
  expect(draw(createElement(Time, { value }))).toBe(`<time dateTime="${value}">2026-12-23 02:41:07 UTC+8</time>`)
  expect(draw(createElement(Time, { value }), "Asia/Shanghai", true)).toContain("2026-12-22 18:41:07 UTC<")
  for (const [form, shown] of [["row", "02:41:07"], ["relative", "7 hours ago"]] as const) {
    const html = draw(createElement(Time, { value, form, now }))
    expect(html).toMatch(/^<button[^>]*type="button"[^>]*aria-haspopup="dialog"|^<button[^>]*aria-haspopup="dialog"/)
    expect(text(html)).toBe(`|${shown}|`)
  }
})

it("names the zone beside a clock time, unless a column header does", () => {
  const at = "2026-12-22T10:41:07Z"
  const shown = (props: object, when = at) => text(draw(createElement(Time, { value: when, form: "relative", now, ...props })))
  expect(shown({})).toBe("|Yesterday 18:41| UTC+8|")
  expect(draw(createElement(Time, { value: at, form: "relative", now, zone: "md:hidden" }))).toContain('<span class="md:hidden"> UTC+8</span>')
  // Hours, days and dates have no clock to name.
  expect(shown({}, "2026-12-23T00:21:10Z")).toBe("|2 hours ago|")
  expect(shown({}, "2026-12-20T00:21:10Z")).toBe("|3 days ago|")
  expect(draw(createElement(Time, { value: at, form: "list" }))).toBe(`<time dateTime="${at}">2026-12-22 18:41:07</time>`)
})

it("names every offset that \"yesterday\" can have", () => {
  const Zone = ({ now }: { now: number }) => useRecentZone(now)
  // Monday 23:00 in New York; Sunday began in UTC-4, 48 hours before.
  expect(draw(createElement(Zone, { now: Date.parse("2026-11-03T04:00:00Z") }), "America/New_York")).toBe("UTC-4 / UTC-5")
  expect(draw(createElement(Zone, { now: Date.parse("2026-11-04T04:00:00Z") }), "America/New_York")).toBe("UTC-5")
})
