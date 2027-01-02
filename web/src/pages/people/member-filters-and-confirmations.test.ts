import * as React from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { CountFilter, ListFilters } from "@/components/filters"
import * as i18n from "@/i18n"
import { I18nProvider, translate } from "@/i18n"
import { PortalError } from "@/lib/portal"
import { PortalReads } from "@/lib/portal-reads"
import * as portal from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import People from "../people"
import { GrantRow, Keys, Services } from "./access"
import { Action, Holds, LIMITS_CHANGED, Limits } from "./actions"
import { ChangeLimit } from "./change-limit"
import type { Group, Key, Person, Service } from "./data"
import { Members } from "./list"
import { MemberPage } from "./member"
import { MemberMenu, RestoreAction } from "./member-menu"
import type { MemberPolicy } from "./policy"

type Fiber = {
  states: unknown[]
  refs: { current: unknown }[]
  memos: { value: unknown; deps?: readonly unknown[] }[]
  sIdx: number
  rIdx: number
  mIdx: number
}

const activeFibers = vi.hoisted(() => ({ current: null as Fiber | null }))

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>()
  const depsEqual = (a?: readonly unknown[], b?: readonly unknown[]) =>
    !!a && !!b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))
  const useState = ((init?: unknown) => {
    const f = activeFibers.current
    if (!f) return (actual.useState as (i?: unknown) => unknown)(init)
    const i = f.sIdx++
    if (!(i in f.states)) f.states[i] = typeof init === "function" ? (init as () => unknown)() : init
    const set = (next: unknown) => {
      f.states[i] = typeof next === "function" ? (next as (prev: unknown) => unknown)(f.states[i]) : next
    }
    return [f.states[i], set]
  }) as typeof actual.useState
  const useRef = ((init: unknown) => {
    const f = activeFibers.current
    if (!f) return actual.useRef(init)
    const i = f.rIdx++
    if (!(i in f.refs)) f.refs[i] = { current: init }
    return f.refs[i]
  }) as typeof actual.useRef
  const useMemo = ((fn: () => unknown, deps: React.DependencyList) => {
    const f = activeFibers.current
    if (!f) return actual.useMemo(fn, deps)
    const i = f.mIdx++
    if (!(i in f.memos) || !depsEqual(f.memos[i].deps, deps)) f.memos[i] = { value: fn(), deps }
    return f.memos[i].value
  }) as typeof actual.useMemo
  const useCallback = ((fn: unknown, deps?: readonly unknown[]) => {
    const f = activeFibers.current
    if (!f) return actual.useCallback(fn as never, deps as never)
    return fn
  }) as typeof actual.useCallback
  const useEffect = ((effect: React.EffectCallback, deps?: React.DependencyList) => {
    if (!activeFibers.current) actual.useEffect(effect, deps)
  }) as typeof actual.useEffect
  const useLayoutEffect = ((effect: React.EffectCallback, deps?: React.DependencyList) => {
    if (!activeFibers.current) actual.useLayoutEffect(effect, deps)
  }) as typeof actual.useLayoutEffect
  const useId = (() => (activeFibers.current ? "test-id" : actual.useId())) as typeof actual.useId
  const useSyncExternalStore = ((sub: () => () => void, getSnap: () => unknown, getServerSnap?: () => unknown) => {
    if (!activeFibers.current) return actual.useSyncExternalStore(sub, getSnap, getServerSnap)
    return getSnap()
  }) as typeof actual.useSyncExternalStore
  const useDeferredValue = ((v: unknown) => (activeFibers.current ? v : actual.useDeferredValue(v))) as typeof actual.useDeferredValue
  const useContext = ((ctx: React.Context<unknown>) => {
    if (!activeFibers.current) return actual.useContext(ctx)
    return (ctx as unknown as { _currentValue?: unknown })._currentValue
  }) as typeof actual.useContext
  const wrapped = { ...actual, useState, useRef, useMemo, useCallback, useEffect, useLayoutEffect, useId, useSyncExternalStore, useDeferredValue, useContext }
  return { ...wrapped, default: wrapped }
})

// The hooks above are stand-ins, and no page is refreshed here.
vi.mock("@/lib/use-refresh", () => ({ useRefresh() {} }))

vi.mock("@/components/ui/dialog", () => ({
  Dialog: ({ open, children }: { open?: boolean; onOpenChange?: (v: boolean) => void; children?: React.ReactNode }) =>
    open ? React.createElement("div", { "data-mock-dialog": "open" }, children) : null,
  DialogContent: ({ children, onCloseAutoFocus, closeLabel: _closeLabel, showCloseButton: _showCloseButton, ...rest }: React.ComponentProps<"div"> & { closeLabel?: string; showCloseButton?: boolean; onCloseAutoFocus?: (e: Event) => void }) => {
    void _closeLabel
    void _showCloseButton
    return React.createElement("div", { ...rest, "data-mock-dialog-content": "", "data-has-close-focus": onCloseAutoFocus ? "1" : "0", "data-show-close": _showCloseButton === false ? "0" : "1" }, children)
  },
  DialogHeader: ({ children, ...rest }: React.ComponentProps<"div">) => React.createElement("div", rest, children),
  DialogTitle: ({ children, ...rest }: React.ComponentProps<"h2">) => React.createElement("div", { ...rest, "data-mock-dialog-title": "" }, children),
  DialogDescription: ({ children, ...rest }: React.ComponentProps<"p">) => React.createElement("p", rest, children),
  DialogFooter: ({ children, ...rest }: React.ComponentProps<"div">) => React.createElement("div", rest, children),
}))

vi.mock("@/components/ui/dropdown-menu", () => ({
  DropdownMenu: ({ children }: { children?: React.ReactNode }) => React.createElement("div", { "data-mock-menu": "" }, children),
  DropdownMenuTrigger: ({ children }: { children?: React.ReactNode; asChild?: boolean }) => React.createElement("div", null, children),
  DropdownMenuContent: ({ children }: { children?: React.ReactNode }) => React.createElement("div", null, children),
  DropdownMenuItem: ({ children, onSelect, ...rest }: React.ComponentProps<"button"> & { onSelect?: () => void }) =>
    React.createElement("button", { type: "button", ...rest, onClick: onSelect }, children),
}))

vi.mock("./panel", () => ({
  SidePanel: ({ open, children, title, close }: { open: boolean; title: string; close: () => void; children?: React.ReactNode }) => {
    void close
    return open ? React.createElement("div", { "data-mock-panel": title }, children) : null
  },
}))

vi.mock("@/components/ui/button", () => ({
  Button: ({ children, variant, size, ...rest }: React.ComponentProps<"button"> & { variant?: string; size?: string; asChild?: boolean }) =>
    React.createElement("button", { ...rest, "data-variant": variant ?? "default", "data-size": size ?? "default" }, children),
}))

type El = React.ReactElement<Record<string, unknown>>

function walkElements(node: React.ReactNode, visit: (el: El) => void): void {
  if (Array.isArray(node)) {
    for (const item of node) walkElements(item, visit)
    return
  }
  if (!React.isValidElement(node)) return
  const el = node as El
  visit(el)
  if (el.props?.actions !== undefined) walkElements(el.props.actions as React.ReactNode, visit)
  if (el.props?.children !== undefined) walkElements(el.props.children as React.ReactNode, visit)
}

function findElement(node: React.ReactNode, predicate: (el: El) => boolean): El | undefined {
  let found: El | undefined
  walkElements(node, (el) => {
    if (!found && predicate(el)) found = el
  })
  return found
}

function mockEnglishI18n() {
  vi.spyOn(i18n, "useI18n").mockReturnValue({
    locale: "en",
    setLocale: async () => {},
    t: (key, ...args) => translate("en", key, ...args),
  })
}

function createFiber(): Fiber {
  return { states: [], refs: [], memos: [], sIdx: 0, rIdx: 0, mIdx: 0 }
}

function runWithFiber(fiber: Fiber, fn: () => React.ReactNode): React.ReactNode {
  fiber.sIdx = 0
  fiber.rIdx = 0
  fiber.mIdx = 0
  const prev = activeFibers.current
  activeFibers.current = fiber
  try {
    return fn()
  } finally {
    activeFibers.current = prev
  }
}

function createHarness<TProps>(Component: (props: TProps) => React.ReactNode) {
  mockEnglishI18n()
  const fiber = createFiber()
  let tree: React.ReactNode = null
  let lastProps!: TProps

  function render(props: TProps = lastProps) {
    lastProps = props
    tree = runWithFiber(fiber, () => Component(props))
    return tree
  }

  return {
    render,
    get tree() { return tree },
    find: (pred: (el: El) => boolean) => findElement(tree, pred),
    html: () => renderToStaticMarkup(React.createElement(I18nProvider, null, tree)),
  }
}

function expandWithFibers(node: React.ReactNode, stopAt?: ReadonlySet<unknown>): React.ReactNode {
  mockEnglishI18n()
  const fibers = new Map<string, Fiber>()
  const walk = (cur: React.ReactNode, path: string): React.ReactNode => {
    if (Array.isArray(cur)) return cur.map((item, i) => walk(item, `${path}.${i}`))
    if (!React.isValidElement(cur)) return cur
    const el = cur as El
    if (typeof el.type === "function" && !stopAt?.has(el.type)) {
      const fn = el.type as (props: Record<string, unknown>) => React.ReactNode
      const key = `${path}:${fn.name || "anon"}`
      let fiber = fibers.get(key)
      if (!fiber) {
        fiber = createFiber()
        fibers.set(key, fiber)
      }
      return walk(runWithFiber(fiber, () => fn(el.props)), key)
    }
    if (el.props?.children === undefined) return el
    return React.cloneElement(el, { ...el.props, children: walk(el.props.children as React.ReactNode, `${path}/c`) })
  }
  return walk(node, "root")
}

const flush = () => new Promise((r) => setTimeout(r, 0))

const groups: Group[] = [
  { name: "tollarch-local-admin", admin: true, members: ["eric@acme.dev"], allow: ["*"] },
  { name: "engineering", admin: false, members: ["eric@acme.dev", "alice@acme.dev"], allow: ["model:*"] },
]

const people: Person[] = [
  { user: "eric@acme.dev", name: "Eric Cao", email: "eric@acme.dev", source: "oidc", admin: true, groups: ["tollarch-local-admin"], calls: 10, spent: { USD: 5 }, pending_cost_rows: 0 },
  { user: "dana@acme.dev", name: "Dana Lin", email: "dana@acme.dev", source: "oidc", admin: true, groups: ["tollarch-local-admin"], calls: 5, spent: { USD: 2 }, pending_cost_rows: 0 },
  { user: "former@acme.dev", name: "Former Ops", email: "former@acme.dev", source: "oidc", admin: true, disabled: "2026-12-01T00:00:00Z", groups: ["tollarch-local-admin"], calls: 0, spent: {}, pending_cost_rows: 0 },
  { user: "alice@acme.dev", name: "Alice Chen", email: "alice@acme.dev", source: "oidc", groups: ["engineering"], calls: 12, spent: { USD: 3 }, pending_cost_rows: 0 },
]

const basePolicy: MemberPolicy = {
  revision: 3,
  paused: false,
  limits: [{ period: "monthly", amount: 10_000_000, currency: "USD" }],
  groups: [{ id: "engineering", name: "Engineering" }],
  groups_unknown: false,
  timezone: "UTC",
  periods: [
    {
      period: "daily",
      personal: { status: "none", limits: [] },
      group: { status: "none", limits: [] },
      everyone: { status: "none", limits: [] },
      source: "none",
      in_effect: [],
    },
    {
      period: "weekly",
      personal: { status: "none", limits: [] },
      group: { status: "none", limits: [] },
      everyone: { status: "none", limits: [] },
      source: "none",
      in_effect: [],
    },
    {
      period: "monthly",
      personal: { status: "set", limits: [{ amount: 10_000_000, currency: "USD" }] },
      group: { status: "none", limits: [] },
      everyone: { status: "none", limits: [] },
      source: "person",
      in_effect: [{ layer: "personal", period: "monthly", currency: "USD", limit: 10_000_000, spent: 2_000_000, held: 0, remaining: 8_000_000, used_percent: 20, state: "ok", unpriced_requests: 0 }],
    },
  ],
  shared: [],
  missing_exchange_rates: [],
  next_request_refused: false,
}

const previewPolicy: MemberPolicy = {
  ...basePolicy,
  limits: [{ period: "monthly", amount: 25_000_000, currency: "USD" }],
  periods: basePolicy.periods.map((p) => p.period === "monthly"
    ? {
        ...p,
        personal: { status: "set", limits: [{ amount: 25_000_000, currency: "USD" }] },
        in_effect: [{ layer: "personal", period: "monthly", currency: "USD", limit: 25_000_000, spent: 2_000_000, held: 0, remaining: 23_000_000, used_percent: 8, state: "ok", unpriced_requests: 0 }],
      }
    : p),
}

const peopleNames = new Map(people.map((p) => [p.user, p.name]))

afterEach(() => {
  activeFibers.current = null
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function setupWindowEventTarget(phone = false) {
  const win = Object.assign(new EventTarget(), {
    location: new URL("https://portal.invalid/people"),
    history: { pushState: vi.fn(), replaceState: vi.fn() },
    matchMedia: () => ({ matches: phone }),
    setTimeout,
    clearTimeout,
    scrollTo: vi.fn(),
  })
  vi.stubGlobal("window", win)
  return win
}

describe("Members filters", () => {
  function filters(phone: boolean, search: string, rows = people) {
    const win = setupWindowEventTarget(phone)
    vi.stubGlobal("PopStateEvent", Event)
    win.location.search = search
    const members = createHarness(Members)
    members.render({ people: rows, groups: [], groupName: (g) => g, page: { current: null }, openGroups: vi.fn() })
    const bar = members.find((el) => el.type === ListFilters)!.props as React.ComponentProps<typeof ListFilters>
    return { bar, replace: win.history.replaceState }
  }

  const link = "?q=alice&group=engineering&show=near&page=3"

  it("puts the counts and group together on a phone and keeps the search when clearing", () => {
    const { bar, replace } = filters(true, link, [{ ...people[3], limit_state: "near" }, people[2]])
    expect(bar.search).toMatchObject({ props: { label: "Find member" } })
    expect(bar.lead).toBeFalsy()
    const [status, group] = bar.fields
    expect(group).toMatchObject({ id: "group", value: "engineering" })
    expect(status).toMatchObject({ id: "show", value: "near", none: "All · 1", options: [
      { value: "blocked", note: "0" }, { value: "near", note: "1" }, { value: "unlimited", note: "0" },
      { value: "unused", note: "0" }, { value: "disabled", note: "0" },
    ] })
    bar.change("show", "")
    expect(replace).toHaveBeenLastCalledWith(null, "", "/people?q=alice&group=engineering")
    bar.change("group", "")
    expect(replace).toHaveBeenLastCalledWith(null, "", "/people?q=alice&show=near")
    bar.clear()
    expect(replace).toHaveBeenLastCalledWith(null, "", "/people?q=alice")
  })

  it("offers status even without groups and treats an unknown status as All", () => {
    const { bar, replace } = filters(true, "?show=old", [{ ...people[0], groups: [] }])
    expect(bar.fields).toMatchObject([{ id: "show", value: "", none: "All · 1" }])
    bar.change("show", "disabled")
    expect(replace).toHaveBeenLastCalledWith(null, "", "/people?show=disabled")
  })

  it("keeps desktop counts separate and clears just the group", () => {
    const { bar, replace } = filters(false, link)
    expect(bar.search).toMatchObject({ props: { label: "Name, email or group" } })
    expect(bar.lead).toMatchObject({ type: CountFilter, props: { value: "near" } })
    expect(bar.fields).toMatchObject([{ id: "group", value: "engineering" }])
    bar.clear()
    expect(replace).toHaveBeenLastCalledWith(null, "", "/people?q=alice&show=near")
  })

  it("keeps the spent label on its line beside the administrator test note on a phone card", () => {
    setupWindowEventTarget()
    const members = createHarness(Members)
    members.render({ people: [{ ...people[0], test_cost: { USD: 0.004 } }], groups: [], groupName: g => g, page: { current: null }, openGroups: vi.fn() })
    const html = members.html()
    expect(html).toContain('class="shrink-0 text-xs text-muted-foreground @4xl:hidden"')
    expect(html).toContain("Spent this month</span>")
    expect(html).toContain('<p class="text-pretty text-xs text-muted-foreground tabular-nums">Administrator tests cost')
  })
})

describe("issue #635 Fix 1: personal limit save refreshes Members list and surfaces reload errors", () => {
  function renderLimitForm(opts: { saved?: () => void; close?: () => void }) {
    mockEnglishI18n()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (!path) return { data: undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }
      if (path.includes("limits=")) {
        return { data: previewPolicy, error: null, loading: false, refreshing: false, reload: vi.fn() }
      }
      return { data: basePolicy, error: null, loading: false, refreshing: false, reload: vi.fn() }
    })
    vi.spyOn(portal, "useLastGood").mockReturnValue(basePolicy)
    vi.spyOn(portal, "useDebounced").mockImplementation((v) => v)
    const cl = createHarness(ChangeLimit)
    const clProps = { user: "alice@acme.dev", name: "Alice Chen", groupName: (g: string) => g, saved: opts.saved, close: opts.close ?? vi.fn() }
    cl.render(clProps)
    cl.render(clProps)
    const formEl = cl.find((el) => typeof el.type === "function" && el.type.name === "Form")!
    const harness = createHarness(formEl.type as (p: Record<string, unknown>) => React.ReactNode)
    harness.render(formEl.props)
    const amountInput = harness.find((el) => el.props?.name === "limit-monthly")
    if (amountInput) {
      ;(amountInput.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "25" } })
      harness.render()
    }
    return harness
  }

  it("emits LIMITS_CHANGED, invokes saved notice callback, and closes on successful PUT", async () => {
    const win = setupWindowEventTarget()
    const onLimits = vi.fn()
    win.addEventListener(LIMITS_CHANGED, onLimits)
    const saved = vi.fn()
    const close = vi.fn()
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ revision: 4, paused: false, limits: [] })

    const form = renderLimitForm({ saved, close })
    const formNode = form.find((el) => el.type === "form")!
    await (formNode.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })

    expect(put).toHaveBeenCalledWith(
      "/admin/api/limits/members/alice%40acme.dev",
      expect.objectContaining({ method: "PUT", body: expect.objectContaining({ revision: 3 }) }),
    )
    expect(onLimits).toHaveBeenCalledTimes(1)
    expect(saved).toHaveBeenCalledTimes(1)
    expect(close).toHaveBeenCalledTimes(1)
  })

  it("shows conflict alert and does not emit LIMITS_CHANGED or close on 409", async () => {
    const win = setupWindowEventTarget()
    const onLimits = vi.fn()
    win.addEventListener(LIMITS_CHANGED, onLimits)
    const saved = vi.fn()
    const close = vi.fn()
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new PortalError(409, "req-409"))

    const form = renderLimitForm({ saved, close })
    const formNode = form.find((el) => el.type === "form")!
    await (formNode.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    form.render()

    expect(onLimits).not.toHaveBeenCalled()
    expect(saved).not.toHaveBeenCalled()
    expect(close).not.toHaveBeenCalled()
    expect(form.find((el) => el.props?.["data-testid"] === "limit-conflict")).toBeDefined()
  })

  it("closes without writing or emitting LIMITS_CHANGED on Cancel", () => {
    const win = setupWindowEventTarget()
    const onLimits = vi.fn()
    win.addEventListener(LIMITS_CHANGED, onLimits)
    const saved = vi.fn()
    const close = vi.fn()
    const put = vi.spyOn(portal, "portalJSON")

    const form = renderLimitForm({ saved, close })
    const cancelBtn = form.find((el) => el.props?.type === "button" && el.props?.onClick === close)
    expect(cancelBtn).toBeDefined()
    ;(cancelBtn!.props.onClick as () => void)()

    expect(put).not.toHaveBeenCalled()
    expect(onLimits).not.toHaveBeenCalled()
    expect(saved).not.toHaveBeenCalled()
    expect(close).toHaveBeenCalledTimes(1)
  })

  it("shows a visible role=status notice on Members after ChangeLimit calls saved", () => {
    setupWindowEventTarget()
    const members = createHarness(Members)
    const props = {
      people: [people[3]],
      groups,
      groupName: (g: string) => g,
      page: { current: null },
      openGroups: vi.fn(),
    }
    members.render(props)
    const before = members.find((el) => el.props?.["data-testid"] === "people-limit-saved")
    expect(before?.props?.role).toBe("status")
    expect(before?.props?.className).toBe("sr-only")

    const changeLimit = members.find((el) => el.type === ChangeLimit)!
    ;(changeLimit.props.saved as () => void)()
    members.render()

    const after = members.find((el) => el.props?.["data-testid"] === "people-limit-saved")
    expect(after?.props?.role).toBe("status")
    expect(String(after?.props?.className)).toContain("text-success")
    expect(String(after?.props?.children)).toBe("Saved")
  })

  it("drops stale data on failed follow-up reload and renders PortalErrorView in People", async () => {
    setupWindowEventTarget()
    const notify = vi.fn()
    const failing = new PortalReads(
      vi.fn()
        .mockResolvedValueOnce({ value: { people: [people[3]] }, id: "ok-1" })
        .mockRejectedValueOnce(new PortalError(503, "req-reload-503")),
      { principal: { user: "eric@acme.dev", admin: true } },
    )
    failing.subscribe("/admin/api/people", notify)
    await flush()
    expect(failing.snapshot("/admin/api/people")?.data).toBeDefined()
    failing.reload("/admin/api/people")
    await flush()
    expect(failing.snapshot("/admin/api/people")?.data).toBeUndefined()
    expect(failing.snapshot("/admin/api/people")?.error).toMatchObject({ status: 503, requestId: "req-reload-503" })

    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (path === "/admin/api/people") {
        return { data: undefined, loading: false, refreshing: false, error: new PortalError(503, "req-reload-503"), reload: vi.fn() }
      }
      return { data: undefined, loading: false, refreshing: false, error: null, reload: vi.fn() }
    })
    const html = renderToStaticMarkup(
      React.createElement(I18nProvider, null, React.createElement(TimeZoneProvider, { local: "UTC", children: React.createElement(People, { hash: "" }) })),
    )
    expect(html).toContain("req-reload-503")
    expect(html).not.toContain('data-testid="member-usage-alice@acme.dev"')
  })
})

it("keeps all three Members destinations and counts on a phone while labels wrap", () => {
  vi.stubGlobal("window", Object.assign(new EventTarget(), { location: new URL("https://portal.invalid/people") }))
  const empty = { people: [] }
  vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
    data: path === "/admin/api/people" ? empty : undefined,
    loading: false, refreshing: false, error: null, reload: vi.fn(),
  }))
  const html = renderToStaticMarkup(
    React.createElement(I18nProvider, null, React.createElement(TimeZoneProvider, { local: "UTC", children: React.createElement(People, { hash: "" }) })),
  )
  const tabs = [...html.matchAll(/<button [^>]*role="tab"[^>]*>.*?<\/button>/g)].map(([tab]) => tab)
  expect(tabs.map((tab) => tab.match(/data-tab="([^"]+)"/)?.[1])).toEqual(["members", "groups", "services"])
  expect(tabs[0]).toContain('aria-selected="true"')
  expect(tabs[0]).toMatch(/data-slot="badge"[^>]*>0</)
  for (const tab of tabs) {
    expect(tab).toContain("max-md:shrink")
    expect(tab).toContain("max-md:whitespace-normal")
  }
})

describe("issue #635 Fix 2 & Fix 3: Service account disable confirmation and owner reassignment disclosure", () => {
  const activeUnassigned: Service = { id: "sa-unassigned", name: "ci-bot", owner: "", disabled: false, revision: 2, groups: ["engineering"], keys: [] }
  const activeOwned: Service = { id: "sa-owned", name: "eval-bot", owner: "dana@acme.dev", disabled: false, revision: 3, groups: ["engineering"], keys: [] }
  const activeFormerOwner: Service = { id: "sa-former", name: "legacy-bot", owner: "former@acme.dev", disabled: false, revision: 4, groups: ["engineering"], keys: [] }
  const disabledAccount: Service = { id: "sa-off", name: "old-bot", owner: "dana@acme.dev", disabled: true, revision: 5, groups: ["engineering"], keys: [] }

  function mountServices(accounts: Service[]) {
    const reload = vi.fn()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path === "/admin/api/service-accounts" ? { service_accounts: accounts } : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload,
    }))
    const props = { people, groups, selfUser: "eric@acme.dev", peopleNames }
    const h = createHarness(Services)
    h.render(props)
    return { h, reload }
  }

  it("requires centered destructive confirmation before disabling, restores focus on cancel, and keeps Enable direct", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ ...activeOwned, disabled: true, revision: 4 })
    const { h, reload } = mountServices([activeOwned, disabledAccount])
    const focus = vi.fn()
    const triggerEl = { focus } as unknown as HTMLButtonElement

    const disableBtn = h.find((el) => el.props?.["data-testid"] === "sa-toggle-state-sa-owned")!
    expect(disableBtn.props?.["aria-haspopup"]).toBe("dialog")
    ;(disableBtn.props.onClick as (e: { currentTarget: HTMLButtonElement }) => void)({ currentTarget: triggerEl })
    h.render()

    expect(put).not.toHaveBeenCalled()
    const dialog = h.find((el) => el.props?.["data-testid"] === "sa-disable-dialog")
    expect(dialog).toBeDefined()
    expect(dialog?.props.closeLabel).toBe("Close")
    const confirmBtn = h.find((el) => el.props?.["data-testid"] === "sa-disable-confirm")!
    expect(confirmBtn.props?.variant).toBe("destructive")
    expect(h.html()).toContain("refuse new live requests")

    const preventDefault = vi.fn()
    ;(dialog!.props.onCloseAutoFocus as (e: { preventDefault: () => void }) => void)({ preventDefault })
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(focus).toHaveBeenCalledTimes(1)
    const cancelBtn = h.find((el) => el.props?.variant === "outline" && el.props?.children === "Cancel")!
    ;(cancelBtn.props.onClick as () => void)()
    h.render()
    expect(put).not.toHaveBeenCalled()
    expect(h.find((el) => el.props?.["data-testid"] === "sa-disable-dialog")).toBeUndefined()

    ;(h.find((el) => el.props?.["data-testid"] === "sa-toggle-state-sa-owned")!.props.onClick as (e: { currentTarget: HTMLButtonElement }) => void)({ currentTarget: triggerEl })
    h.render()
    await (h.find((el) => el.props?.["data-testid"] === "sa-disable-confirm")!.props.onClick as () => Promise<void>)()
    await flush()
    h.render()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/service-accounts/sa-owned/disable",
      expect.objectContaining({ method: "POST", body: { revision: 3 } }),
    )
    expect(reload).toHaveBeenCalledTimes(1)
    expect(h.find((el) => el.props?.["data-testid"] === "sa-disable-dialog")).toBeUndefined()

    put.mockResolvedValueOnce({ ...disabledAccount, disabled: false, revision: 6 })
    const enableBtn = h.find((el) => el.props?.["data-testid"] === "sa-toggle-state-sa-off")!
    expect(enableBtn.props?.["aria-haspopup"]).toBeUndefined()
    ;(enableBtn.props.onClick as (e: { currentTarget: HTMLButtonElement }) => void)({ currentTarget: triggerEl })
    await flush()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/service-accounts/sa-off/enable",
      expect.objectContaining({ method: "POST", body: { revision: 5 } }),
    )
    expect(h.find((el) => el.props?.["data-testid"] === "sa-disable-dialog")).toBeUndefined()
  })

  it("keeps the disable dialog open and surfaces error when disabling fails", async () => {
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new PortalError(500, "req-disable-500"))
    const { h } = mountServices([activeOwned])
    const triggerEl = { focus: vi.fn() } as unknown as HTMLButtonElement
    ;(h.find((el) => el.props?.["data-testid"] === "sa-toggle-state-sa-owned")!.props.onClick as (e: { currentTarget: HTMLButtonElement }) => void)({ currentTarget: triggerEl })
    h.render()
    await (h.find((el) => el.props?.["data-testid"] === "sa-disable-confirm")!.props.onClick as () => Promise<void>)()
    await flush()
    h.render()
    expect(h.find((el) => el.props?.["data-testid"] === "sa-disable-dialog")).toBeDefined()
    expect(h.html()).toContain("req-disable-500")
  })

  it("disables confirmation after 409 conflict and reloads on retry without re-sending a stale revision", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockRejectedValue(new PortalError(409, "req-disable-409"))
    const { h, reload } = mountServices([activeOwned])
    const triggerEl = { focus: vi.fn() } as unknown as HTMLButtonElement
    ;(h.find((el) => el.props?.["data-testid"] === "sa-toggle-state-sa-owned")!.props.onClick as (e: { currentTarget: HTMLButtonElement }) => void)({ currentTarget: triggerEl })
    h.render()
    await (h.find((el) => el.props?.["data-testid"] === "sa-disable-confirm")!.props.onClick as () => Promise<void>)()
    await flush()
    h.render()

    const confirmBtn = h.find((el) => el.props?.["data-testid"] === "sa-disable-confirm")!
    expect(confirmBtn.props?.disabled).toBe(true)
    await (confirmBtn.props.onClick as () => Promise<void>)()
    await flush()
    expect(put).toHaveBeenCalledTimes(1)

    const errorView = h.find((el) => typeof el.props?.retry === "function")!
    ;(errorView.props.retry as () => void)()
    h.render()
    expect(reload).toHaveBeenCalledTimes(1)
    expect(h.find((el) => el.props?.["data-testid"] === "sa-disable-dialog")).toBeUndefined()
  })

  it("discloses automatic owner reassignment before and after saving groups for unassigned or disabled owners", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockImplementation(async (url) => {
      if (url.endsWith("sa-unassigned")) return { ...activeUnassigned, owner: "eric@acme.dev", revision: 3 }
      return { ...activeOwned, revision: 4 }
    })
    const { h } = mountServices([activeUnassigned, activeFormerOwner, activeOwned])

    ;(h.find((el) => el.props?.["data-testid"] === "sa-edit-groups-sa-unassigned")!.props.onClick as () => void)()
    h.render()
    const notice = h.find((el) => el.props?.["data-testid"] === "sa-owner-reassign-notice-sa-unassigned")
    expect(notice).toBeDefined()
    expect(notice?.props?.children).toBe("Saving will also set the owner to Eric Cao.")
    expect(translate("zh-CN", "people.serviceOwnerReassignNotice", "Eric Cao")).toBe("保存时会同时将负责人设为 Eric Cao。")

    await (h.find((el) => el.props?.["data-testid"] === "sa-save-groups-sa-unassigned")!.props.onClick as () => Promise<void>)()
    await flush()
    h.render()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/service-accounts/sa-unassigned",
      expect.objectContaining({ method: "PUT", body: expect.objectContaining({ owner: "eric@acme.dev" }) }),
    )
    expect(h.find((el) => el.props?.["data-testid"] === "sa-saved-sa-unassigned")?.props?.children).toBe("Saved. Owner set to Eric Cao.")

    ;(h.find((el) => el.props?.["data-testid"] === "sa-edit-groups-sa-former")!.props.onClick as () => void)()
    h.render()
    expect(h.find((el) => el.props?.["data-testid"] === "sa-owner-reassign-notice-sa-former")?.props?.children).toBe(
      "Saving will also set the owner to Eric Cao.",
    )

    ;(h.find((el) => el.props?.["data-testid"] === "sa-edit-groups-sa-owned")!.props.onClick as () => void)()
    h.render()
    expect(h.find((el) => el.props?.["data-testid"] === "sa-owner-reassign-notice-sa-owned")).toBeUndefined()
    await (h.find((el) => el.props?.["data-testid"] === "sa-save-groups-sa-owned")!.props.onClick as () => Promise<void>)()
    await flush()
    h.render()
    expect(h.find((el) => el.props?.["data-testid"] === "sa-saved-sa-owned")?.props?.children).toBe("Saved")
  })
})

describe("issue #635 Fix 4: non-destructive confirmation button and explicit destructive callers", () => {
  it("uses default variant instead of destructive when confirming a non-destructive Action in a dialog", () => {
    const h = createHarness<React.ComponentProps<typeof Action<unknown>>>(Action)
    h.render({ path: "/admin/api/people/alice/restore", label: "Restore member", prompt: "Restore access?", validate: () => true, done: vi.fn() })
    const initialBtn = h.find((el) => el.props?.["aria-haspopup"] === "dialog")!
    expect(initialBtn.props?.variant).toBe("outline")
    expect(h.html()).not.toContain('data-mock-dialog="open"')

    ;(initialBtn.props.onClick as () => void)()
    h.render()
    expect(h.html()).toContain('data-mock-dialog="open"')
    expect(h.html()).toContain('data-testid="action-confirm-dialog"')
    expect(h.find(el => el.props?.["data-testid"] === "action-confirm-dialog")?.props.closeLabel).toBe("Close")
    const confirmBtn = h.find((el) => el.props?.["data-testid"] === "action-confirm-submit")!
    expect(confirmBtn.props?.variant).toBe("default")
    expect(confirmBtn.props?.variant).not.toBe("destructive")
  })

  it("keeps the confirmation dialog open with the error on failed write and clears on cancel", async () => {
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new PortalError(500, "req-action-500"))
    const done = vi.fn()
    const h = createHarness<React.ComponentProps<typeof Action<unknown>>>(Action)
    h.render({ path: "/admin/api/people/alice/keys/k1/revoke", label: "Revoke", prompt: "Revoke key?", destructive: true, validate: () => true, done })

    const triggerBtn = h.find((el) => el.props?.["aria-haspopup"] === "dialog")!
    ;(triggerBtn.props.onClick as () => void)()
    h.render()
    const confirmBtn = h.find((el) => el.props?.["data-testid"] === "action-confirm-submit")!
    await (confirmBtn.props.onClick as () => Promise<void>)()
    h.render()

    expect(done).not.toHaveBeenCalled()
    expect(h.html()).toContain('data-mock-dialog="open"')
    expect(h.html()).toContain("req-action-500")

    const cancelBtn = h.find((el) => el.props?.type === "button" && el.props?.children === "Cancel")!
    ;(cancelBtn.props.onClick as () => void)()
    h.render()
    expect(h.html()).not.toContain('data-mock-dialog="open"')
    expect(h.html()).not.toContain("req-action-500")
  })

  it("closes a stale confirmation before reloading its row", async () => {
    const write = vi.spyOn(portal, "portalJSON").mockRejectedValue(new PortalError(409, "req-conflict"))
    const reload = vi.fn()
    const h = createHarness<React.ComponentProps<typeof Action<unknown>>>(Action)
    h.render({ path: "/admin/api/people/alice/keys/k1/revoke", label: "Revoke", prompt: "Revoke key?", validate: () => true, done: vi.fn(), reload })
    const open = h.find((el) => el.props?.["aria-haspopup"] === "dialog")!
    ;(open.props.onClick as () => void)()
    h.render()
    const submit = () => h.find((el) => el.props?.["data-testid"] === "action-confirm-submit")!
    await (submit().props.onClick as () => Promise<void>)()
    h.render()
    expect(h.html()).toContain("req-conflict")
    expect(submit().props.disabled).toBe(true)
    const error = h.find((el) => typeof el.props?.retry === "function")!
    ;(error.props.retry as () => void)()
    h.render()
    expect(reload).toHaveBeenCalledOnce()
    expect(write).toHaveBeenCalledOnce()
    expect(h.html()).not.toContain('data-mock-dialog="open"')
  })

  it("keeps RestoreAction non-destructive in both inline banner and dialog usages", () => {
    const stopAtAction = new Set<unknown>([Action])
    const inline = expandWithFibers(React.createElement(RestoreAction, { user: "alice@acme.dev", prompt: "Restore access?", done: vi.fn() }), stopAtAction)
    const inlineAction = findElement(inline, (el) => el.type === Action)!
    expect(inlineAction.props?.destructive).toBeFalsy()

    const primary = expandWithFibers(React.createElement(RestoreAction, { user: "alice@acme.dev", primary: true, done: vi.fn() }), stopAtAction)
    const primaryAction = findElement(primary, (el) => el.type === Action)!
    expect(primaryAction.props?.destructive).toBeFalsy()
    expect(primaryAction.props?.primary).toBe(true)
  })

  it("explicitly marks Remove access, Release, and group Pause spending as destructive", () => {
    mockEnglishI18n()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (path?.endsWith("/holds")) {
        return { data: { holds: [{ request_id: "h1", state: "unconfirmed", started_at: "2026-12-20T00:00:00Z", held_until: "2026-12-21T00:00:00Z", model: "gpt-4", currency: "USD", amount: 1_000_000 }] }, loading: false, error: null, reload: vi.fn() }
      }
      return { data: { revision: 1, paused: false, limits: [] }, loading: false, error: null, reload: vi.fn() }
    })

    const grantTree = runWithFiber(createFiber(), () =>
      GrantRow({ grant: { user: "alice@acme.dev", capability: "model:gpt-4", revision: "seen", by: "eric@acme.dev", at: "2026-12-20T00:00:00Z" }, name: "Alice Chen", reload: vi.fn() }),
    )
    const grantAction = findElement(grantTree, (el) => el.type === Action)!
    expect(grantAction.props.destructive).toBe(true)
    expect(grantAction.props.path).toContain("?revision=seen")

    const holdsTree = runWithFiber(createFiber(), () => Holds({ path: "/admin/api/people/alice/limits/holds" }))
    const holdAction = findElement(holdsTree, (el) => el.type === Action)!
    expect(holdAction.props.destructive).toBe(true)

    const limitsTree = expandWithFibers(React.createElement(Limits, { path: "/admin/api/limits/groups/eng", group: groups[1] }), new Set<unknown>([Action]))
    const pauseAction = findElement(limitsTree, (el) => el.type === Action && el.props.label === "Pause spending")!
    expect(pauseAction.props.destructive).toBe(true)
  })
})

describe("issue #635 Fix 5: disclose owned active service accounts in Offboard dialog", () => {
  it("lists owned active service accounts escaped as text with /people?services link in Offboard dialog", () => {
    const owned: Service[] = [
      { id: "sa-1", name: "nightly-eval", owner: "dana@acme.dev", disabled: false, revision: 1, groups: [], keys: [] },
      { id: "sa-2", name: "<img src=x onerror=1>", owner: "dana@acme.dev", disabled: false, revision: 1, groups: [], keys: [] },
    ]
    const h = createHarness(MemberMenu)
    h.render({
      person: people[1],
      policy: basePolicy,
      self: "eric@acme.dev",
      password: false,
      ownedServices: owned,
      reloadPolicy: vi.fn(),
      done: vi.fn(),
    })
    const offboardItem = h.find((el) => el.props?.["data-act"] === "offboard")!
    ;(offboardItem.props.onSelect as () => void)()
    h.render()

    const html = h.html()
    expect(html).toContain('data-testid="offboard-owned-services"')
    expect(html).toContain("nightly-eval")
    expect(html).toContain("&lt;img src=x onerror=1&gt;")
    expect(html).not.toContain("<img src=x onerror=1>")
    expect(html).toContain('href="/people?services"')
  })

  it("omits warning when no active service accounts are owned, and shows error when service accounts could not be read", () => {
    const empty = createHarness(MemberMenu)
    empty.render({
      person: people[1],
      policy: basePolicy,
      self: "eric@acme.dev",
      password: false,
      ownedServices: [],
      reloadPolicy: vi.fn(),
      done: vi.fn(),
    })
    ;(empty.find((el) => el.props?.["data-act"] === "offboard")!.props.onSelect as () => void)()
    empty.render()
    expect(empty.html()).not.toContain('data-testid="offboard-owned-services"')

    const failed = createHarness(MemberMenu)
    failed.render({
      person: people[1],
      policy: basePolicy,
      self: "eric@acme.dev",
      password: false,
      servicesError: new PortalError(503, "req-sa-503"),
      reloadServices: vi.fn(),
      reloadPolicy: vi.fn(),
      done: vi.fn(),
    })
    ;(failed.find((el) => el.props?.["data-act"] === "offboard")!.props.onSelect as () => void)()
    failed.render()
    expect(failed.html()).toContain("req-sa-503")
    expect(failed.html()).toContain("Could not check whether this member owns active service accounts.")

    const loading = createHarness(MemberMenu)
    loading.render({
      person: people[1],
      policy: basePolicy,
      self: "eric@acme.dev",
      password: false,
      servicesLoading: true,
      reloadPolicy: vi.fn(),
      done: vi.fn(),
    })
    ;(loading.find((el) => el.props?.["data-act"] === "offboard")!.props.onSelect as () => void)()
    loading.render()
    const loadingHtml = loading.html()
    expect(loadingHtml).toContain('data-testid="offboard-services-loading"')
    expect(loadingHtml).toContain('role="status"')
    expect(loadingHtml).toContain("Checking owned service accounts…")
  })

  it("limits owned accounts to active ones and binds member grant confirmations to the reviewed revision", () => {
    mockEnglishI18n()
    const allServices: Service[] = [
      { id: "sa-owned-active", name: "keep-me", owner: "dana@acme.dev", disabled: false, revision: 1, groups: [], keys: [] },
      { id: "sa-owned-disabled", name: "skip-disabled", owner: "dana@acme.dev", disabled: true, revision: 1, groups: [], keys: [] },
      { id: "sa-other-active", name: "skip-other", owner: "eric@acme.dev", disabled: false, revision: 1, groups: [], keys: [] },
    ]
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (path === "/admin/api/people") return { data: { people }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      if (path === "/admin/api/service-accounts") return { data: { service_accounts: allServices }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      if (path === "/admin/api/entitlements") return { data: { groups, grants: [{ user: "dana@acme.dev", capability: "tool:web-search", by: "admin", at: "2026-12-20T00:00:00Z", revision: "reviewed" }] }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      if (path === "/admin/api/budget-pools") return { data: { pools: [] }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      if (path === "/portal/api/me") return { data: { principal: { user: "eric@acme.dev" } }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      if (path === "/auth/info") return { data: { password: false }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      if (path?.includes("/keys")) return { data: { keys: [] }, loading: false, refreshing: false, error: null, reload: vi.fn() }
      return { data: undefined, loading: false, refreshing: false, error: null, reload: vi.fn() }
    })
    vi.spyOn(portal, "useLastGood").mockImplementation(({ data }) => data)

    const outer = runWithFiber(createFiber(), () => MemberPage({ user: "dana@acme.dev" }))
    const inner = findElement(outer, (el) => typeof el.type === "function" && el.type.name === "Page")!
    const pageTree = runWithFiber(createFiber(), () => (inner.type as (p: Record<string, unknown>) => React.ReactNode)(inner.props))
    expect(findElement(pageTree, (el) => el.type === GrantRow)?.key).toBe("reviewed")
    const menu = findElement(pageTree, (el) => el.type === MemberMenu)!
    const owned = menu.props.ownedServices as Service[]
    expect(owned.map((s) => s.id)).toEqual(["sa-owned-active"])
  })
})

describe("member key limits", () => {
  const key = (overrides: Partial<Key>): Key => ({ id: "k", name: "laptop", prefix: "tla_1", service_account: false, ...overrides })
  function renderKeys(keys: Key[]) {
    setupWindowEventTarget()
    const h = createHarness(Keys)
    h.render({ keys, path: "/admin/api/people/alice/keys", now: Date.parse("2026-01-01T00:00:00Z"), reload: vi.fn(), selected: null })
    return h.html()
  }

  it("shows each key's limit, expiry, no limit and unreadable limits", () => {
    mockEnglishI18n()
    const html = renderKeys([
      key({ id: "scoped", name: "scoped", sub_budget_micros: 12_500_000, sub_budget_currency: "USD", expires_at: "2099-01-15T00:00:00Z" }),
      key({ id: "expired", name: "expired", expires_at: "2000-01-01T00:00:00Z" }),
      key({ id: "models", name: "models", allowed_models: ["tollarch/coding", "demo-*"] }),
      key({ id: "ip", name: "ip", ip_allowlist_cidr: "203.0.113.0/24" }),
      key({ id: "plain", name: "plain" }),
      key({ id: "service", name: "ci", service_account: true }),
      { id: "service-api", name: "report-job", prefix: "tla_2" },
      key({ id: "damaged", name: "damaged", limits_unreadable: true }),
    ])
    expect(html).toContain("Total cap $12.50")
    expect(html).toContain("Expires ")
    expect(html).toContain("Expired")
    expect(html).toContain("tollarch/coding")
    expect(html).toContain("demo-*")
    expect(html).toContain("IP restricted")
    expect(html).toContain("report-job")
    expect(html.match(/No limit/g)).toHaveLength(1)
    expect(html).toContain("cannot be read")
  })
})
