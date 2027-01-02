import { createElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import Usage from "../usage"
import Traces from "../traces"
import { backFromList, Sessions, SessionSwitch, sessionMode, sessionState } from "./view"

const capturedButtons: Array<{ children?: ReactNode; onClick?: () => void }> = []
const capturedTabs: Array<{ onChange?: (id: string) => void; active?: string }> = []

vi.mock("@/components/ui/button", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/ui/button")>()
  return {
    ...actual,
    Button: (props: Parameters<typeof actual.Button>[0]) => {
      capturedButtons.push(props as { children?: ReactNode; onClick?: () => void })
      return actual.Button(props)
    },
  }
})

vi.mock("@/components/portal", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/portal")>()
  return {
    ...actual,
    PortalTabs: (props: Parameters<typeof actual.PortalTabs>[0]) => {
      capturedTabs.push({ onChange: props.onChange, active: props.active })
      return actual.PortalTabs(props)
    },
  }
})

vi.mock("@/components/ui/sheet", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/ui/sheet")>()
  return {
    ...actual,
    Sheet: ({ open, children }: { open?: boolean; children?: ReactNode }) =>
      open ? createElement("div", { "data-testid": "mock-sheet" }, children) : null,
    SheetContent: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
    SheetHeader: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
    SheetTitle: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
    SheetDescription: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
    SheetClose: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
  }
})

afterEach(() => {
  capturedButtons.length = 0
  capturedTabs.length = 0
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe("request view selection", () => {
  it.each(["usage", "traces"])("preserves the original request page and filters on %s", page => {
    const hash = "#" + page + "?id=abc%2Bdef&model=test"
    const tasks = hash + "&view=sessions"
    const render = (value: string) => renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(page === "usage" ? Usage : Traces, { hash: value, title: "" }),
    }))
    expect(sessionMode(tasks).requestKey).toBe(sessionMode(hash).requestKey)
    const requests = render(hash)
    expect(requests).toContain("Individual requests")
    expect(requests).toContain("Task sessions")
    expect(requests).not.toContain('data-testid="sessions"')
    const sessions = render(tasks)
    expect(sessions).toContain('data-testid="sessions"')
    expect(sessions).toContain('data-state="loading"')
    expect(sessions).toContain('aria-pressed="false"')
    expect(sessions).not.toContain('type="search"')
  })

  it("keeps ownership out of member rows, and service accounts distinct from namesakes", () => {
    const row = { id: "task", source: "client_native", model: "a/b", principal_kind: "service", service_account: { name: "报表任务" },
      user: "runner", client: "claude-code", requests: 8, last_at: "2026-12-12T01:00:00Z", cache_input_fraction: 0.25,
      cost_microdollars: { USD: 5 }, pending_cost_rows: 1 }
    const api = vi.spyOn(portal, "usePortal").mockReturnValue({
      loading: false, error: null, data: { sessions: [row], total: 51 }, reload: vi.fn(),
    })
    vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
    const render = (names?: Map<string, string>) => renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(Sessions, { names, scope: names ? "admin" : "portal", request: vi.fn() }),
    }))
    const member = render()
    expect(api.mock.calls[0][0]).toMatch(/^\/portal\/api\/sessions\?from=/)
    expect(member).not.toContain("runner")
    for (const text of ["客户端会话", "$0.000005", "1 笔费用未知", "25%", "51", "下一页", "Claude Code"]) expect(member).toContain(text)
    expect(member).not.toContain("claude-code")
    const admin = render(new Map([["runner", "Sam"]]))
    expect(api.mock.calls[1][0]).toMatch(/^\/admin\/api\/sessions\?from=/)
    expect(admin).toContain("报表任务 · 服务账号")
    expect(admin).not.toContain("Sam")
  })
})

it("restores the selected range, inference and page on forward within this document only", () => {
  const filter = { from: "2026-01-01", to: "2026-01-31", infer: true }
  const api = vi.spyOn(portal, "usePortal")
  const show = (originTime: number) => {
    vi.stubGlobal("history", { state: { originTime, sessionView: { filter, page: 2 } } })
    renderToStaticMarkup(createElement(I18nProvider, { children: createElement(TimeZoneProvider, { local: "UTC", children: createElement(Sessions, { scope: "portal", request: vi.fn() }) }) }))
    return api.mock.lastCall?.[0]
  }
  expect(show(performance.timeOrigin)).toContain("from=2026-01-01T00%3A00%3A00Z&to=2026-02-01T00%3A00%3A00Z&limit=50&offset=100&infer=1")
  expect(show(performance.timeOrigin - 1)).toMatch(/offset=0$/)
})

it("returns directly to individual requests after a reload on a nested step", () => {
  expect(backFromList({ sessionList: true })).toBe(true)
  expect(backFromList({ sessionList: true, sessionView: { selection: { id: "task", step: "request" } } })).toBe(false)
  expect(backFromList(null)).toBe(false)
})

it("keeps nested history separate when a filter changes after reloading a step", () => {
  const list = { filter: { from: "2026-01-01", to: "2026-01-31", infer: false }, page: 0 }
  const root = sessionState({ sessionList: true }, list)
  const step = sessionState(root, { ...list, selection: { id: "task", step: "request" } })
  const filtered = { ...list, filter: { ...list.filter, infer: true } }
  expect(backFromList(sessionState(root, filtered))).toBe(true)
  expect(backFromList(sessionState(step, filtered))).toBe(false)
  // Also handle nested history written by the previous version.
  expect(backFromList(sessionState({ ...step, sessionList: true }, filtered))).toBe(false)
})

it("pops the pushed step when returning to timeline instead of stacking a duplicate timeline entry", () => {
  const list = { filter: { from: "2026-01-01", to: "2026-01-31", infer: false }, page: 0 }
  const root = sessionState({ sessionList: true }, list)
  const timeline = sessionState(root, { ...list, selection: { id: "task" } })
  expect(timeline.stepFromTimeline).toBe(false)
  const step = sessionState(timeline, { ...list, selection: { id: "task", step: "req-1" } })
  expect(step.stepFromTimeline).toBe(true)
  expect(backFromList(step)).toBe(false)
  // 从步骤直接替换跳转到另一步或直接打开步骤时，不标记为来自时间线。
  expect(sessionState(step, { ...list, selection: { id: "task", step: "req-2" } }).stepFromTimeline).toBe(false)
  expect(sessionState(timeline, { ...list, selection: { id: "task", step: "req-1" } }, true).stepFromTimeline).toBe(false)
  expect(sessionState(step, { ...list, selection: { id: "task", step: "req-1" } }, true).stepFromTimeline).toBe(true)

  const row = {
    id: "task", source: "client_native", model: "a/b", user: "u1", client: "claude-code",
    requests: 1, last_at: "2026-01-10T01:00:00Z", cache_input_fraction: 0.25,
    cost_microdollars: { USD: 5 }, pending_cost_rows: 0,
  }
  const detail = {
    session: row,
    total: 1,
    steps: [{ request_id: "req-1", time: "2026-01-10T01:00:00Z", status: "ok", model: "a/b" }],
  }
  vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
    loading: false,
    error: null,
    data: path?.includes("/sessions/task") ? detail : { sessions: [row], total: 1 },
    reload: vi.fn(),
  }))

  const back = vi.fn()
  const replaceState = vi.fn()
  const pushState = vi.fn()
  const renderStep = (state: unknown) => {
    capturedButtons.length = 0
    vi.stubGlobal("history", { state, back, replaceState, pushState })
    renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(TimeZoneProvider, {
        local: "UTC",
        children: createElement(Sessions, {
          scope: "admin",
          inlineRequest: () => createElement("div", null, "step-body"),
        }),
      }),
    }))
    return capturedButtons.find((b) => String(b.children).includes("Back to session timeline")
      || (Array.isArray(b.children) && b.children.includes("Back to session timeline")))
  }

  const backFromPushed = renderStep(step)
  expect(backFromPushed?.onClick).toBeTypeOf("function")
  backFromPushed!.onClick!()
  expect(back).toHaveBeenCalledTimes(1)
  expect(replaceState).not.toHaveBeenCalled()

  // 直接落到步骤（没有前一条时间线历史）时，退回到时间线应原地替换而非回退离开页面。
  back.mockClear()
  const directStep = sessionState(root, { ...list, selection: { id: "task", step: "req-1" } })
  expect(directStep.stepFromTimeline).toBe(false)
  const backFromDirect = renderStep(directStep)
  expect(backFromDirect?.onClick).toBeTypeOf("function")
  backFromDirect!.onClick!()
  expect(back).not.toHaveBeenCalled()
  expect(replaceState).toHaveBeenCalledTimes(1)
  expect(replaceState.mock.calls[0][0].sessionView.selection).toEqual({ id: "task", step: undefined })
})

it("moves to the previous page instead of page 1 when an empty page > 0 offers Previous page", () => {
  const filter = { from: "2026-01-01", to: "2026-01-31", infer: false }
  const replaceState = vi.fn()
  vi.stubGlobal("history", {
    state: { originTime: performance.timeOrigin, sessionView: { filter, page: 2 } },
    replaceState,
    pushState: vi.fn(),
  })
  vi.spyOn(portal, "usePortal").mockReturnValue({
    loading: false, error: null, data: { sessions: [], total: 100 }, reload: vi.fn(),
  })
  renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(TimeZoneProvider, {
      local: "UTC",
      children: createElement(Sessions, { scope: "portal" }),
    }),
  }))
  const prev = capturedButtons.find((b) => b.children === "Previous page")
  expect(prev?.onClick).toBeTypeOf("function")
  prev!.onClick!()
  expect(replaceState).toHaveBeenCalledTimes(1)
  expect(replaceState.mock.calls[0][0].sessionView.page).toBe(1)
})

it("preserves shareable URL filters when switching between requests and task sessions", () => {
  const pushState = vi.fn()
  const replaceState = vi.fn()
  const back = vi.fn()
  const dispatchEvent = vi.fn()
  vi.stubGlobal("PopStateEvent", class extends Event {})
  vi.stubGlobal("window", {
    location: { href: "https://portal.invalid/traces?model=gpt-5&range=last-month" },
    dispatchEvent,
  })
  vi.stubGlobal("history", { state: null, pushState, replaceState, back })
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(SessionSwitch, { active: false }) }))
  capturedTabs.at(-1)!.onChange!("tasks")
  expect(pushState).toHaveBeenCalledTimes(1)
  expect(pushState.mock.calls[0][0]).toEqual({ sessionList: true })
  expect(pushState.mock.calls[0][2].toString()).toBe("https://portal.invalid/traces?model=gpt-5&range=last-month&view=sessions")
  expect(dispatchEvent).toHaveBeenCalledTimes(1)

  // 从请求列表切入后再切回，应直接 history.back()。
  vi.stubGlobal("window", {
    location: { href: "https://portal.invalid/traces?model=gpt-5&range=last-month&view=sessions" },
    dispatchEvent,
  })
  vi.stubGlobal("history", { state: { sessionList: true }, pushState, replaceState, back })
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(SessionSwitch, { active: true }) }))
  capturedTabs.at(-1)!.onChange!("requests")
  expect(back).toHaveBeenCalledTimes(1)

  // 直接打开带 view=sessions 的分享链接时，切回仅移除 view 参数并保留其余筛选。
  back.mockClear()
  dispatchEvent.mockClear()
  vi.stubGlobal("history", { state: null, pushState, replaceState, back })
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(SessionSwitch, { active: true }) }))
  capturedTabs.at(-1)!.onChange!("requests")
  expect(back).not.toHaveBeenCalled()
  expect(replaceState).toHaveBeenCalledTimes(1)
  expect(replaceState.mock.calls[0][0]).toBeNull()
  expect(replaceState.mock.calls[0][2].toString()).toBe("https://portal.invalid/traces?model=gpt-5&range=last-month")
  expect(dispatchEvent).toHaveBeenCalledTimes(1)
})

it("carries only the intersection of the requested period and the selected bar into billing", () => {
  const pushState = vi.fn()
  const query = new URLSearchParams({
    user: "bob", funding: "sub_example", model: "studio", range: "all",
    from: "2026-12-01T00:15:00Z", to: "2026-12-02T00:00:00Z",
    since: "2026-12-01T00:00:00Z", until: "2026-12-01T01:00:00Z",
  })
  vi.stubGlobal("PopStateEvent", class extends Event {})
  vi.stubGlobal("window", { location: { href: "https://portal.invalid/traces?" + query }, dispatchEvent: vi.fn() })
  vi.stubGlobal("history", { state: null, pushState })
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(SessionSwitch, { active: false, showBilling: true }) }))
  capturedTabs.at(-1)!.onChange!("billing")
  expect(Object.fromEntries(pushState.mock.calls[0][2].searchParams)).toEqual({
    user: "bob", funding: "sub_example", model: "studio", view: "billing",
    from: "2026-12-01T00:15:00.000Z", to: "2026-12-01T01:00:00.000Z",
  })
})

it("keeps the caller's implicit dates while reconciling requests and bills in either direction", () => {
  const pushState = vi.fn()
  const replaceState = vi.fn()
  const scopedPeriod = { range: "7d", from: "2026-11-28", to: "2026-12-04" }
  const filter = { user: "bob", funding: "sub_demo" }
  vi.stubGlobal("PopStateEvent", class extends Event {})
  vi.stubGlobal("history", { state: null, pushState, replaceState })
  for (const billing of [true, false]) {
    const href = "https://portal.invalid/traces?" + new URLSearchParams(filter) + (billing ? "&view=billing" : "")
    vi.stubGlobal("window", { location: { href }, dispatchEvent: vi.fn() })
    renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(SessionSwitch, { active: false, billing, showBilling: true, scopedPeriod }),
    }))
    capturedTabs.at(-1)!.onChange!(billing ? "requests" : "billing")
    const dest = (billing ? replaceState : pushState).mock.calls[0][2]
    expect(Object.fromEntries(dest.searchParams)).toEqual({
      ...filter, ...scopedPeriod, ...(!billing && { view: "billing" }),
    })
  }
})

it("pops back instead of leaving two equal requests entries after visiting billing, unless shared filters changed", () => {
  const pushState = vi.fn()
  const replaceState = vi.fn()
  const back = vi.fn()
  const dispatchEvent = vi.fn()
  vi.stubGlobal("PopStateEvent", class extends Event {})
  vi.stubGlobal("window", {
    location: { href: "https://portal.invalid/traces?user=bob&range=7d" },
    dispatchEvent,
  })
  vi.stubGlobal("history", { state: null, pushState, replaceState, back })
  renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SessionSwitch, { active: false, showBilling: true }),
  }))
  capturedTabs.at(-1)!.onChange!("billing")
  expect(pushState).toHaveBeenCalledTimes(1)
  const pushedState = pushState.mock.calls[0][0]
  expect(pushedState).toEqual({ billingFromRequests: "https://portal.invalid/traces?user=bob&range=7d" })

  // Switching back to Requests (even after changing billing-only filters like billing_group_id/page) pops history.back().
  vi.stubGlobal("window", {
    location: { href: "https://portal.invalid/traces?user=bob&range=7d&view=billing&billing_group_id=eng&billing_state=pending&page=2" },
    dispatchEvent,
  })
  vi.stubGlobal("history", { state: pushedState, pushState, replaceState, back })
  renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SessionSwitch, { active: false, billing: true, showBilling: true }),
  }))
  capturedTabs.at(-1)!.onChange!("requests")
  expect(back).toHaveBeenCalledTimes(1)
  expect(replaceState).not.toHaveBeenCalled()

  // If a shared filter (e.g. user=alice) was changed on Billing, keep it via replaceState instead of popping back to bob.
  back.mockClear()
  vi.stubGlobal("window", {
    location: { href: "https://portal.invalid/traces?user=alice&range=7d&view=billing" },
    dispatchEvent,
  })
  vi.stubGlobal("history", { state: pushedState, pushState, replaceState, back })
  renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SessionSwitch, { active: false, billing: true, showBilling: true }),
  }))
  capturedTabs.at(-1)!.onChange!("requests")
  expect(back).not.toHaveBeenCalled()
  expect(replaceState).toHaveBeenCalledTimes(1)
  expect(replaceState.mock.calls[0][2].toString()).toBe("https://portal.invalid/traces?user=alice&range=7d")
})
