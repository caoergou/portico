import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider, translate } from "@/i18n"
import { PortalError, setPortalKey } from "@/lib/portal"
import { LiveSessions, PauseControl } from "./control"
import { changePause, withPause } from "./pause"
import { livePath, validLive, validPause, type LiveList, type Summary } from "./data"
import { RequestView } from "../traces/request"
import { noEgress, validAudit, type Trace } from "../traces/data"

const session = { id: "a".repeat(64), model: "m-1", source: "header", pause: { revision: 0 } } as Summary
const paused = { revision: 1, paused_until: "2026-12-13T20:00:00Z" }
const origin = "https://portal.invalid"
const signal = new AbortController().signal

afterEach(() => {
  vi.unstubAllGlobals()
  setPortalKey("")
})

it("sends the observed revision and a fixed duration, never a member or a label", async () => {
  const fetch = vi.fn().mockResolvedValueOnce(Response.json(paused)).mockResolvedValueOnce(Response.json({ revision: 2 }))
  vi.stubGlobal("window", { location: { origin } })
  vi.stubGlobal("fetch", fetch)
  const pause = await changePause("portal", session, signal)
  expect(pause).toEqual(paused)
  await changePause("admin", { ...session, pause, user: "sam" }, signal)
  for (const [index, scope, method, body] of [[0, "portal", "POST", { revision: 0, minutes: 15 }],
    [1, "admin", "DELETE", { revision: 1 }]] as const) {
    const [url, init] = fetch.mock.calls[index]
    expect(url).toBe(origin + "/" + scope + "/api/sessions/" + session.id + "/pause")
    expect(init.method).toBe(method)
    expect(init.headers.get("content-type")).toBe("application/json")
    expect(init.credentials).toBe("same-origin")
    expect(JSON.parse(init.body)).toEqual(body)
  }
})

it("hides missing and inferred controls and refuses writes with a personal key", async () => {
  const fetch = vi.fn()
  vi.stubGlobal("fetch", fetch)
  const render = (row: Summary) => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(PauseControl, { focusOnRefresh: vi.fn(), row, scope: "portal", save: vi.fn(), reload: vi.fn() }),
  }))
  expect(render(session)).toContain("Pause new requests for 15 minutes")
  expect(render(session)).toContain("Pause 15 min")
  expect(render({ ...session, pause: paused })).toContain("Resume requests")
  expect(translate("zh-CN", "sessions.pause_short")).toBe("暂停 15 分钟")
  expect(translate("zh-CN", "sessions.pause")).toBe("暂停后续请求 15 分钟")
  // Two sessions of one client, or of none, have names of their own: the client or else the model, and the ID.
  for (const [client, named] of [["codex", "Codex"], [undefined, "m-1"], ["none", "m-1"]] as const)
    expect(render({ ...session, client }), named).toContain(`aria-label="Pause new requests for 15 minutes · ${named} · #aaaaaaaa"`)
  const lockedHtml = render({ ...session, pause: { ...paused, admin_paused: true } })
  expect(lockedHtml).toContain("Paused by policy")
  expect(lockedHtml).toContain("resumes automatically when the timer expires")
  expect(lockedHtml.toLowerCase()).not.toContain("admin")
  for (const row of [{ ...session, pause: undefined }, { ...session, source: "inferred" as const }]) {
    expect(render(row)).toBe("")
    await expect(changePause("portal", row, signal)).rejects.toBeInstanceOf(PortalError)
  }
  setPortalKey("test")
  expect(render(session)).toBe("")
  await expect(changePause("portal", session, signal)).rejects.toBeInstanceOf(PortalError)
  expect(fetch).not.toHaveBeenCalled()
})

it("rejects invalid receipts and never replays a conflict, denial or unknown response", async () => {
  vi.stubGlobal("window", { location: { origin } })
  const fetch = vi.fn()
  vi.stubGlobal("fetch", fetch)
  const headers = { "X-Tollarch-Request-Id": "request" }
  for (const status of [403, 404, 409]) {
    fetch.mockResolvedValueOnce(Response.json({ error: "private" }, { status, headers }))
    await expect(changePause("portal", session, signal)).rejects.toMatchObject({ status, requestId: "request" })
  }
  for (const receipt of [{ revision: 1 }, { ...paused, revision: 0 }, { ...paused, paused_until: "bad" }]) {
    fetch.mockResolvedValueOnce(Response.json(receipt, { headers }))
    await expect(changePause("admin", session, signal)).rejects.toMatchObject({ requestId: "request" })
  }
  expect(fetch).toHaveBeenCalledTimes(6)
})

it("keeps newer receipts over old reads and honors expiry or a withdrawn control", () => {
  for (const revision of [-1, 0.5, Infinity]) expect(validPause({ revision })).toBe(false)
  expect(withPause(session, paused).pause).toEqual(paused)
  const expired = { ...session, pause: { revision: 2 } }
  expect(withPause(expired, paused)).toBe(expired)
  expect(withPause({ ...session, pause: undefined } as Summary, paused).pause).toBeUndefined()
})

it("validates observed activity separately from unconfirmed charges and sends only paging parameters", () => {
  const row: LiveList["sessions"][number] = {
    ...session, model: "alpha", requests: 2, started_at: "2026-12-13T19:30:00Z", last_at: "2026-12-13T19:45:00Z",
    errors: 0, retries: 0, failovers: 0, denied: 0, unpriced_rows: 0, latency_ms: 0, ttft_p50_ms: null,
    cost_microdollars: { USD: 0 }, pending_cost_rows: 1, most_expensive_request_id: null, cache_reports: 0,
    cache_input_reports: 0, cache_input_fraction: null, cache_savings_microdollars: null, cache_savings_pending: 0,
    state: "passive_observed", in_flight: 0, cost_pending: true,
  }
  const valid = (patch: Partial<typeof row>) => validLive({ sessions: [{ ...row, ...patch }], total: 1 })
  expect(valid({})).toBe(true)
  expect(valid({ state: "paused" })).toBe(true)
  expect(valid({ in_flight: 1, pause: undefined })).toBe(true)
  expect(valid({ source: "inferred" })).toBe(false)
  expect(valid({ state: undefined })).toBe(false)
  expect(valid({ cost_pending: false })).toBe(false)
  expect(valid({ in_flight: -1 })).toBe(false)
  expect(valid({ pause: { revision: -1 } })).toBe(false)
  expect(livePath("portal", 0)).toBe("/portal/api/sessions/live?limit=50&offset=0")
  expect(livePath("admin", 1)).toBe("/admin/api/sessions/live?limit=50&offset=50")
})

it("does not mount live queries for a personal key", () => {
  const render = () => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(LiveSessions, { scope: "portal", refresh: 0 }),
  }))
  expect(render()).toContain('data-state="loading"')
  setPortalKey("test")
  expect(render()).toBe("")
})

it("distinguishes confirmed zero outbound calls from missing attempts", () => {
  const row: Trace = { request_id: "report", user: "sam", time: "2026-12-13T19:45:00Z", status: "denied",
    capability: "model:slot", slot_revision: 7, attempts: [] }
  expect(noEgress(row)).toBe(false)
  expect(noEgress({ ...row, microdollars: 0, price_source: "rate_card" })).toBe(false)
  expect(noEgress({ ...row, microdollars: 0, price_source: "no_egress" })).toBe(true)
  expect(noEgress({ ...row, error: "session_paused", cost_pending: true })).toBe(false)
  expect(noEgress({ ...row, error: "session_paused", price_source: "unknown" })).toBe(false)
  expect(noEgress({ ...row, error: "session_paused", dims: [{ dim: "input_tokens", quantity: 1, cost: 0.18 }] })).toBe(false)
  expect(validAudit({ matched: 1, rows: [{ ...row, slot_revision: -1 }] })).toBe(false)
  const html = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(RequestView, { row: { ...row, error: "session_paused", cause: "paused", charge: "not_billed", cost_status: "not_billed", observed: { kind: "not_sent" } }, names: new Map() }),
  }))
  expect(html).toContain("Not sent to a provider")
  expect(html).toContain("Session paused")
  expect(html).toContain("Not billed")
})
