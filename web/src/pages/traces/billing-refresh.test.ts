import { act, createElement, type ReactElement, type ReactNode } from "react"
import { createRoot, type Root } from "react-dom/client"
import { beforeEach, expect, it, onTestFinished, vi } from "vitest"

type Refresh = { busy?: boolean; onClick?: () => void }
const state = vi.hoisted(() => ({
  page: undefined as { refresh?: Refresh } | undefined,
}))

vi.mock("@/components/portal", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/portal")>()
  return {
    ...actual,
    PortalPage: (props: { refresh?: Refresh; children?: ReactNode }) => {
      state.page = props
      return props.children ?? null
    },
  }
})

vi.mock("@/components/filters", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/filters")>()
  return { ...actual, ListFilters: () => null }
})

vi.mock("./billing-tables", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./billing-tables")>()
  return { ...actual, BillingSummary: () => null, BillingGroupsTable: () => null, BillingRequestsTable: () => null }
})

vi.mock("./detail", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./detail")>()
  return { ...actual, TraceSheet: () => null, TraceBody: () => null }
})

vi.mock("./filter-bar", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./filter-bar")>()
  return { ...actual, FilterBar: () => null }
})

vi.mock("@/components/ui/tooltip", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/ui/tooltip")>()
  return { ...actual, TooltipProvider: ({ children }: { children?: ReactNode }) => children ?? null }
})

import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import Traces from "../traces"
import { BillingView } from "./billing"

const routes = {
  people: "/admin/api/directory/names",
  billing: "/admin/api/usage/billing",
  entitlements: "/admin/api/entitlements",
  pools: "/admin/api/budget-pools",
  audit: "/admin/api/audit",
} as const
type Read = keyof typeof routes

const answers: Record<Read, unknown> = {
  people: { people: [], service_accounts: [] },
  billing: { totals: { settled_micros: {}, requests: {} }, by_group: {}, requests: [], count: 0 },
  entitlements: { groups: [], grants: [] },
  pools: { pools: [] },
  audit: { rows: [], matched: 0, summary: { calls: 0, failed: 0, unknown: 0, buckets: [] }, choices: { models: [], accounts: [] } },
}

type Offer = { respond: (data: unknown, status?: number) => void; reject: (error: Error) => void }
let calls: Record<string, number>
let offers: Record<string, Offer[]>

const readOf = (pathname: string): Read | undefined =>
  (Object.keys(routes) as Read[]).find(key => pathname === routes[key])

function offer(key: Read): Offer {
  const pending = offers[key]?.shift()
  if (!pending) throw new Error(`no request for ${key}`)
  return pending
}

// Resolves one pending request and lets its promise chain and React effects run.
async function respond(key: Read, data: unknown = answers[key], status = 200) {
  await respondAll([[key, data, status]])
}

async function respondAll(items: [Read, unknown?, number?][]) {
  await act(async () => {
    for (const [key, data = answers[key], status = 200] of items) offer(key).respond(data, status)
    await new Promise(resolve => setTimeout(resolve, 0))
  })
}

function mountTraces() {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("localStorage", { getItem: () => "", setItem() {}, removeItem() {} })
  vi.stubGlobal("fetch", vi.fn((input: string | URL | Request, init?: RequestInit) => {
    const href = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
    const pathname = new URL(href).pathname
    const key = readOf(pathname)
    if (!key) return Promise.resolve(Response.json({}))
    calls[key] = (calls[key] ?? 0) + 1
    return new Promise<Response>((resolve, reject) => {
      const pending: Offer = {
        respond: (data, status = 200) => resolve(Response.json(data, { status })),
        reject,
      }
      const list = (offers[key] ??= [])
      list.push(pending)
      const stop = () => {
        const index = list.indexOf(pending)
        if (index >= 0) list.splice(index, 1)
        reject(new Error("aborted"))
      }
      const signal = init?.signal
      if (signal?.aborted) stop()
      else signal?.addEventListener("abort", stop, { once: true })
    })
  }))
  const doc = Object.assign(new EventTarget(), { documentElement: { lang: "" } })
  const make = (type: number): object => Object.assign(new EventTarget(), {
    nodeType: type, nodeName: type === 3 ? "#text" : "DIV", tagName: type === 3 ? undefined : "DIV",
    ownerDocument: doc, style: {}, nodeValue: "", value: "",
    setAttribute() {}, removeAttribute() {}, appendChild() {}, insertBefore() {}, removeChild() {},
  })
  Object.assign(doc, {
    createElement: () => make(1), createElementNS: () => make(1),
    createTextNode: (text: string) => Object.assign(make(3), { nodeValue: text }),
    getElementById: () => null, querySelector: () => null, querySelectorAll: () => [],
    body: make(1),
  })
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", Object.assign(new EventTarget(), {
    location: new URL("https://portal.invalid/traces?view=billing"),
    history: { state: null, replaceState() {}, pushState() {}, back() {} },
    document: doc, HTMLIFrameElement: class {}, setTimeout, clearTimeout,
    matchMedia: () => Object.assign(new EventTarget(), { matches: false }),
  }))
  const root: Root = createRoot(make(1) as HTMLElement)
  const render = (hash: string) => act(async () => {
    root.render(createElement(I18nProvider, { children: createElement(TimeZoneProvider, {
      local: "UTC", children: createElement(Traces, { hash, title: "" }),
    }) }))
  })
  const clickRefresh = () => act(async () => {
    const refresh = state.page?.refresh
    if (!refresh) throw new Error("no refresh button")
    refresh.onClick?.()
    await new Promise(resolve => setTimeout(resolve, 0))
  })
  const cleanup = async () => {
    await act(async () => root.unmount())
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  }
  return { root, render, clickRefresh, refresh: () => state.page?.refresh, cleanup }
}

beforeEach(() => {
  state.page = undefined
  calls = {}
  offers = {}
})

it("keeps the refresh busy while the Billing view reads its report and pools at first load", async () => {
  const { render, refresh, cleanup } = mountTraces()
  onTestFinished(cleanup)
  await render("#traces?view=billing")
  expect(refresh()?.busy).toBe(true)

  await respond("people")
  expect(refresh()?.busy).toBe(true)
  await respond("billing")
  expect(refresh()?.busy).toBe(true)
  await respond("entitlements")
  expect(refresh()?.busy).toBe(true)
  await respond("pools")
  expect(refresh()?.busy).toBe(false)
})

it("stays busy for every read that the Billing refresh starts", async () => {
  const { render, refresh, clickRefresh, cleanup } = mountTraces()
  onTestFinished(cleanup)
  await render("#traces?view=billing")
  await respondAll([["people"], ["billing"], ["entitlements"], ["pools"]])
  expect(refresh()?.busy).toBe(false)

  for (const remaining of ["people", "billing", "pools"] as const) {
    const before = { ...calls }
    await clickRefresh()
    expect(calls.people).toBe((before.people ?? 0) + 1)
    expect(calls.billing).toBe((before.billing ?? 0) + 1)
    expect(calls.pools).toBe((before.pools ?? 0) + 1)
    expect(refresh()?.busy, `${remaining} issued`).toBe(true)

    for (const key of ["people", "billing", "pools"] as const) if (key !== remaining) await respond(key)
    expect(refresh()?.busy, `${remaining} last`).toBe(true)
    await respond(remaining)
    expect(refresh()?.busy, `${remaining} finished`).toBe(false)
  }
})

it("reads again after a failed Billing refresh and keeps the button busy", async () => {
  for (const failed of ["people", "billing", "pools"] as const) {
    state.page = undefined
    calls = {}
    offers = {}
    const { render, refresh, clickRefresh, cleanup } = mountTraces()
    try {
      await render("#traces?view=billing")
      for (const key of ["people", "billing", "entitlements", "pools"] as const) {
        await respond(key, answers[key], key === failed ? 503 : 200)
      }
      expect(refresh()?.busy, `${failed} error`).toBe(false)

      const entitlements = calls.entitlements
      await clickRefresh()
      expect(refresh()?.busy, `${failed} retry`).toBe(true)
      expect(calls.entitlements).toBe(entitlements)
      await respondAll([["people"], ["billing"], ["pools"]])
      expect(refresh()?.busy, `${failed} recovered`).toBe(false)
    } finally {
      await cleanup()
    }
  }
})

it("clears the Billing busy report when leaving the tab while reads are pending", async () => {
  const { render, refresh, clickRefresh, cleanup } = mountTraces()
  onTestFinished(cleanup)
  await render("#traces?view=billing")
  await respondAll([["people"], ["billing"], ["entitlements"], ["pools"]])
  await clickRefresh()
  expect(refresh()?.busy).toBe(true)

  await render("#traces?")
  expect(refresh()?.busy).toBe(false)
  await respond("audit")
  expect(refresh()?.busy).toBe(false)

  await render("#traces?view=billing")
  expect(refresh()?.busy).toBe(true)
  await respondAll([["people"], ["billing"], ["entitlements"], ["pools"]])
  expect(refresh()?.busy).toBe(false)
})

it("tells the page that the Billing part is no longer reading when it unmounts", async () => {
  const busy: boolean[] = []
  const reads: Record<string, { loading?: boolean; refreshing?: boolean }> = {
    "/admin/api/usage/billing": { loading: true },
    "/admin/api/budget-pools": { loading: true },
  }
  vi.spyOn(portal, "usePortal").mockImplementation((path) => {
    const read = (path ? reads[path] : undefined) ?? {}
    return { data: undefined, error: null, loading: !!read.loading, refreshing: !!read.refreshing, reload: vi.fn() } as ReturnType<typeof portal.usePortal>
  })
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("localStorage", { getItem: () => "", setItem() {}, removeItem() {} })
  const doc = Object.assign(new EventTarget(), { documentElement: { lang: "" } })
  const make = (type: number): object => Object.assign(new EventTarget(), {
    nodeType: type, nodeName: type === 3 ? "#text" : "DIV", tagName: type === 3 ? undefined : "DIV",
    ownerDocument: doc, style: {}, nodeValue: "", value: "",
    setAttribute() {}, removeAttribute() {}, appendChild() {}, insertBefore() {}, removeChild() {},
  })
  Object.assign(doc, {
    createElement: () => make(1), createElementNS: () => make(1),
    createTextNode: (text: string) => Object.assign(make(3), { nodeValue: text }),
    body: make(1),
  })
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", Object.assign(new EventTarget(), {
    location: new URL("https://portal.invalid/traces?view=billing"), document: doc,
    HTMLIFrameElement: class {}, setTimeout, clearTimeout,
  }))
  const root = createRoot(make(1) as HTMLElement)
  let mounted = true
  onTestFinished(async () => {
    if (mounted) await act(async () => root.unmount())
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })
  const page = (onBusy: (busy: boolean) => void): ReactElement => createElement(I18nProvider, {
    children: createElement(TimeZoneProvider, { local: "UTC", children: createElement(BillingView, {
      query: new URLSearchParams({ view: "billing" }), page: 0, names: new Map(), services: [],
      defaultBounds: { from: "2026-12-01T00:00:00.000Z", to: "2027-01-01T00:00:00.000Z" },
      refresh: 0, write: () => {}, open: () => {}, onBusy,
    } as Parameters<typeof BillingView>[0]) }),
  })
  await act(async () => { root.render(page(value => busy.push(value))) })
  expect(busy.at(-1)).toBe(true)
  mounted = false
  await act(async () => root.unmount())
  expect(busy.at(-1)).toBe(false)
})
