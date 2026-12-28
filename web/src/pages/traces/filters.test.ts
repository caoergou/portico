import { act, createElement, StrictMode, useEffect, useRef } from "react"
import { createRoot } from "react-dom/client"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it, onTestFinished, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { SessionContext } from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import { PortalReads } from "@/lib/portal-reads"
// The page loads the calendar on demand. Loading it here keeps that work out of
// the tests: started by one, it ran in the time limit of the next.
import "@/components/period-calendar"
import { presetRange } from "../overview/overview-data"
import Traces, { useRecent } from "../traces"
import { auditPath, type RequestList, type Trace } from "./data"
import { dayBounds } from "@/lib/time"
import { clientChoices, customDates, filterChoices, moveDays, validCatalog } from "./filters"

const alpha: Trace = {
  request_id: "one", time: "2026-12-01T00:00:00Z", user: "first", capability: "model:managed/alpha", status: "ok",
  attempts: [{ status: "ok", connection_id: "a", supplier_name: "First" }],
}
const beta: Trace = {
  ...alpha, request_id: "two", requested_model: "beta", status: "error",
  attempts: [{ status: "error", connection_id: "b", supplier_name: "Second" }],
}

it("includes the directory on a filtered bookmark without overwriting useful historical names", () => {
  const catalog = { connections: [
    { id: "a", name: "First", deployments: [{ id: "east", public_model: "alpha", enabled: true }] },
    { id: "b", name: "b", deployments: [{ id: "west", public_model: "beta", enabled: true }] },
  ] }
  expect(validCatalog(catalog)).toBe(true)
  expect(validCatalog({ connections: [{ ...catalog.connections[0], deployments: [{}] }] } as typeof catalog)).toBe(false)
  const recorded = { models: ["beta"], accounts: [{ id: "b", name: "Second" }, { id: "historic", name: "historic" }] }
  const options = filterChoices(recorded, catalog)
  expect([...options.models.keys()].sort()).toEqual(["alpha", "beta"])
  expect([...options.accounts]).toEqual([["b", "Second"], ["historic", "historic"], ["a", "First"]])
  expect(filterChoices({ models: [], accounts: [{ id: "b", name: "b" }] }, { connections: [{ ...catalog.connections[1], name: "Renamed" }] })
    .accounts.get("b")).toBe("Renamed")
  expect([...filterChoices(undefined, catalog).models.keys()]).toEqual(["alpha", "beta"])
  expect(filterChoices()).toEqual({ models: new Map(), accounts: new Map() })
})

it("names the active client while loading and when no record has it", () => {
  const name = (id: string) => "name of " + id
  expect([...clientChoices(undefined, "none", name)]).toEqual([["none", "name of none"]])
  expect([...clientChoices(["codex"], "other", name).keys()]).toEqual(["codex", "other"])
  expect([...clientChoices(["codex"], "codex", name).keys()]).toEqual(["codex"])
  expect(clientChoices(undefined, null, name).size).toBe(0)
})

it.each(["today", "7d", "month", "last-month"] as const)("shows the %s preset only for matching UTC bounds", (range) => {
  vi.useFakeTimers({ toFake: ["Date"] })
  onTestFinished(() => { vi.useRealTimers() })
  vi.setSystemTime(new Date("2026-12-13T00:01:00Z"))
  function rendered(query: URLSearchParams) {
    const page = createElement(Traces, { hash: "#traces?" + query, title: "Requests" })
    return renderToStaticMarkup(createElement(I18nProvider, null, createElement(TimeZoneProvider, { local: "UTC", children: page })))
  }
  function selected(query: URLSearchParams) {
    return rendered(query).match(/<button[^>]*data-filter="range"[^>]*>/)?.[0].match(/data-value="([^"]*)"/)?.[1]
  }
  const activeHtml = rendered(new URLSearchParams({ range, ...presetRange(range, "2026-12-13") }))
  expect(activeHtml.match(/<button[^>]*data-filter="range"[^>]*>/)?.[0].match(/data-value="([^"]*)"/)?.[1]).toBe(range)
  if (range === "last-month") expect(activeHtml).toContain("Last month")
  // last-month 在同一自然月内不会跨日失效，需跨月构造过期区间。
  const staleDay = range === "last-month" ? "2026-11-30" : "2026-12-12"
  const previous = presetRange(range, staleDay)
  const stale = new URLSearchParams({ range, ...previous })
  expect.soft(selected(stale)).toBe("custom")
  expect.soft(customDates(stale, "2026-12-13", "UTC")?.calendar).toEqual(previous)
  const bounds = new URLSearchParams(previous).toString()
  expect(auditPath(stale)).toBe("/admin/api/audit?limit=50&include_config=0&" + bounds)
  expect(auditPath(stale, true)).toBe("/admin/api/audit.csv?" + bounds)
  const unbounded = new URLSearchParams({ range })
  expect.soft(selected(unbounded)).toBe("")
  expect(auditPath(unbounded)).toBe("/admin/api/audit?limit=50&include_config=0")
  expect(auditPath(unbounded, true)).toBe("/admin/api/audit.csv")
  expect(selected(new URLSearchParams({ range, from: previous.from }))).toBe("custom")
  expect(selected(new URLSearchParams({ range, from: "oops", to: previous.to }))).toBe("custom")

  const defaultHtml = rendered(new URLSearchParams())
  expect(defaultHtml.match(/<button[^>]*data-filter="range"[^>]*>/)?.[0].match(/data-value="([^"]*)"/)?.[1]).toBe("7d")
  expect(defaultHtml).toContain("Last 7 days")
  const allHtml = rendered(new URLSearchParams({ range: "all" }))
  expect(allHtml.match(/<button[^>]*data-filter="range"[^>]*>/)?.[0].match(/data-value="([^"]*)"/)?.[1]).toBe("")
  expect(allHtml).toContain("All dates")

  const crossMonthNow = Date.parse("2026-12-01T00:30:00Z")
  const utcSaved = new URLSearchParams({ range, ...dayBounds(presetRange(range, "2026-12-01"), "UTC") })
  expect(moveDays(utcSaved, crossMonthNow, "UTC", "America/New_York"))
    .toEqual(dayBounds(presetRange(range, "2026-11-30"), "America/New_York"))
})

it("anchors the calendar without silently repairing invalid links or narrowing open UTC intervals", () => {
  const today = "2026-12-13"
  expect(customDates(new URLSearchParams(), today, "UTC")).toBeNull()
  const blank = new URLSearchParams("range=custom&status=ok")
  expect(customDates(blank, today, "UTC")?.calendar).toEqual({ from: today, to: today })
  expect(auditPath(blank, true)).toBe("/admin/api/audit.csv?status=ok")
  for (const value of ["from=2026-02-29", "to=oops", "from=2026-12-02&to=2026-12-01&range=today"]) {
    const invalid = new URLSearchParams(value)
    expect(customDates(invalid, today, "UTC")?.calendar).toEqual({ from: today, to: today })
    expect(auditPath(invalid)).toBeNull()
    expect(auditPath(invalid, true)).toBeNull()
  }
  const from = "2024-02-29", to = "2024-03-05"
  const partial = new URLSearchParams({ from })
  expect(customDates(partial, today, "UTC")).toEqual({ from, to: "", calendar: { from, to: from } })
  expect(auditPath(partial, true)).toBe("/admin/api/audit.csv?from=" + from)
  const full = new URLSearchParams({ from, to })
  expect(customDates(full, today, "UTC")?.calendar).toEqual({ from, to })
  expect(auditPath(full)).toMatch(/&from=2024-02-29&to=2024-03-05$/)
  for (const day of ["0000-01-01", "0099-12-31", "9999-12-31"]) {
    const extreme = new URLSearchParams({ from: day, to: day })
    expect(customDates(extreme, today, "UTC")).toEqual({ from: day, to: day, calendar: { from: today, to: today } })
    expect(auditPath(extreme, true)).toBe(`/admin/api/audit.csv?from=${day}&to=${day}`)
  }
})

it("retains choices, never rows, across server filters and drops them on session change or denial", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", new EventTarget())
  vi.stubGlobal("window", { document, location: new URL("https://portal.invalid"), HTMLIFrameElement: class {}, setTimeout, clearTimeout })
  const both = { models: ["alpha", "beta"], accounts: [{ id: "a", name: "First" }, { id: "b", name: "Second" }] }
  const response = (choices: RequestList["choices"], ...rows: Trace[]) => Response.json({
    rows, matched: rows.length, choices, summary: { calls: rows.length, failed: 0, unknown: 0, buckets: [] },
  })
  const send = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(response(both, alpha, beta))
    .mockResolvedValueOnce(response(both, beta))
    .mockResolvedValueOnce(response(both))
    .mockResolvedValueOnce(response({ models: ["alpha"], accounts: [{ id: "a", name: "First" }] }, alpha))
    .mockResolvedValueOnce(new Response(null, { status: 403 }))
  vi.stubGlobal("fetch", send)
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })
  let latest: ReturnType<typeof useRecent>
  function Probe({ query }: { query: string }) {
    const recent = useRecent(auditPath(new URLSearchParams(query)), false, useRef(null))
    useEffect(() => { latest = recent })
    return null
  }
  const first = new PortalReads(vi.fn(), {})
  const render = (query: string, session = first) => act(async () => {
    root.render(createElement(StrictMode, null, createElement(SessionContext.Provider, { value: session }, createElement(Probe, { query }))))
  })
  const current = () => latest
  await render("")
  await render("model=beta&account=b")
  expect(send).toHaveBeenCalledTimes(1)
  await render("status=error&model=beta&account=b")
  expect(current().data).toBeUndefined()
  expect(current().choices!.models).toEqual(["alpha", "beta"])
  await act(async () => vi.advanceTimersByTimeAsync(200))
  expect(current().data?.rows).toEqual([beta])
  await render("user=first&status=denied")
  await act(async () => vi.advanceTimersByTimeAsync(200))
  expect(current().data?.rows).toEqual([])
  expect(current().choices!.accounts).toEqual(both.accounts)
  expect(send).toHaveBeenCalledTimes(3)

  await render("user=first&status=denied", new PortalReads(vi.fn(), {}))
  expect(current().choices!.models).toEqual(["alpha"])
  expect(current().choices!.accounts.map((a) => a.id)).toEqual(["a"])
  await act(async () => current().reload())
  expect(current().choices).toBeUndefined()
  expect(current().error).toMatchObject({ status: 403 })
})
