import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { SubscriptionDecision } from "./subscription-decision"
import { approvalStatus, withoutDistribution } from "./approval-status"
import { ReportAccounts, reportPage, reportRefreshDelay, refreshingUsage } from "./subscription-providers"
import { ProviderPicker } from "./options"
import type { Account, Subscription } from "./contract"
const address = vi.hoisted(() => vi.fn(() => ({ id: "" })))
vi.mock("@/components/side-panel", () => ({
  usePanelAddress: address,
  SidePanel: () => null,
  PanelFooter: () => null,
}))

afterEach(() => { vi.unstubAllGlobals(); address.mockClear() })

const sub: Subscription = {
  state: "approved", plan: { provider: "Studio" }, revision: 1, notice: "", current_notice_sha256: "demo",
  subscription_id: "sub_12345678",
}
function show(id: string, decision = sub) {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const account = { id, name: "Studio", revision: 1, subscription: decision } as Account
  return renderToStaticMarkup(h(I18nProvider, {
    children: h(SubscriptionDecision, { account, decision, refresh: vi.fn(), blocked: false }),
  }))
}
it("never reuses a pending withdrawal address for another account with the same name", () => {
  show("east")
  show("west")
  expect(address.mock.calls[0]).not.toEqual(address.mock.calls[1])
})
it("distinguishes invalidated access from first approval even while the preview loads", () => {
  expect(show("east", { ...sub, state: "none", approved_at: "2026-01-01" })).toContain("Approval expired")
  expect(show("west", { ...sub, state: "none" })).toContain("Awaiting approval")
})
it("keeps management of existing reports out of the new account picker", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const picker = h(ProviderPicker, { accounts: [], presets: [], current: "", change: vi.fn() })
  expect(renderToStaticMarkup(h(I18nProvider, { children: picker }))).not.toContain("Subscription providers")
})
it("prioritizes a provider restriction over historical approval and invalidation", () => {
  expect(approvalStatus({ ...sub, restricted: "terms" })).toBe("restricted")
  expect(approvalStatus({ state: "none", approved_at: "2026-01-01", restricted: "terms" })).toBe("restricted")
})
it("clears only the pending actions when switching accounts", () => {
  const query = new URLSearchParams("state=review&distribution=review&distribution.a=withdraw&distribution.b=review&inPool=sales")
  withoutDistribution(query)
  expect(query.toString()).toBe("state=review&inPool=sales")
})
it("keeps one shared report label when more than one account draws from the allowance", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const accounts = Array.from({ length: 20 }, (_, i) => ({ id: "a" + i, name: "Team " + i }))
  const report = { source: "studio", account_ids: accounts.map(a => a.id), missing: 0 }
  const body = renderToStaticMarkup(h(I18nProvider, { children: h(ReportAccounts, { accounts, report }) }))
  expect(body).toContain("<summary")
  expect(body).toContain("studio · Shared by 20 accounts</summary>")
  expect(body).toContain("Team 19")
})

it("identifies the right same-name account even when a report has only one member", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const accounts = ["east", "west"].map(id => ({ id, name: "Studio" }))
  const report = { source: "studio", account_ids: ["west"], missing: 0 }
  const body = renderToStaticMarkup(h(I18nProvider, { children: h(ReportAccounts, { accounts, report }) }))
  expect(body).toContain("Studio · west")
  expect(body).not.toContain("east")
})

it("refreshes at the first upcoming reset, grant expiry or report deadline using server time", () => {
  const at = (minute: number) => new Date(Date.UTC(2026, 11, 28, 10, minute)).toISOString()
  const usage = {
    state: "ok" as const, valid_until: at(8), reset_count: 1,
    resets: [{ id: "credit", count: 1, covers: ["day"], available: true, expires_at: at(3) }],
    windows: [{ id: "day", kind: "fixed" as const, unit: "tokens" as const, end: at(5), used: 1, total: 5, remaining: 4,
      expired: false, blocked: false, pace_points: null, per_hour: null }],
  }
  const next = (minute: number) => reportRefreshDelay([{ checked_at: at(minute), usage }])
  expect(next(1)).toBe(120000)
  expect(next(3)).toBe(120000)
  expect(next(6)).toBe(120000)
  expect(next(9)).toBeUndefined()
  expect(reportRefreshDelay([{ checked_at: at(1), usage: { ...usage, state: "paused" } }])).toBeUndefined()
})

it("keeps paused and unavailable reports distinct from balances being refreshed", () => {
  const usage = { state: "ok" as const, reset_count: 4, resets: [], observed_at: "2026-12-27T12:00:00Z" }
  expect(refreshingUsage(usage)).toEqual({ state: "loading", reset_count: null, resets: null })
  for (const state of ["paused", "unavailable", "reauth", "stale"] as const) {
    const other = { ...usage, state }
    expect(refreshingUsage(other)).toBe(other)
  }
})

it("can leave the account filter and open the authoritative report", () => {
  const path = reportPage({ id: "west", plugin: "team.usage" })
  expect(path).toBe("/vendors?subscriptions=usage&reports=team.usage&reportID=west")
})
