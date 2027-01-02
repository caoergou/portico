import { createElement, useState } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import type { GuardrailAlertData } from "@/components/guardrail-alert"
import { setDisplayCurrency } from "@/lib/currency"
import * as portal from "@/lib/portal"
import OverviewPage from "../overview"

const first = "?from=2026-06-01&to=2026-06-07"
const next = "?from=2026-06-11&to=2026-06-11"
const summary = "/admin/api/overview"
const flows = "/admin/api/stats/flows"
const status = "/admin/api/overview/status"
const pendingUrl = "/admin/api/pending"
const retired = [
  "/admin/api/requests?status=pending", "/admin/api/channels", "/admin/api/connections",
  "/admin/api/drift", "/admin/api/people", "/admin/api/entitlements",
]
const overview = {
  from: "2026-06-01", to: "2026-06-07", calls: 1, cost: { USD: 14 }, pending_cost_rows: 0,
  errors: 0, error_rate: 0, active_people: 1, daily: [], by_group: [], by_capability: [], by_person: [],
  pending_requests: 0, held_tools: 0, service_accounts_needing_owner: [], budget: { near_budget: [] },
}
const nextOverview = { ...overview, from: "2026-06-11", to: "2026-06-11", cost: { USD: 91 } }
const stats = { alerts: [], accounts: [], failovers: [], flows: [], probes: 0 }
const statusBase = {
  channels: [], channel_status: {}, preset_credentials: {}, accounts: [], people: [], groups: [],
  pending_requests: 1, drifted_count: 0,
}
const pendingBase = {
  actionable: [{ kind: "access_request", id: "r1" }],
  watch: [],
  unknown: [],
}
const responses = {
  [summary + first]: overview, [flows + first]: stats, [status]: statusBase, [pendingUrl]: pendingBase,
}

afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers(); setDisplayCurrency(null) })

type Frame = { answers: Record<string, unknown>; refreshing?: string[] }

function page(answers: Record<string, unknown>, navigate = false, updates: Frame[] = []) {
  const location = new URL("https://portal.invalid/overview" + first)
  vi.stubGlobal("window", { location })
  const reads = vi.spyOn(portal, "usePortal").mockImplementation(function useRead(path, _delay, validate) {
    // Advance the reads together without remounting the page.
    const [step, advance] = useState(0)
    if (navigate && !step && path === summary + first) location.search = next
    if (step < updates.length || (navigate && !step)) advance(step + 1)
    const frame = updates[step - 1]
    let value = path && (frame?.answers ?? answers)[path]
    // As usePortal does with an answer that the page refuses.
    if (value && !(value instanceof Error) && validate && !(validate as (v: unknown) => boolean)(value)) value = new portal.PortalError(200, "refused-shape")
    const refreshing = !!path && !!frame?.refreshing?.includes(path)
    const error = value instanceof Error ? value : null
    return { data: error ? undefined : value, error, loading: value === undefined, refreshing, reload: vi.fn() }
  })
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(OverviewPage, { hash: "" }) }))
  return { html, paths: reads.mock.calls.map(([path]) => path) }
}

it("subscribes to only lean reads on mount without fetching full directories", () => {
  const { paths, html } = page({})
  expect(new Set(paths)).toEqual(new Set([summary + first, flows + first, status, pendingUrl]))
  for (const path of retired) expect(paths).not.toContain(path)
  expect(html).toContain('aria-busy="true"')
  expect(html).toContain('data-testid="overview-page"')
  // The last hour stands on System health, which it is about.
  expect(html).not.toContain('data-testid="live-strip"')
})

it("keeps the last complete chart and its daily divisor until both new answers arrive", () => {
  const { paths, html } = page({ ...responses, [summary + next]: nextOverview }, true)
  expect(new Set(paths)).toEqual(new Set([summary + first, flows + first, status, pendingUrl, summary + next, flows + next]))
  expect(html).toContain("$14.00")
  expect(html).toContain("$2.00")
  expect(html).not.toContain("$91.00")
  expect(html).toContain('href="/inbox"')
  expect(html).toContain("1 pending item awaits your review.")
  expect(html.match(/data-refresh="/g)).toHaveLength(1)
  expect(html).toContain('role="status"')
  expect(html).not.toContain('data-slot="skeleton"')
})

it("replaces the chart when the new range is complete", () => {
  const { html } = page({ ...responses, [summary + next]: nextOverview, [flows + next]: stats }, true)
  expect(html).toContain("$91.00")
  expect(html).not.toContain("$14.00")
  expect(html).not.toContain('role="status"')
})

it("hides the previous chart and pending details when the session expires", () => {
  const { html } = page({ ...responses, [flows + next]: new portal.PortalError(401, "session-expired") }, true)
  expect(html).toBe("")
  const statusExpired = page({ ...responses, [status]: new portal.PortalError(401, "status-expired") }).html
  expect(statusExpired).toBe("")
})

it("drops the old chart on refusal and exposes the request ID", () => {
  const { html } = page({ ...responses, [flows + next]: new portal.PortalError(403, "range-denied") }, true)
  expect(html).not.toContain("$14.00")
  expect(html).toContain("range-denied")
})

it("keeps the rest of Overview usable when the daily trend is malformed", () => {
  for (const daily of [[null], [undefined], 2, {}]) {
    const { html } = page({ ...responses, [summary + first]: { ...overview, daily: daily as never } })
    expect(html).toContain('data-testid="overview-page"')
    expect(html).toContain("Could not display the spending chart.")
    expect(html).toContain("$14.00")
  }
})

it("keeps the chart and inbox banner usable when compact status projection fails", () => {
  const { html } = page({
    ...responses,
    [summary + first]: { ...overview, pending_requests: 1 },
    [status]: new portal.PortalError(503, "status-failed"),
  })
  expect(html).toContain("status-failed")
  expect(html).toContain("$14.00")
  expect(html).toContain('href="/inbox"')
})

it("offers a retry when the pending items cannot be read, once when the status fails too", () => {
  const failed = new portal.PortalError(503, "pending-failed")
  const alone = page({ ...responses, [pendingUrl]: failed }).html
  expect(alone).toContain("pending-failed")
  expect(alone).toContain("Some pending items could not be checked.")
  const both = page({ ...responses, [pendingUrl]: failed, [status]: new portal.PortalError(503, "status-failed") }).html
  expect(both).toContain("status-failed")
  expect(both).not.toContain("pending-failed")
  expect(both).toContain("Some pending items could not be checked.")
})

it.each(["overview", "flows"])("keeps cached statistics paired when %s renews first", (earlier) => {
  const data = (calls: number, model: string) => ({
    ...responses,
    [summary + first]: { ...overview, calls, cost: { USD: calls } },
    // Two providers answered, so the page draws the chart with the model names.
    [flows + first]: { ...stats, flows: [{ group: "team", model, connection: "a", calls, outcome: "ok" }],
      served_by: [{ name: "Provider A", calls }, { name: "Provider B", calls: 1 }] },
  })
  const cached = data(84, "PreviousModel")
  const fresh = data(98, "CurrentModel")
  const pair = [summary + first, flows + first]
  const [done, pending] = earlier === "overview" ? pair : pair.toReversed()
  const updates = [
    { answers: cached, refreshing: pair },
    { answers: { ...cached, [done]: fresh[done] }, refreshing: [pending] },
  ]
  const held = page(cached, false, updates).html
  expect(held).toContain("$84.00")
  expect(held).toContain("PreviousModel")
  expect(held).not.toContain("$98.00")
  expect(held).not.toContain("CurrentModel")
  expect(held).toContain('role="status"')
  const final = page(cached, false, [...updates, { answers: fresh }]).html
  expect(final).toContain("$98.00")
  expect(final).toContain("CurrentModel")
  expect(final).not.toContain('role="status"')
})

it("discards a cached pair immediately if one refresh is denied", () => {
  const denied = { ...responses, [flows + first]: new portal.PortalError(403, "refresh-denied") }
  const { html } = page(responses, false, [{ answers: denied, refreshing: [summary + first] }])
  expect(html).toContain("refresh-denied")
  expect(html).not.toContain("$14.00")
  expect(html).not.toContain('role="status"')
})

const empty = { ...responses, [status]: { ...statusBase, pending_requests: 0 }, [pendingUrl]: { actionable: [], watch: [], unknown: [] } }

it("exposes partial status projection loading and failure without hiding overview spend or fabricating zero providers", () => {
  const loading = page({ ...empty, [status]: undefined }).html
  expect(loading).not.toContain('data-testid="overview-inbox-banner"')
  expect(loading).not.toContain("No providers connected yet")
  expect(loading).toContain("$14.00")
  const failed = page({ ...empty, [status]: new portal.PortalError(503, "missing-status") }).html
  expect(failed).toContain("missing-status")
  expect(failed).not.toContain("No providers connected yet")
  expect(failed).toContain("$14.00")
})

it("shows inbox banner on known pending work, omits banner when empty, and avoids duplicate empty members card when calls === 0", () => {
  const failed = page({
    ...responses,
    [summary + first]: { ...overview, pending_requests: 1 },
    [status]: new portal.PortalError(503, "accounts-failed"),
  }).html
  expect(failed).toContain('href="/inbox"')
  expect(failed).toContain("accounts-failed")
  expect(page(empty).html).not.toContain('href="/inbox"')
  const quiet = page({ ...empty, [summary + first]: { ...overview, calls: 0 } }).html
  expect(quiet).toContain("No requests in this range")
  expect(quiet).not.toContain("Spend by member")
  expect(quiet).not.toContain("Routes and priorities")
})

it("draws the request routes only when two or more providers answered, and never folds them", () => {
  const flow = { group: "team", model: "OnlyModel", connection: "a", calls: 4, outcome: "ok" }
  const unsent = { group: "team", model: "OnlyModel", connection: "", calls: 2, outcome: "unsent", cause: "format" }
  const withProviders = (served: { name: string; calls: number }[], rows = [flow]) =>
    page({ ...responses, [summary + first]: { ...overview, calls: 6 }, [flows + first]: { ...stats, flows: rows, served_by: served } }).html

  const one = withProviders([{ name: "Solo Labs", calls: 4 }], [flow, unsent])
  expect(one).not.toContain("<details")
  expect(one).not.toContain("Request routes")
  expect(one).not.toContain("OnlyModel")
  expect(one).toContain("4 requests went to Solo Labs, the only provider that answered in this range.")
  // Requests that reached no provider keep the gateway's cause.
  expect(one).toContain("2 more were never sent to a provider: Format not supported 2")
  // Nothing has answered yet, and the card says why.
  expect(withProviders([], [{ ...flow, outcome: "running" }])).toContain("4 more are still running")

  const two = withProviders([{ name: "Solo Labs", calls: 3 }, { name: "Second", calls: 1 }])
  expect(two).not.toContain("<details")
  expect(two).toContain("Request routes")
  expect(two).toContain("Request route map")
})

it("reports no providers connected instead of healthy when zero providers exist and surfaces paused provider alerts (#312)", async () => {
  const zeroHtml = page({ ...empty, [summary + first]: { ...overview, calls: 0 } }).html
  expect(zeroHtml).toContain("No providers connected yet")
  expect(zeroHtml).toContain('href="/vendors/new"')
  expect(zeroHtml).not.toContain("All providers healthy")

  const pausedAlert = {
    connection: "demo-anthropic",
    name: "Demo Anthropic Primary",
    model: "demo-haiku-4-5",
    state: "disabled",
    remaining_seconds: 0,
    direct_fails: true,
    fixed_names: [],
    backups: [],
    members_affected: true,
  }
  const pausedHtml = page({
    ...empty,
    [status]: {
      ...statusBase,
      pending_requests: 0,
      accounts: [{ id: "demo-anthropic", name: "Demo Anthropic Primary", deployments: [{ id: "d1", public_model: "demo-haiku-4-5", enabled: false }] }],
      channels: [{ id: "d1", name: "Demo Anthropic Primary", public_model: "demo-haiku-4-5", enabled: false, connection_id: "demo-anthropic" }],
      channel_status: { d1: { state: "disabled", connection_id: "demo-anthropic" } },
    },
    [flows + first]: { ...stats, alerts: [pausedAlert] },
  }).html
  expect(pausedHtml).toContain("Demo Anthropic Primary")
  expect(pausedHtml).toContain("demo-haiku-4-5")
  expect(pausedHtml).toContain("Requests to demo-haiku-4-5 fail")
  // The word that Providers and System health use for it.
  expect(pausedHtml).toContain("Disabled")
  expect(pausedHtml).not.toContain("Paused")
  expect(pausedHtml).not.toContain("All providers healthy")
})

it("refuses a status answer without its lists instead of showing an installation without providers", () => {
  const { html } = page({ ...responses, [status]: { ...statusBase, accounts: undefined, pending_requests: 0 } })
  expect(html).toContain("refused-shape")
  expect(html).not.toContain("No providers connected yet")
  expect(html).toContain("$14.00")
})

it("uses /admin/api/pending for the banner and says when pending work could not be checked", () => {
  const unknown = "Some pending items could not be checked."
  // Unknown actionable kind hides any numeric total.
  const partial = page({ ...responses, [pendingUrl]: { actionable: [{ kind: "route", id: "r1" }], watch: [], unknown: ["access_request"] } }).html
  expect(partial).toContain(unknown)
  expect(partial).not.toContain("await your review.")
  // Watch-only unknown kinds do not hide the actionable count.
  const watchOnly = page({ ...responses, [pendingUrl]: { actionable: [{ kind: "access_request", id: "r1" }, { kind: "route", id: "r1" }], watch: [], unknown: ["tool_change"] } }).html
  expect(watchOnly).toContain("2 pending items await your review.")
  expect(watchOnly).not.toContain(unknown)
  // Failed /admin/api/pending never claims zero or falls back to status/overview counts.
  const failed = page({ ...responses, [status]: { ...statusBase, pending_requests: 4, drifted_count: 2 }, [pendingUrl]: new portal.PortalError(503, "pending-gone") }).html
  expect(failed).toContain(unknown)
  expect(failed).not.toContain("await your review.")
  // Loading /admin/api/pending shows neither count nor unknown.
  expect(page({ ...responses, [pendingUrl]: undefined }).html).not.toContain(unknown)
  expect(page(responses).html).not.toContain(unknown)
})

it("drops a guardrail notice that the status no longer has, and keeps a compact link instead of the full GuardrailAlert", () => {
  const alert: GuardrailAlertData = { state: "unreadable", enforced: "blocked" }
  const notice = 'data-testid="guardrail-notice"'
  const fullAlert = 'data-testid="guardrail-alert"'
  const old = { ...responses, [summary + first]: { ...overview, guardrail_alert: alert }, [flows + first]: { ...stats, guardrail_alert: alert }, [pendingUrl]: { actionable: [], watch: [], unknown: [] } }
  const none = { ...statusBase, pending_requests: 0 }
  const gone = page({ ...old, [status]: none }).html
  expect(gone).not.toContain("await your review.")
  expect(gone).not.toContain(notice)
  expect(gone).not.toContain(fullAlert)
  for (const shown of [{ ...none, guardrail_alert: alert }, undefined]) {
    const { html } = page({ ...old, [status]: shown })
    expect(html).toContain(notice)
    expect(html).not.toContain(fullAlert)
    expect(html).toContain('href="/inbox"')
  }
})

it("does not go back to the alert of the summary when the status can no longer be read", () => {
  const alert: GuardrailAlertData = { state: "unreadable", enforced: "blocked" }
  const old = { ...responses, [summary + first]: { ...overview, pending_requests: 3, held_tools: 2, guardrail_alert: alert }, [flows + first]: { ...stats, guardrail_alert: alert }, [pendingUrl]: { actionable: [], watch: [], unknown: [] } }
  const failed = { ...old, [status]: new portal.PortalError(503, "status-gone") }
  const { html } = page(old, false, [{ answers: old }, { answers: failed }])
  expect(html).toContain("status-gone")
  expect(html).toContain("$14.00")
  expect(html).not.toContain("await your review.")
  expect(html).not.toContain('data-testid="guardrail-notice"')
  expect(html).not.toContain('data-testid="guardrail-alert"')
  // A pending answer from /admin/api/pending still drives the banner.
  const renewed = { ...failed, [pendingUrl]: { actionable: [{ kind: "access_request", id: "r1" }], watch: [], unknown: [] } }
  const later = page(old, false, [{ answers: old }, { answers: failed }, { answers: renewed }]).html
  expect(later).toContain("1 pending item awaits your review.")
})

const bob = { user: "bob", name: "Bob", groups: ["eng"], monthly_budget: { USD: 100 } as Record<string, number> }
const month = (today: string, budget: object, person: object = bob) => {
  vi.useFakeTimers({ now: new Date(`${today}T12:00:00Z`) })
  return page({
    ...responses,
    [summary + first]: { ...overview, by_person: [{ user: "bob", name: "Bob", calls: 3, cost: { USD: 14 }, pending_cost_rows: 0 }],
      budget: { month: "2026-06", near_budget: [], ...budget } },
    [status]: { ...statusBase, people: [person] },
  }).html
}
const members = [{ user: "bob", spent: { USD: 42 }, pending_cost_rows: 0 }]

it.each(["2026-06-07", "2026-06-20"])("measures a limit with the month's personal spend, not with the range (today %s)", (today) => {
  // On the 7th the range is the month so far. Its spend includes administrators' tests.
  const html = month(today, { members })
  expect(html).toContain("$42.00 / $100.00")
  expect(html).not.toContain("$14.00 / $100.00")
})

it("does not carry last month's spend into a new month, nor guess a missing one", () => {
  for (const html of [month("2026-07-01", { members }), month("2026-06-20", {})]) {
    expect(html).toContain("No confirmed amount / $100.00")
    expect(html).not.toContain("$42.00")
  }
})

it("counts the same spend once when limits in two currencies are near", () => {
  setDisplayCurrency({ display: "USD", rates: { CNY: 1 / 7 } })
  const near = { user: "bob", name: "Bob" }
  const html = month("2026-06-20", {
    members: [{ user: "bob", spent: { USD: 90 }, pending_cost_rows: 0 }],
    near_budget: [{ ...near, currency: "USD", spent: 90, limit: 100 }, { ...near, currency: "CNY", spent: 630, limit: 700 }],
  }, { ...bob, monthly_budget: { USD: 100, CNY: 700 } })
  expect(html).toContain("$90.00 / $100.00")
  expect(html).not.toContain("$180.00")
})

it("does not present a limit that depends on unread groups", () => {
  const html = month("2026-06-20", { members }, { user: "bob", name: "Bob", groups: ["eng"], groups_unknown: true, monthly_budget_unknown: true })
  expect(html).toContain("Groups could not be read")
  expect(html).toContain("Limit could not be read")
  const personal = month("2026-06-20", { members }, { ...bob, groups_unknown: true })
  expect(personal).toContain("$42.00 / $100.00")
  expect(personal).toContain("Groups could not be read")
})

const near = { layer: "person", period: "monthly", currency: "USD", limit: 100_000_000, spent: 42_000_000, held: 50_000_000, used_percent: 92, state: "near", unpriced_requests: 0 }

it("shows the verdict on a limit that the overview answer has, as Members does", () => {
  const html = month("2026-06-20", { members: [{ ...members[0], limits: [near], limit_state: "near" }] })
  expect(html).toContain("$42.00 / $100.00")
  expect(html).toContain("92% Near limit")
  expect(html).toContain("Another $50.00 is held for requests in progress or without a final cost")
  const pool = { ...near, layer: "group_pool", group: "eng", label: "Engineering" }
  expect(month("2026-06-20", { members: [{ ...members[0], limits: [pool], limit_state: "ok" }] }, { user: "bob", name: "Bob" })).toContain("Shared by Engineering")
})

it("keeps the limit that the gateway chose when the page stays open into a new month, without last month's verdict", () => {
  setDisplayCurrency({ display: "USD", rates: { CNY: 0.14 } })
  const cny = { ...near, currency: "CNY", state: "reached", used_percent: 120, not_counted: { USD: 1 }, resets_at: "2026-07-01T00:00:00Z" }
  const person = { ...bob, monthly_budget: { USD: 250, CNY: 100 } }
  const show = (today: string, limits: object[]) => month(today, { members: [{ ...members[0], limits, limit_state: "reached" }] }, person)
  expect(show("2026-06-30", [cny])).toContain("120% Limit reached · This month")
  for (const row of [cny, { ...cny, resets_at: undefined }]) {
    const html = show("2026-07-01", [row])
    expect(html).toContain("No confirmed amount / $14.00")
    expect(html).toContain("Usage unknown")
    for (const old of ["$250.00", "$42.00", "120%", "Limit reached", "not count"]) expect(html).not.toContain(old)
  }
  // The day ends before the month does, and a pause does not end.
  const day = { ...near, period: "daily", state: "reached", resets_at: "2026-06-20T00:00:00Z" }
  const html = show("2026-06-20", [day, { ...near, state: "ok", used_percent: 42 }])
  expect(html).toContain("Usage unknown · Today")
  expect(html).toContain("$42.00 / $100.00")
  expect(html).not.toContain("Limit reached")
  expect(month("2026-07-01", { members: [{ ...members[0], limits: [{ ...cny, limit: 0, state: "paused" }], limit_state: "paused" }] })).toContain("Spending paused")
})

it("never shows a limit that the gateway could not read as none", () => {
  const free = { user: "bob", name: "Bob" }
  expect(month("2026-06-20", { members: [{ ...members[0], limit_state: "unknown" }] }, free)).toContain("Limit could not be read")
  expect(month("2026-06-20", { members: [{ ...members[0], limit_state: "none" }] }, free)).not.toContain("Limit could not be read")
  expect(month("2026-06-20", { members: [{ ...members[0], limits: [{ ...near, state: "fine" }] }] })).toContain("refused-shape")
})

it("counts the month where the limits do", () => {
  // At noon UTC on the last day of June it is July at UTC+14.
  expect(month("2026-06-30", { members, month_timezone: "Pacific/Kiritimati" })).toContain("No confirmed amount / $100.00")
  expect(month("2026-06-30", { members, month_timezone: "Asia/Shanghai" })).toContain("Budget this month (UTC+8)")
  expect(month("2026-06-30", { members, month_timezone: "Asia/Shanghai" })).toContain("$42.00 / $100.00")
})
