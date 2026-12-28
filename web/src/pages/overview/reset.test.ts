import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import OverviewPage from "../overview"
import { memberMonths } from "./overview-data"

// Only what the page hands to the table matters here, so nothing is drawn.
vi.mock("@/components/portal", () => ({ PortalPage: () => null, PortalErrorView: () => null }))
vi.mock("./overview-data", async (load) => {
  const real = await load<typeof import("./overview-data")>()
  return { ...real, memberMonths: vi.fn(real.memberMonths) }
})

const hour = 3_600_000

it.each([
  ["a daily limit, then a weekly one", "2026-06-20T12:00:00Z", { daily: "2026-06-21T00:00:00Z", weekly: "2026-06-22T00:00:00Z" },
    [[12, ["unknown", "reached"]], [24, ["unknown", "unknown"]]]],
  // One timer cannot wait for longer than 24 days.
  ["a monthly limit at the end of a long month", "2026-07-01T12:00:00Z", { monthly: "2026-08-01T00:00:00Z" }, [[26 * 24, ["reached"]], [5 * 24, ["unknown"]]]],
] as const)("stops calling a limit reached when its period ends, while nobody touches the page: %s", async (_, now, periods, steps) => {
  onTestFinished(() => { vi.useRealTimers(); vi.unstubAllGlobals(); vi.restoreAllMocks() })
  vi.useFakeTimers({ now: new Date(now) })
  const document = Object.assign(new EventTarget(), { nodeType: 9, body: {}, documentElement: {} })
  vi.stubGlobal("document", document)
  vi.stubGlobal("window", Object.assign(new EventTarget(), {
    document, location: new URL("https://portal.invalid/overview?from=2026-06-01&to=2026-06-07"), history: { replaceState: vi.fn() },
    HTMLIFrameElement: class {}, setTimeout, clearTimeout,
  }))
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  const limit = (period: string, resets_at: string) => ({ layer: "person", period, currency: "USD", limit: 5, spent: 5, held: 0, used_percent: 100, state: "reached", unpriced_requests: 0, resets_at })
  const answers: Record<string, unknown> = {
    "/admin/api/overview/status": { people: [{ user: "bob", name: "Bob" }], groups: [], accounts: [] },
    "/admin/api/overview": { calls: 1, by_person: [], service_accounts_needing_owner: [], budget: { month: now.slice(0, 7), near_budget: [], members: [
      { user: "bob", spent: { USD: 5 }, pending_cost_rows: 0, limit_state: "reached", limits: Object.entries(periods).map(([period, at]) => limit(period, at)) }] } },
    "/admin/api/stats/flows": { flows: [], accounts: [], failovers: [], alerts: [], probes: 0 },
  }
  vi.spyOn(portal, "usePortal").mockImplementation((path) =>
    ({ data: answers[(path ?? "").split("?")[0]] as never, error: null, loading: false, refreshing: false, reload: vi.fn() }))
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as unknown as HTMLElement)
  await act(async () => root.render(createElement(I18nProvider, { children: createElement(OverviewPage, { hash: "" }) })))
  const states = () => vi.mocked(memberMonths).mock.results.at(-1)?.value.get("bob")?.limits?.map((l: { state: string }) => l.state)
  expect(states()).toEqual(Object.keys(periods).map(() => "reached"))
  for (const [hours, want] of steps) {
    await act(async () => { vi.advanceTimersByTime(hours * hour + 2000) })
    expect(states()).toEqual(want)
  }
  await act(async () => root.unmount())
  expect(vi.getTimerCount()).toBe(0)
})
