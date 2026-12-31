import { act, createContext, createElement, useContext, useRef, useState, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import { usePageLeave } from "@/lib/use-page-leave"
import { TimeZoneProvider } from "@/lib/time-zone"
import InboxPage from "../inbox"
import PluginsPage from "../plugins"
import UsagePage from "../usage"
import { AddRoute } from "../models/add"
import type { Changes } from "../models/changes"
import type { Account, Directory } from "../models/data"
import { ChangeLimit } from "../people/change-limit"
import { RevokeConfirm } from "../keys"
import { ManagedServiceContents } from "../keys/managed-services"
import { LeaveQuestion, useLeaveQuestion } from "../settings/leave"
import PeoplePage from "../people"
import { grantPath } from "../people/data"
import { Action } from "../people/actions"
import { MemberGroups, Services } from "../people/access"
import { ServiceApprovals } from "../people/service-approvals"

// Radix checks for a DOM at module load, before mountHost installs the test window.
vi.hoisted(() => {
  vi.stubGlobal("window", { document: { createElement: () => {} } })
})
vi.unstubAllGlobals()

const PopoverCtx = createContext<{ open: boolean; onOpenChange: (v: boolean) => void }>({
  open: false,
  onOpenChange: () => {},
})

vi.mock("@/components/ui/popover", () => ({
  Popover: ({ open = false, onOpenChange = () => {}, children }: { open?: boolean; onOpenChange?: (v: boolean) => void; children?: React.ReactNode }) =>
    createElement(PopoverCtx.Provider, { value: { open, onOpenChange } }, children),
  PopoverAnchor: ({ children }: { children?: React.ReactNode }) => children,
  PopoverTrigger: ({ children }: { children?: React.ReactNode }) => {
    const ctx = useContext(PopoverCtx)
    return createElement("div", { onClick: () => ctx.onOpenChange(!ctx.open) }, children)
  },
  PopoverContent: ({ children }: { children?: React.ReactNode }) => {
    const ctx = useContext(PopoverCtx)
    return ctx.open ? createElement("div", { "data-testid": "mock-popover-content" }, children) : null
  },
}))

let closeSheet: ((event: Event) => void) | undefined
let openSheet: ((event: Event) => void) | undefined
let closeDialog: ((event: Event) => void) | undefined
let retainClosingSheet = false
let opener: { keep?: () => void; restore?: (event: Event) => void } = {}
const SheetCtx = createContext<{ onOpenChange?: (v: boolean) => void }>({})
vi.mock("@/components/ui/sheet", () => ({
  Sheet: ({ open, onOpenChange, children }: { open?: boolean; onOpenChange?: (v: boolean) => void; children?: React.ReactNode }) =>
    open || retainClosingSheet ? createElement(SheetCtx.Provider, { value: { onOpenChange } }, createElement("div", { "data-testid": "mock-sheet-open" }, children)) : null,
  SheetContent: ({ children, onOpenAutoFocus, onCloseAutoFocus }: {
    children?: React.ReactNode
    onOpenAutoFocus?: (event: Event) => void
    onCloseAutoFocus?: (event: Event) => void
  }) => {
    openSheet = onOpenAutoFocus
    closeSheet = onCloseAutoFocus
    return createElement("div", null, children)
  },
  SheetTrigger: ({ children }: { children?: React.ReactNode }) => createElement("div", null, children),
  SheetHeader: ({ children }: { children?: React.ReactNode }) => createElement("div", null, children),
  SheetFooter: ({ children }: { children?: React.ReactNode }) => createElement("div", null, children),
  SheetTitle: ({ children, className }: { children?: React.ReactNode; className?: string }) => createElement("h2", { className }, children),
  SheetDescription: ({ children }: { children?: React.ReactNode }) => createElement("p", null, children),
  SheetClose: ({ children }: { children?: React.ReactNode }) => {
    const { onOpenChange } = useContext(SheetCtx)
    return createElement("div", { onClick: () => onOpenChange?.(false) }, children)
  },
}))

vi.mock("@/components/ui/dialog", async importOriginal => ({
  ...await importOriginal<typeof import("@/components/ui/dialog")>(),
  Dialog: ({ open, children }: { open?: boolean; children?: React.ReactNode }) =>
    open ? createElement("div", { "data-testid": "mock-dialog-open" }, children) : null,
  DialogContent: ({ children, closeLabel: _c, showCloseButton: _s, onCloseAutoFocus: _f, ...rest }: Record<string, unknown> & { children?: React.ReactNode }) => {
    closeDialog = _f as (event: Event) => void
    if (rest["data-testid"] === "sa-create-discard-dialog") {
      opener = { keep: rest.onOpenAutoFocus as () => void, restore: _f as (event: Event) => void }
    }
    void _s
    return createElement("div", { ...Object.fromEntries(Object.entries(rest).filter(([key]) => !key.startsWith("on"))), "data-close": _c }, children)
  },
  DialogHeader: ({ children }: { children?: React.ReactNode }) => createElement("div", null, children),
  DialogTitle: ({ children }: { children?: React.ReactNode }) => createElement("h2", null, children),
  DialogDescription: ({ children }: { children?: React.ReactNode }) => createElement("p", null, children),
}))

afterEach(() => {
  retainClosingSheet = false
  closeDialog = undefined
  opener = {}
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const populated: Record<string, unknown> = {
  "/admin/api/requests?status=pending": {
    requests: [
      { id: "req-1", user: "alice", capability: "model:managed/gpt-5", reason: "Need coding assistant", status: "pending" },
      { id: "req-2", user: "bob", capability: "model:managed/claude-opus-4-6", reason: "Architecture review", status: "pending" },
    ],
  },
  "/admin/api/requests": {
    requests: [
      { id: "req-old-1", user: "alice", capability: "model:managed/gpt-4.1", reason: "Done", status: "approved" },
      { id: "req-old-2", user: "bob", capability: "model:managed/o3", reason: "No budget", status: "rejected", decided_by: "alice", decided_at: "2026-12-03T08:00:00Z", note: "Use Sonnet" },
    ],
  },
  "/admin/api/drift": {
    drifted: { "mcp-docs/search": { pending_description: "Updated search parameter schema" } },
  },
  "/admin/api/connections": {
    connections: [{ id: "openai-main", name: "OpenAI Main", sync_state: { upstream: [{ status: "new" }, { status: "new" }] } }],
  },
  "/admin/api/channels": {
    channels: [{ id: "r-cool", name: "Primary line", model: "gpt-5", enabled: true, connection_id: "openai-main" }],
    channel_status: { "r-cool": { state: "cooldown", failing: true, connection_id: "openai-main" } },
  },
  "/admin/api/people": {
    people: [
      { user: "alice", name: "Alice Chen", email: "alice@acme.dev", source: "oidc", groups: ["product_team"], calls: 10, spent: { USD: 85 }, pending_cost_rows: 0 },
      { user: "bob", name: "Bob Wang", email: "bob@acme.dev", source: "oidc", groups: ["product_team"], calls: 4, spent: { USD: 12 }, pending_cost_rows: 0 },
      { user: "eric@acme.dev", name: "Eric Cao", email: "eric@acme.dev", source: "oidc", groups: ["admins"], admin: true, calls: 20, spent: { USD: 30 }, pending_cost_rows: 0 },
      { user: "dana@acme.dev", name: "Dana Lin", email: "dana@acme.dev", source: "oidc", groups: ["admins"], admin: true, calls: 5, spent: { USD: 5 }, pending_cost_rows: 0 },
      { user: "retired@acme.dev", name: "Retired Admin", email: "retired@acme.dev", source: "oidc", disabled: "2026-11-01T00:00:00Z", groups: ["admins"], admin: true, calls: 0, spent: {}, pending_cost_rows: 0 },
    ],
  },
  "/admin/api/entitlements": {
    groups: [
      { name: "admins", admin: true, members: ["eric@acme.dev", "dana@acme.dev", "retired@acme.dev"], allow: ["*"] },
      { name: "product_team", admin: false, members: ["alice", "bob"], allow: [],
        access: { all_models: false, providers: [], patterns: [], models: ["managed/ui-open-model", "managed/yaml-locked-model"],
          configured: ["managed/yaml-locked-model"], web_search: true, search_configured: true, other: [], revision: "r" }, member_limits: [] },
    ],
    grants: [],
  },
  "/admin/api/service-accounts": {
    service_accounts: [{ id: "sa-ci", name: "Nightly CI", owner: "retired@acme.dev", disabled: false, needs_owner: true, revision: 3, groups: ["eng"] }],
  },
  "/admin/api/overview": {
    service_accounts_needing_owner: [],
    budget: { near_budget: [{ user: "alice", name: "Alice Chen", currency: "USD", spent: 85, limit: 100 }] },
  },
  "/admin/api/budget-pools": { pools: [] },
  "/admin/api/pending": {
    actionable: [
      { kind: "access_request", id: "req-1" },
      { kind: "access_request", id: "req-2" },
      { kind: "route", id: "r-cool" },
    ],
    watch: [
      { kind: "tool_change", id: "mcp-docs/search" },
      { kind: "service_account_owner", id: "sa-ci" },
    ],
    unknown: [],
  },
}

const clean: Record<string, unknown> = {
  "/admin/api/requests?status=pending": { requests: [] },
  "/admin/api/drift": { drifted: {} },
  "/admin/api/connections": { connections: [] },
  "/admin/api/channels": { channels: [], channel_status: {} },
  "/admin/api/people": { people: [] },
  "/admin/api/entitlements": { groups: [], grants: [] },
  "/admin/api/service-accounts": { service_accounts: [] },
  "/admin/api/overview": { service_accounts_needing_owner: [], budget: { near_budget: [] } },
  "/admin/api/budget-pools": { pools: [] },
  "/admin/api/pending": { actionable: [], watch: [], unknown: [] },
}

class HostNode {
  static readonly DOCUMENT_NODE = 9
  nodeType: number
  nodeName: string
  tagName: string
  nodeValue?: string
  ownerDocument: unknown
  parentNode: HostNode | null = null
  children: HostNode[] = []
  attrs = new Map<string, string>()
  listeners = new Map<string, ((ev: unknown) => void)[]>()
  style: Record<string, unknown> = { setProperty(k: string, v: string) { this[k] = v } }
  classList = { toggle() {} }
  _value?: string
  _checked = false
  indeterminate = false

  constructor(tag: string, type = 1) {
    this.nodeType = type
    this.nodeName = this.tagName = tag.toUpperCase()
    this.ownerDocument = globalThis.document
  }
  get firstChild(): HostNode | null { return this.children[0] ?? null }
  get lastChild(): HostNode | null { return this.children.at(-1) ?? null }
  get options() { return this.children }
  get textContent(): string { return this.nodeValue ?? this.children.map((n) => n.textContent).join("") }
  set textContent(text: string) {
    this.children = []
    if (text !== "") this.appendChild((globalThis.document as unknown as { createTextNode: (t: string) => HostNode }).createTextNode(text))
  }
  get isConnected(): boolean { return this === (globalThis.document as unknown as { body: HostNode }).body || !!this.parentNode?.isConnected }
  get disabled() { return this.attrs.has("disabled") }
  get value() { return this._value ?? this.attrs.get("value") ?? "" }
  set value(v: string) { this._value = String(v) }
  get checked() { return !!this._checked }
  set checked(v: boolean) { this._checked = !!v }
  get type() { return this.attrs.get("type") ?? (this.tagName === "INPUT" ? "text" : "") }
  set type(v: string) { this.setAttribute("type", v) }
  focus() { Object.assign(document, { activeElement: this }) }
  matches() { return false }
  closest(selector: string): HostNode | null {
    if (selector !== '[role="dialog"]') return null
    if (this.getAttribute("role") === "dialog") return this
    return this.parentNode?.closest(selector) ?? null
  }
  querySelector(selector: string) {
    if (selector === "input:checked, input:not(:disabled)") return this.all().find(n => n.tagName === "INPUT" && !n.disabled)
    return null
  }
  appendChild(node: HostNode) { this.insertBefore(node, null) }
  insertBefore(node: HostNode, next: HostNode | null) {
    node.parentNode?.removeChild(node)
    node.parentNode = this
    this.children.splice(next ? this.children.indexOf(next) : this.children.length, 0, node)
  }
  removeChild(node: HostNode) {
    const idx = this.children.indexOf(node)
    if (idx >= 0) this.children.splice(idx, 1)
    node.parentNode = null
    // A browser gives the focus back to the page when the focused node leaves it.
    if (node.all().includes(document.activeElement as unknown as HostNode)) Object.assign(document, { activeElement: document.body })
  }
  setAttribute(k: string, v: string) { this.attrs.set(k, String(v)) }
  setAttributeNS(_ns: string, k: string, v: string) { this.setAttribute(k, v) }
  removeAttribute(k: string) { this.attrs.delete(k) }
  getAttributeNames() { return [...this.attrs.keys()] }
  getAttribute(k: string) { return this.attrs.get(k) ?? null }
  addEventListener(type: string, fn: (ev: unknown) => void, capture?: boolean) {
    const key = type + !!capture
    this.listeners.set(key, [...(this.listeners.get(key) ?? []), fn])
  }
  removeEventListener(type: string, fn: (ev: unknown) => void, capture?: boolean) {
    const key = type + !!capture
    this.listeners.set(key, (this.listeners.get(key) ?? []).filter((f) => f !== fn))
  }
  async emit(type: string, detail?: number) {
    const ev = { type, detail, target: this, currentTarget: this, preventDefault() {} }
    const chain: HostNode[] = [this]
    for (let n: HostNode | null = this.parentNode; n; n = n.parentNode) chain.push(n)
    await act(async () => {
      for (const capture of [true, false]) {
        for (const node of capture ? chain.toReversed() : chain) {
          for (const fn of node.listeners.get(type + capture) ?? []) {
            fn.call(node, ev)
          }
        }
      }
    })
  }
  async click() {
    if (this.type === "checkbox") {
      this._checked = !this._checked
      await this.emit("click")
      await this.emit("change")
      return
    }
    await this.emit("click")
  }
  async changeValue(next: string) {
    this._value = next
    await this.emit("input")
    await this.emit("change")
  }
  all(): HostNode[] {
    return [this, ...this.children.flatMap((c) => c.all())]
  }
  byTestId(id: string): HostNode | undefined {
    return this.all().find((n) => n.getAttribute("data-testid") === id)
  }
  buttonsByText(label: string): HostNode[] {
    return this.all().filter((n) => n.tagName === "BUTTON" && n.textContent.trim() === label)
  }
}

// What the gateway answers to a decision.
const decided = (path: string, init?: RequestInit) => ({
  id: path.split("/").at(-1), status: (JSON.parse(String(init?.body)) as { approve: boolean }).approve ? "approved" : "rejected",
})

async function mountHost(element: ReactElement, locale = "en", initialUrl = "https://portal.invalid/inbox") {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("localStorage", { getItem: () => locale, setItem: () => {} })
  const docTarget = new EventTarget()
  const body = new HostNode("body")
  const doc = Object.assign(docTarget, {
    nodeType: 9,
    body,
    documentElement: new HostNode("html"),
    activeElement: body,
    querySelector: () => null,
    getElementById: (id: string) => body.all().find((node) => node.getAttribute("id") === id) ?? null,
    createElement: (tag: string) => new HostNode(tag),
    createElementNS: (_ns: string, tag: string) => new HostNode(tag),
    createTextNode: (text: string) => Object.assign(new HostNode("#text", 3), { nodeValue: String(text) }),
  })
  body.ownerDocument = doc
  const container = new HostNode("div")
  container.ownerDocument = doc
  body.appendChild(container)
  vi.stubGlobal("document", doc)
  const entries: { url: URL; state: unknown }[] = [{ url: new URL(initialUrl), state: null }]
  const win = Object.assign(new EventTarget(), {
    document: doc,
    location: entries[0].url,
    history: {
      get state() { return entries.at(-1)?.state ?? null },
      get length() { return entries.length },
      pushState(state: unknown, _title: string, url: string | URL) { entries.push({ state, url: new URL(url, win.location) }); win.location = entries.at(-1)!.url },
      replaceState(state: unknown, _title: string, url: string | URL) { entries.pop(); this.pushState(state, _title, url) },
      back() {
        if (entries.length <= 1) return
        entries.pop()
        win.location = entries.at(-1)!.url
        if (win.dispatchEvent(new Event("tollarch:before-popstate", { cancelable: true }))) win.dispatchEvent(new Event("popstate"))
      },
    },
    navigator: { languages: [locale] },
    HTMLIFrameElement: class {},
    HTMLSelectElement: HostNode,
    getComputedStyle: () => ({ animationName: "none" }),
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
    setTimeout,
    clearTimeout,
  })
  Object.assign(doc, { defaultView: win, oninput: null })
  vi.stubGlobal("Node", HostNode)
  vi.stubGlobal("DocumentFragment", class extends HostNode {
    constructor() { super("#document-fragment", 11) }
  })
  // The host has no fieldsets. Radix still creates and disconnects an observer.
  vi.stubGlobal("MutationObserver", class {
    disconnect() {}
  })
  vi.stubGlobal("Element", HostNode)
  vi.stubGlobal("HTMLElement", HostNode)
  vi.stubGlobal("window", win)
  const { createRoot } = await import("react-dom/client")
  const root = createRoot(container as unknown as HTMLElement)
  await act(async () => {
    root.render(createElement(I18nProvider, { children: element }))
  })
  return {
    container,
    win: window,
    unmount: async () => {
      await act(async () => root.unmount())
    },
  }
}

describe("empty queues and lists", () => {
  function emptyLists() {
    const reads: Record<string, unknown> = {
      "/admin/api/extensions": { revision: 1, installed: {}, bindings: {}, managed: [], catalog: { configured: true, offers: [] } },
      "/portal/api/models": { models: [] },
      "/portal/api/keys": { keys: [] },
      "/portal/api/me/limits": { limits: [] },
    }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? reads[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    vi.spyOn(portal, "portalJSON").mockResolvedValue({ recent: [], matched: 0, summary: { calls: 0, cost: {} } })
  }

  it("only offers to clear a plugin search when one is active", () => {
    emptyLists()
    const show = (hash: string) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(PluginsPage, { hash, title: "Plugins" })))
    const empty = show("#plugins")
    expect(empty).toContain("No signed packages")
    expect(empty).not.toContain("No matching plugins")
    expect(empty).not.toContain("Clear filters")
    for (const params of ["plugin=removed", "kind=provider", "kind=provider&subtype=subscription"]) {
      const filtered = show("#plugins?" + params)
      expect(filtered).toContain("No matching plugins")
      expect(filtered).toContain("Clear filters")
    }
  })

  it.each(["plugins", "usage"])("returns keyboard focus after clearing an empty %s search", async page => {
    emptyLists()
    const target = page === "plugins" ? "plugins?plugin=missing" : "usage?range=month"
    const element = page === "plugins"
      ? createElement(PluginsPage, { hash: "#" + target, title: "Plugins" })
      : createElement(UsagePage, { hash: "#" + target })
    const { container, unmount } = await mountHost(element, "en", "https://portal.invalid/" + target)
    try {
      const reset = container.buttonsByText("Clear filters")[0]
      reset.focus()
      await reset.emit("click", 0)
      expect(document.activeElement?.getAttribute("type")).toBe("search")
      expect(container.buttonsByText("Clear filters")).toHaveLength(0)
    } finally {
      await unmount()
    }
  })

  it("distinguishes ordering an empty usage list from narrowing the period or the requests", async () => {
    emptyLists()
    for (const params of ["", "sort=duration", "q=++", "range=month", "failed=1", "q=missing", "client=pi", "key=lost", "model=x", "cost=uncounted&from=2026-01-01&to=2026-01-02"]) {
      const { container, unmount } = await mountHost(createElement(UsagePage, { hash: "#usage?" + params }), "en", "https://portal.invalid/usage?" + params)
      try {
        expect(container.textContent).toContain("No requests in this view")
        const empty = container.all().find(n => n.tagName === "DIV" && n.getAttribute("data-state") === "empty")
        const showReset = !["", "sort=duration", "q=++"].includes(params) && !params.startsWith("cost=")
        expect(empty?.buttonsByText("Clear filters"), params).toHaveLength(showReset ? 1 : 0)
        if (params.startsWith("cost=")) {
          expect(container.byTestId("usage-uncounted")?.buttonsByText("Clear filters")).toHaveLength(1)
          expect(empty?.textContent).toContain("Try another date range or clear your filters.")
        }
      } finally {
        await unmount()
      }
    }
  })
})

describe("inbox workbench", () => {
  it.each([
    ["history=1&providerChange=notice%201", "providerChange=notice+1", "Atlas Pro"],
    ["providerChange=gone&history=1", "providerChange=gone", "This notice is no longer in the Inbox."],
    ["providerChange=%20&history=1", "history=1", "Processed request history"],
    ["history=1&providerChange=a&providerChange=b", "history=1", "Processed request history"],
  ])("opens one panel and returns straight to the list for %s", async (query, panel, title) => {
    const data = {
      ...populated,
      "/admin/api/provider-changes": {
        items: [{ id: "notice 1", model: "Atlas Pro", account: "Atlas", kind: "addition", deferred: false,
          source: "list", observed: "2026-12-01T00:00:00Z", effective: {} }],
        unchecked: [],
      },
    } as Record<string, unknown>
    const reads = vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }) as never)
    const list = "https://portal.invalid/inbox?tag=Ops%2BQA&tag=two"
    const { container, win, unmount } = await mountHost(createElement(InboxPage), "en", `${list}&${query}#queue`)
    try {
      const sheets = container.all().filter(n => n.getAttribute("data-testid") === "mock-sheet-open")
      expect(sheets).toHaveLength(1)
      expect(sheets[0].textContent).toContain(title)
      expect(reads.mock.calls.map(([path]) => path)).not.toContain(panel === "history=1" ? "/admin/api/provider-changes" : "/admin/api/requests")
      expect(win.location.href).toBe(`${list}&${panel}#queue`)
      expect(win.history.length).toBe(2)
      await act(async () => { win.history.back() })
      expect(win.location.href).toBe(`${list}#queue`)
      expect(container.byTestId("mock-sheet-open")).toBeUndefined()
    } finally {
      await unmount()
    }
  })

  it("renders count-free idle history label, decisions in words with explicit personal scope, searchable owner picker, and deep-linked budget member URL", () => {
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? populated[path] : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(html).toContain('data-testid="inbox-page"')
    // Requirement 1: No misleading "(0)" before history is loaded
    expect(html).toContain(">History<")
    expect(html).not.toContain("History (0)")
    // Requirement 2: Approve / Decline in words, each naming its request + explicit personal approval scope, said once
    expect(html).not.toContain('data-testid="inbox-select-all"')
    expect(html).not.toContain('data-testid="inbox-batch-approve"')
    expect(html).not.toContain('data-testid="inbox-select-req-1"')
    expect(html.match(/>Approve</g)).toHaveLength(2)
    expect(html.match(/>Decline</g)).toHaveLength(2)
    expect(html).toContain('data-testid="inbox-approve-req-1"')
    expect(html).toContain('aria-label="Approve gpt-5 for Alice Chen"')
    expect(html).toContain('data-testid="inbox-reject-req-1"')
    expect(html).toContain('aria-label="Decline gpt-5 for Alice Chen"')
    expect(html.match(/Approving grants access to this member only\./g)).toHaveLength(1)
    expect(html).toContain("Approving grants access to this member only.")
    // Requirement 3: Inline searchable service-account owner picker + Assign button + secondary link
    expect(html).toContain('data-testid="inbox-sa-owner-sa-ci"')
    expect(html).toContain('data-testid="inbox-sa-assign-sa-ci"')
    expect(html).toContain("Select a new owner")
    expect(html).not.toContain("Dana Lin")
    expect(html).not.toContain("dana@acme.dev")
    expect(html).not.toContain("Retired Admin")
    expect(html).toContain('href="/people?services=&amp;from=%2Finbox"')
    // Requirement 4: Deep-link near-budget member to their page
    expect(html).toContain('href="/people/alice?from=%2Finbox"')
    expect(html).toContain('href="/vendors?connection=openai-main&amp;from=%2Finbox"')
    expect(html).toContain("mcp-docs/search")
    expect(html).toContain("Nightly CI")
    expect(html).not.toContain('data-testid="inbox-zero"')
  })

  it("names the month of the limits beside the budget warnings, unless the page has the same zone", () => {
    const budget = (month_timezone: string | undefined, local: string) => {
      const overview = populated["/admin/api/overview"] as { budget: object }
      const data = { ...populated, "/admin/api/overview": { ...overview, budget: { ...overview.budget, month_timezone } } } as Record<string, unknown>
      vi.spyOn(portal, "usePortal").mockImplementation((path) => ({ data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }) as never)
      const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(TimeZoneProvider, { local, children: createElement(InboxPage) }) }))
      return html.slice(html.indexOf('data-testid="inbox-budget"')).split("</section>")[0]
    }
    expect(budget("Asia/Shanghai", "UTC")).toContain(">This month (UTC+8)<")
    expect(budget("UTC", "Asia/Shanghai")).toContain(">This month (UTC)<")
    expect(budget(undefined, "Asia/Shanghai")).toContain(">This month (UTC)<")
    for (const same of [budget("Asia/Shanghai", "Asia/Shanghai"), budget("UTC", "UTC")]) {
      expect(same).toContain("Members near monthly budget")
      expect(same).not.toContain("This month")
    }
    expect(budget("Asia/Shanghai", "Asia/Tokyo")).not.toContain("UTC day")
  })

  it("renders clean inbox-zero state when all queues are empty", () => {
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? clean[path] : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(html).toContain('data-testid="inbox-zero"')
    expect(html).toContain('data-state="empty"')
    expect(html).toContain("All clear")
    expect(html).toContain("No access requests, tool changes or provider checks need your attention.")
    expect(html).toContain("flex-col items-center")
    expect(html).not.toMatch(/data-testid="inbox-zero"[^>]*border-y/)
  })

  it("says that the tool changes could not be read, and not that all is clear (#667)", () => {
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      const unread = path === "/admin/api/drift"
      return {
        data: path && !unread ? clean[path] : undefined,
        error: unread ? new portal.PortalError(503, "req-drift") : null,
        loading: false,
        refreshing: false,
        reload: vi.fn(),
      }
    })
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(html).toContain('role="alert"')
    expect(html).toContain("The list of tool version changes could not be read.")
    expect(html).toContain("req-drift")
    expect(html).toContain(">Try again<")
    expect(html).not.toContain('data-testid="inbox-zero"')
  })

  it("allows the version of a tool that is on the page, and shows the newer one after a refusal (#692)", async () => {
    let waiting: { pending: string; description: string; pending_description?: string } = { pending: "v2", description: "Search.", pending_description: "Search by title." }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path === "/admin/api/drift" ? { drifted: { "docs/pages/search": waiting } } : path ? clean[path] : undefined,
      error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    const sent: [string, unknown][] = []
    vi.spyOn(portal, "portalFetch").mockImplementation(async (path, init) => {
      sent.push([path, JSON.parse(String(init?.body))])
      waiting = { pending: "v3", description: "" } // an empty new description is not in the answer
      return new Response("{}", { status: 409, headers: { "X-Tollarch-Request-Id": "req-409" } })
    })
    const { container, unmount } = await mountHost(createElement(InboxPage))
    const allow = () => container.buttonsByText("Allow new version")[0]
    await allow().click()
    const dialog = container.byTestId("inbox-drift-dialog")!
    expect.soft(dialog.textContent).toContain("The provider changed this tool. It is hidden from everyone until you allow the new version.")
    expect.soft(dialog.textContent).toContain("Serverdocs")
    expect.soft(dialog.textContent).toContain("Toolpages/search")
    expect.soft(dialog.textContent).toContain("Previous descriptionSearch.")
    expect.soft(dialog.textContent).toContain("New descriptionSearch by title.")
    expect(dialog.all().find(n => n.tagName === "H2")?.textContent).toBe("Allow the new version of this tool?")
    expect(container.textContent).not.toContain("The description is the same.")
    await container.byTestId("inbox-drift-confirm")!.click()
    expect(sent).toEqual([["/admin/api/drift/docs/pages%2Fsearch", { pending: "v2" }]])
    expect(container.textContent).toContain("The tool changed again, so nothing was allowed.")
    expect(container.byTestId("inbox-drift-dialog")).toBeUndefined()
    await allow().click()
    expect(container.textContent).toContain("The description is the same.")
    waiting = { pending: "v4", description: "Search.", pending_description: "Search and send." }
    await container.buttonsByText("History")[0].click() // draws the page again
    expect(container.byTestId("inbox-drift-dialog")).toBeUndefined()
    waiting = { pending: "v5", description: "Search.", pending_description: "Search." }
    await allow().click()
    await allow().click()
    expect(container.textContent).toContain("The description is the same.")
    await unmount()
  })

  it("never lists unpublished models as work, however many a provider has (#435)", () => {
    const upstream = Array.from({ length: 247 }, () => ({ status: "new" }))
    const connections = [{ id: "openai-main", name: "OpenAI Main", sync_state: { upstream } }]
    const show = (extra: Record<string, unknown>) => {
      const data: Record<string, unknown> = { ...clean, "/admin/api/connections": { connections }, ...extra }
      vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
        data: path ? data[path] : undefined,
        error: null,
        loading: false,
        refreshing: false,
        reload: vi.fn(),
      }))
      return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    }
    expect(show({})).toContain('data-testid="inbox-zero"')

    const url = "/admin/api/requests?status=pending"
    const html = show({ [url]: populated[url] })
    expect(html).toContain('data-testid="inbox-approve-req-1"')
    expect(html).not.toContain("247")
    expect(html).not.toContain("OpenAI Main")
  })

  it("lists the models that are on without a price, with what follows (#550)", () => {
    const show = (effect?: string) => {
      const routes = { ...(clean["/admin/api/channels"] as object), model_summaries: { "lab/max": { public_model: "lab/max", price: null, unpriced_effect: effect }, priced: { public_model: "priced" } } }
      const data: Record<string, unknown> = { ...clean, "/admin/api/channels": routes }
      vi.spyOn(portal, "usePortal").mockImplementation((path) => ({ data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }))
      return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    }
    const html = show("refused")
    expect(html).toContain('data-unpriced-model="lab/max"')
    expect(html).not.toContain('data-unpriced-model="priced"')
    expect(html).toContain("Members with a spending limit cannot see or call this model.")
    expect(html).toContain('href="/models/lab%2Fmax?from=%2Finbox"')
    expect(html).toContain('href="/models?show=unpriced&amp;from=%2Finbox"')
    // Links to another page have no arrow and no button frame.
    const section = html.slice(html.indexOf('data-testid="inbox-unpriced"')).split("</section>")[0]
    expect(section.match(/<a /g)).toHaveLength(2)
    expect(section).not.toMatch(/<svg|data-variant="outline"/)
    expect(show("later")).toMatch(/lab\/max<\/code><p[^>]*>Unpriced<\/p>/)
    expect(show()).toContain('data-testid="inbox-zero"')
  })

  const inbox = (summaries: Record<string, unknown>, extra: Record<string, unknown> = {}, reads = clean) => {
    const data: Record<string, unknown> = { ...reads, "/admin/api/channels": { ...(reads["/admin/api/channels"] as object), model_summaries: summaries, ...extra } }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({ data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }))
    return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
  }

  const pool = (group_id: string, name: string, state: string, used: number, extra: Record<string, unknown> = {}) => ({
    group_id, name, shared_pool_enabled: true, shared_pool_currency: "USD",
    shared_pool_daily_micros: 10_000_000, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 0,
    spent_daily_micros: used, held_daily_micros: 0, daily_state: state, ...extra,
  })

  it("shows an administrator the price of a requested model as the other pages do (#513)", () => {
    const show = (model_type: string, output: number) =>
      inbox({ "gpt-5": { public_model: "gpt-5", model_type, price: { currency: "USD", input: 0.02, output } } }, {}, populated)
    expect(show("embedding", 0)).toContain("Price per 1M tokens: $0.02 · input only")
    expect(show("embedding", 0)).not.toContain("$0.00")
    expect(show("embedding", 0.03)).toContain("Price per 1M tokens: input $0.02, output $0.03")
    expect(show("chat", 0)).toContain("Price per 1M tokens: input $0.02, output $0.00")
  })

  it("says when it could not check the exchange rates, and is not all clear then", () => {
    const unread = inbox({}, { missing_rate_unknown: true })
    expect(unread).toContain("Could not check which prices need an exchange rate.")
    expect(unread).not.toContain('data-testid="inbox-zero"')
    expect(inbox({})).toContain('data-testid="inbox-zero"')
    expect(inbox({})).not.toContain("Could not check which prices")
  })

  it("separates actionable items from watch items and deduplicates models with both unpriced and missing_rate (#623)", () => {
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? populated[path] : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    const actionableStart = html.indexOf('data-testid="inbox-actionable"')
    const watchStart = html.indexOf('data-testid="inbox-watch"')
    expect(actionableStart).toBeGreaterThan(-1)
    expect(watchStart).toBeGreaterThan(actionableStart)
    const actionableHtml = html.slice(actionableStart, watchStart)
    const watchHtml = html.slice(watchStart)
    expect(actionableHtml).toContain('data-testid="inbox-actionable-count"')
    expect(actionableHtml).toContain('data-testid="inbox-approvals"')
    expect(actionableHtml).toContain('data-testid="inbox-routes"')
    expect(actionableHtml).not.toContain('data-testid="inbox-drift"')
    expect(actionableHtml).not.toContain('data-testid="inbox-owners"')
    expect(actionableHtml).not.toContain('data-testid="inbox-budget"')
    expect(watchHtml).toContain('data-testid="inbox-drift"')
    expect(watchHtml).toContain('data-testid="inbox-owners"')
    expect(watchHtml).toContain('data-testid="inbox-budget"')
    expect(watchHtml).toContain("These items are not part of that number.")

    // A model that is both unpriced and missing a rate renders one row.
    const bothHtml = inbox({
      "lab/both": { public_model: "lab/both", price: null, unpriced_effect: "refused", missing_rate: "CNY" },
    })
    expect(bothHtml.match(/data-unpriced-model="lab\/both"/g)).toHaveLength(1)
    expect(bothHtml).not.toContain('data-testid="inbox-rates"')
    expect(bothHtml).toMatch(/There is no exchange rate for CNY\..*<a href="\/settings\?from=%2Finbox"/)
  })

  it("shows shared group limit alerts in their own uncounted section", () => {
    const pools = [
      pool("used-up", "Used Up Team", "reached", 10_000_000),
      pool("used-up-2", "Second Used Up Team", "reached", 12_000_000),
      pool("mixed", "Mixed Team", "near", 9_000_000, { shared_pool_monthly_micros: 50_000_000, spent_monthly_micros: 50_000_000, monthly_state: "reached" }),
      pool("near", "Nearly Used Team", "near", 9_000_000),
      pool("fine", "Fine Team", "ok", 2_000_000),
    ]
    const html = inbox({}, {}, { ...clean, "/admin/api/budget-pools": { pools } })
    expect(html).not.toContain('data-testid="inbox-actionable"')
    expect(html).not.toContain('data-testid="inbox-watch"')
    const sectionStart = html.indexOf('data-testid="inbox-pools"')
    expect(sectionStart).toBeGreaterThan(-1)
    const poolsHtml = html.slice(sectionStart).split("</section>")[0]
    for (const name of ["Used Up Team", "Second Used Up Team", "Mixed Team", "Nearly Used Team"]) {
      expect(poolsHtml).toContain(name)
      expect(html.match(new RegExp(">" + name + "<", "g"))).toHaveLength(1)
    }
    expect(poolsHtml).not.toContain("Fine Team")
    const countOf = (section: string) => /Shared group limit alerts<\/h2><span[^>]*>([^<]+)<\/span>/.exec(section)?.[1]
    expect(countOf(poolsHtml)).toBe("4")
    expect(poolsHtml.match(/data-testid="inbox-jump-budget"/g)).toHaveLength(4)
    expect(poolsHtml).toContain("These items are not part of that number.")
    expect(html).not.toContain('data-testid="inbox-zero"')
  })

  it("shows a near-only shared group limit alert in the same uncounted section", () => {
    const html = inbox({}, {}, { ...clean, "/admin/api/budget-pools": { pools: [pool("near", "Nearly Used Team", "near", 9_000_000)] } })
    expect(html).toContain('data-testid="inbox-pools"')
    expect(html).toContain("Nearly Used Team")
    expect(html.match(/Nearly Used Team/g)).toHaveLength(1)
    expect(html).not.toContain('data-testid="inbox-actionable"')
    expect(html).not.toContain('data-testid="inbox-watch"')
    expect(html).not.toContain('data-testid="inbox-zero"')
  })

  it("places the pools section before For your information and keeps sub-warning pools out", () => {
    const fine = inbox({}, {}, { ...clean, "/admin/api/budget-pools": { pools: [pool("fine", "Fine Team", "ok", 2_000_000)] } })
    expect(fine).toContain('data-testid="inbox-zero"')
    expect(fine).not.toContain('data-testid="inbox-pools"')
    const usedUp = inbox({}, {}, { ...clean, "/admin/api/budget-pools": { pools: [pool("used-up", "Used Up Team", "reached", 10_000_000)] } })
    expect(usedUp).not.toContain('data-testid="inbox-zero"')
    expect(usedUp).toContain('data-testid="inbox-pools"')
    expect(usedUp).toContain("Used Up Team")
    expect(usedUp).not.toContain('data-testid="inbox-actionable"')
    expect(usedUp).not.toContain('data-testid="inbox-watch"')
    const watch = inbox({}, {}, {
      ...clean,
      "/admin/api/budget-pools": { pools: [pool("near", "Nearly Used Team", "near", 9_000_000)] },
      "/admin/api/overview": {
        service_accounts_needing_owner: [],
        budget: { near_budget: [{ user: "alice", name: "Alice", currency: "USD", spent: 90, limit: 100 }] },
      },
    })
    const poolsStart = watch.indexOf('data-testid="inbox-pools"')
    const watchStart = watch.indexOf('data-testid="inbox-watch"')
    expect(poolsStart).toBeGreaterThan(-1)
    expect(watchStart).toBeGreaterThan(poolsStart)
    const watchHtml = watch.slice(watchStart)
    expect(watchHtml).toContain('data-testid="inbox-budget"')
    expect(watchHtml).not.toContain("Nearly Used Team")
    expect(watchHtml).toContain("These items are not part of that number.")
    expect(watch).not.toContain('data-testid="inbox-actionable"')
  })

  it("never shows all clear when /admin/api/pending has unknown kinds or fails (#623)", () => {
    const unknownActionable: Record<string, unknown> = {
      ...clean,
      "/admin/api/pending": { actionable: [], watch: [], unknown: ["access_request"] },
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? unknownActionable[path] : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html1 = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(html1).toContain('data-testid="inbox-pending-unknown"')
    expect(html1).not.toContain('data-testid="inbox-actionable-count"')
    expect(html1).not.toContain('data-testid="inbox-zero"')

    const unknownWatch: Record<string, unknown> = {
      ...clean,
      "/admin/api/pending": { actionable: [], watch: [], unknown: ["tool_change"] },
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? unknownWatch[path] : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html2 = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(html2).toContain('data-testid="inbox-watch-unknown"')
    expect(html2).not.toContain('data-testid="inbox-zero"')

    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path && path !== "/admin/api/pending" ? clean[path] : undefined,
      error: path === "/admin/api/pending" ? new portal.PortalError(503, "pending-err") : null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html3 = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(html3).toContain("pending-err")
    expect(html3).toContain('data-testid="inbox-pending-unknown"')
    expect(html3).not.toContain('data-testid="inbox-zero"')
  })

  it("names every missing currency once, including when the same model also needs a price", () => {
    const both = { public_model: "chat", price: null, unpriced_effect: "skipped",
      missing_rate: "EUR", missing_rates: ["EUR", "CNY", "EUR"] }
    const html = inbox({ chat: both })
    expect(html.match(/data-unpriced-model="chat"/g)).toHaveLength(1)
    expect(html).not.toContain('data-testid="inbox-rates"')
    expect(html).toContain("Requests from members with a spending limit skip providers without a price.")
    expect(html).toContain("Exchange rates are missing for EUR and CNY. A price needs an exchange rate when a spending limit uses a different currency.")
    expect(html.match(/href="\/settings\?from=%2Finbox"/g)).toHaveLength(1)
    const rates = inbox({ chat: { public_model: "chat", missing_rates: ["EUR", "CNY"] } })
    expect(rates.match(/data-rateless-model="chat"/g)).toHaveLength(1)
    expect(rates).toContain("Exchange rates are missing for EUR and CNY.")
    expect(rates).not.toContain('data-testid="inbox-unpriced"')
    const fallback = inbox({ chat: { ...both, missing_rates: [] } })
    expect(fallback).toContain("There is no exchange rate for EUR.")
    vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
    expect(inbox({ chat: both })).toContain("EUR和CNY")
  })

  it("lists the models whose price has no exchange rate, with the way to set one (#550)", () => {
    const summaries = { "lab/max": { public_model: "lab/max", missing_rate: "CNY" }, priced: { public_model: "priced" } }
    const data: Record<string, unknown> = { ...clean, "/admin/api/channels": { ...(clean["/admin/api/channels"] as object), model_summaries: summaries } }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({ data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }))
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    const section = html.slice(html.indexOf('data-testid="inbox-rates"')).split("</section>")[0]
    expect(section).toContain("lab/max")
    expect(section).not.toContain("priced<")
    expect(section).toContain("There is no exchange rate for CNY. Requests from members with a spending limit cannot use this price.")
    expect(section).toContain('href="/settings?from=%2Finbox"')
    expect(section).toMatch(/<code[^>]*>lab\/max<\/code>.*<a [^>]*data-variant="link"[^>]*>Open the model<\/a>/)
    expect(html).not.toContain('data-testid="inbox-unpriced"')
    expect(html).not.toContain('data-testid="inbox-zero"')
  })

  it("approves in one click and takes it back, asks before it declines, and keeps the note on failure", async () => {
    const reloads = new Map<string, () => void>()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (path && !reloads.has(path)) reloads.set(path, vi.fn<() => void>())
      return {
        data: path ? populated[path] : undefined,
        error: null,
        loading: false,
        refreshing: false,
        reload: (path && reloads.get(path)) || vi.fn<() => void>(),
      }
    })
    let shouldFail = false
    const calls: { url: string; method: string; body: unknown }[] = []
    vi.spyOn(portal, "portalFetch").mockImplementation(async (path, init) => {
      calls.push({
        url: path,
        method: (init?.method ?? "GET").toUpperCase(),
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      })
      if (shouldFail) {
        return new Response(JSON.stringify({ error: "boom" }), {
          status: 500,
          headers: { "Content-Type": "application/json", "X-Tollarch-Request-Id": "req-fail" },
        })
      }
      return new Response(JSON.stringify(decided(path, init)), {
        status: 200,
        headers: { "Content-Type": "application/json", "X-Tollarch-Request-Id": "req-test" },
      })
    })

    const { container, win, unmount } = await mountHost(createElement(InboxPage), "zh-CN")
    let pendingEvents = 0
    win.addEventListener("tollarch:pending-changed", () => { pendingEvents += 1 })

    expect(container.textContent).toContain("批准后仅向该成员个人开通。")
    expect(container.buttonsByText("附言")).toHaveLength(0)

    // 1. Check initial Chinese history button is count-free "已处理记录"
    expect(container.buttonsByText("已处理记录")).toHaveLength(1)
    await container.buttonsByText("已处理记录")[0].click()
    expect(container.byTestId("inbox-history")).toBeDefined()
    // Who asked for what and why, who decided, when, and the note.
    const [done, refused] = container.byTestId("inbox-history")!.all().filter(n => n.tagName === "LI").map(n => n.textContent)
    expect(done).toBe("Alice Chen 申请使用 gpt-4.1已批准理由：Done")
    expect(refused).toMatch(/^Bob Wang 申请使用 o3已拒绝理由：No budget由 Alice Chen 处理 · 2026-12-0\d \d\d:\d\d:\d\d.*备注：Use Sonnet$/)
    expect(container.buttonsByText("已处理记录（2）")).toHaveLength(1)

    // 2. One click approves. The notice names who can use what and takes it back.
    const approveRow1 = container.byTestId("inbox-approve-req-1")!
    expect(approveRow1.textContent.trim()).toBe("批准")
    expect(approveRow1.getAttribute("aria-label")).toBe("批准 Alice Chen 的 gpt-5 申请")
    await approveRow1.click()
    expect(calls).toHaveLength(1)
    expect(calls[0]).toEqual({
      url: "/admin/api/requests/req-1",
      method: "POST",
      body: { approve: true, note: "" },
    })
    expect(container.byTestId("inbox-notice")!.textContent).toContain("Alice Chen 现在可以使用 gpt-5。")
    expect(pendingEvents).toBe(1)
    const revoke = vi.spyOn(portal, "portalJSON").mockRejectedValueOnce(new portal.PortalError(500, "req-revoke")).mockResolvedValue({ revoked: true })
    await container.byTestId("inbox-take-back")!.click()
    expect(container.textContent).toContain("req-revoke")
    await container.byTestId("inbox-take-back")!.click()
    const [asked] = (populated["/admin/api/requests?status=pending"] as { requests: { user: string; capability: string }[] }).requests
    expect(revoke).toHaveBeenLastCalledWith(grantPath(asked, "req-1"), expect.objectContaining({ method: "DELETE" }))
    expect(revoke.mock.lastCall![0]).toMatch(/^\/admin\/api\/grants\/alice\/.*\?request=req-1$/)
    expect(container.byTestId("inbox-notice")!.textContent).toContain("已收回 Alice Chen 的 gpt-5 权限")
    expect(container.byTestId("inbox-take-back")).toBeUndefined()

    // 3. Declining asks first. The note that the member will read survives Cancel and a failure.
    const rejectRow2 = container.byTestId("inbox-reject-req-2")!
    expect(rejectRow2.textContent.trim()).toBe("拒绝")
    expect(rejectRow2.getAttribute("aria-label")).toBe("拒绝 Bob Wang 的 claude-opus-4-6 申请")
    await rejectRow2.click()
    expect(calls).toHaveLength(1)
    expect(container.byTestId("inbox-decline-dialog")!.textContent).toContain("拒绝 Bob Wang 的 claude-opus-4-6 申请？Bob Wang 会看到备注，也可以再次申请。")
    await container.byTestId("inbox-decline-note")!.changeValue("  请先使用 Sonnet 模型  ")
    await container.byTestId("inbox-decline-dialog")!.buttonsByText("取消")[0].click()
    expect(container.byTestId("inbox-decline-dialog")).toBeUndefined()
    await rejectRow2.click()
    expect(container.byTestId("inbox-decline-note")!.value).toBe("  请先使用 Sonnet 模型  ")
    const declineForm = () => container.byTestId("inbox-decline-dialog")!.all().find(n => n.tagName === "FORM")!
    expect(container.byTestId("inbox-decline-confirm")!.getAttribute("type")).toBe("submit")
    shouldFail = true
    await declineForm().emit("submit")
    expect(container.byTestId("inbox-decline-dialog")!.textContent).toContain("req-fail")
    expect(container.byTestId("inbox-decline-note")!.value).toBe("  请先使用 Sonnet 模型  ")

    shouldFail = false
    await declineForm().emit("submit")
    expect(calls).toHaveLength(3)
    expect(calls[2]).toEqual({
      url: "/admin/api/requests/req-2",
      method: "POST",
      body: { approve: false, note: "请先使用 Sonnet 模型" },
    })
    expect(container.byTestId("inbox-decline-dialog")).toBeUndefined()
    expect(container.textContent).toContain("已拒绝 Bob Wang 的 claude-opus-4-6 申请。")
    expect(container.byTestId("inbox-take-back")).toBeUndefined()
    expect(pendingEvents).toBe(2)
    await rejectRow2.click()
    expect(container.byTestId("inbox-decline-note")!.value).toBe("")

    await unmount()
  })

  it("says that a change may have been made when no clear answer came, and reads the lists again", async () => {
    const reload = vi.fn()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({ data: path ? populated[path] : undefined, error: null, loading: false, refreshing: false, reload }))
    const answers: ((path: string, init?: RequestInit) => Response)[] = []
    vi.spyOn(portal, "portalFetch").mockImplementation(async (path, init) => answers.shift()!(path, init))
    const lost = () => { throw new TypeError("network") }
    const proxy = () => new Response("", { status: 502, headers: { "X-Tollarch-Request-Id": "req-proxy" } })
    const { container, unmount } = await mountHost(createElement(InboxPage), "en")
    const unclear = "No clear answer came back, so the change may have been made."
    const text = () => container.textContent

    // The last one says that it worked and names no decision.
    const empty = () => new Response("{}", { status: 200 })
    const other = () => new Response(JSON.stringify({ id: "req-1", status: "rejected" }), { status: 200 })
    for (const answer of [lost, proxy, other, empty]) {
      answers.push(answer)
      reload.mockClear()
      await container.byTestId("inbox-approve-req-1")!.click()
      expect(text()).toContain(unclear)
      expect(text()).not.toContain("did not go through")
      expect(container.byTestId("inbox-notice")).toBeUndefined()
      expect(reload).toHaveBeenCalled()
    }
    // The gateway itself refused: that is certain.
    answers.push(() => new Response("{}", { status: 500 }))
    await container.byTestId("inbox-approve-req-1")!.click()
    expect(text()).toContain("did not go through")

    await container.byTestId("inbox-reject-req-2")!.click()
    for (const answer of [lost, empty]) {
      answers.push(answer)
      await container.byTestId("inbox-decline-dialog")!.all().find(n => n.tagName === "FORM")!.emit("submit")
      expect(container.byTestId("inbox-decline-dialog")!.textContent).toContain(unclear)
    }
    await container.byTestId("inbox-decline-dialog")!.buttonsByText("Cancel")[0].click()

    answers.push((path, init) => new Response(JSON.stringify(decided(path, init)), { status: 200 }))
    await container.byTestId("inbox-approve-req-1")!.click()
    const takeBack = "No clear answer came back, so the take-back may have happened. Open Alice Chen's page in Members: under “Group and permissions”, “Individual permissions” shows whether gpt-5 is still there. “Change history” shows whether “Revoked access” was recorded."
    const revoke = vi.spyOn(portal, "portalJSON").mockRejectedValueOnce(new portal.PortalError(200, "")).mockRejectedValueOnce(new portal.PortalError(404, ""))
    await container.byTestId("inbox-take-back")!.click()
    expect(text()).toContain(takeBack)
    expect(text()).not.toContain(unclear)
    // The approval gave nothing that is still there: no failure, and nothing more to take back.
    await container.byTestId("inbox-take-back")!.click()
    expect(revoke).toHaveBeenCalledTimes(2)
    expect(container.byTestId("inbox-notice")!.textContent).toContain("Nothing was taken back.")
    expect(container.byTestId("inbox-take-back")).toBeUndefined()
    expect(text()).not.toContain(unclear)
    expect(text()).not.toContain(takeBack)
    await unmount()
  })

  it("names where to check in Chinese after an unclear take-back", async () => {
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({ data: path ? populated[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }))
    vi.spyOn(portal, "portalFetch").mockResolvedValueOnce(new Response(JSON.stringify(decided("/admin/api/requests/req-1", { body: JSON.stringify({ approve: true }) })), { status: 200 }))
    vi.spyOn(portal, "portalJSON").mockRejectedValueOnce(new portal.PortalError(504, ""))
    const { container, unmount } = await mountHost(createElement(InboxPage), "zh-CN")
    await container.byTestId("inbox-approve-req-1")!.click()
    await container.byTestId("inbox-take-back")!.click()
    expect(container.textContent).toContain("没有收到明确的答复，这次收回可能已经生效。请打开「成员与预算」中 Alice Chen 的页面：「分组和权限」下的「单独授权」会显示是否还有 gpt-5；「操作审计」会显示是否记录了「撤销使用权限」。")
    expect(container.textContent).not.toContain("列表已重新读取")
    await unmount()
  })

  it.each([false, true])("allows redelegation despite a queue outage, with disabled=%s", async disabled => {
    const account = { id: "job", name: "Report", owner: "bob", needs_owner: !disabled, needs_delegation: true, groups: ["eng"], keys: [], revision: 3, disabled }
    const bob = { user: "bob", name: "Bob", source: "oidc", groups: ["eng"], calls: 0, spent: {}, pending_cost_rows: 0 }
    const data = { service_accounts: [account], requests: null }
    vi.spyOn(portal, "usePortal").mockReturnValue({ data, loading: false, error: null, refreshing: false, reload: vi.fn() })
    const post = vi.spyOn(portal, "portalJSON").mockResolvedValue({ ...account, revision: 4, needs_owner: false })
    const { container, unmount } = await mountHost(createElement(Services, { selfUser: "alice", people: [bob] }))
    await container.byTestId("sa-manage-job")!.click()
    expect(container.byTestId("sa-toggle-state-job")).toBeDefined()
    expect(container.textContent).toContain("Could not load service account requests")
    await container.byTestId("sa-owner-job")!.click()
    const choice = container.all().find(n => n.getAttribute("data-picker-option") === "bob")!
    await choice.click()
    expect(post).not.toHaveBeenCalled()
    await container.byTestId("sa-transfer-job")!.click()
    expect(post).toHaveBeenCalledExactlyOnceWith("/admin/api/service-accounts/job/transfer",
      expect.objectContaining({ method: "POST", body: { owner: "bob", revision: 3 } }))
    await unmount()
  })

  it("links to service requests and requires an explicit decision on someone else's application", async () => {
    const row = { id: "r&a", name: "Sales reports", status: "pending" as const, revision: 1, requester: "bob" }
    const requests = [row, { ...row, id: "own", requester: "alice" }]
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path === "/admin/api/service-accounts" ? { service_accounts: [], requests } : path ? populated[path] : undefined,
      loading: false, refreshing: false, error: null, reload: vi.fn(),
    }))
    const inbox = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(InboxPage) }))
    expect(inbox).toContain('data-testid="inbox-sa-approvals"')
    expect(inbox).toContain("Service account requests (2)")
    const reload = vi.fn()
    const post = vi.spyOn(portal, "portalJSON").mockResolvedValue({ id: row.id, status: "approved", revision: 2, account_id: "a" })
    const { container, unmount } = await mountHost(createElement(ServiceApprovals, { requests, options: [], self: "alice", reload }))
    expect(container.byTestId("sa-review-request-own")).toBeUndefined()
    expect(container.byTestId("sa-approve-request-r&a")).toBeUndefined()
    await container.byTestId("sa-review-request-r&a")!.click()
    expect(post).not.toHaveBeenCalled()
    expect(container.textContent).toContain("Without a group it cannot call any model.")
    await container.byTestId("sa-approve-request-r&a")!.click()
    expect(post).toHaveBeenCalledExactlyOnceWith("/admin/api/service-account-requests/r%26a/approve",
      expect.objectContaining({ method: "POST", body: { revision: 1, groups: [] } }))
    expect(reload).toHaveBeenCalledOnce()
    await unmount()
  })

  it("searches active members and transfers management without sending names or grants", async () => {
    const reloads = new Map<string, () => void>()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (path && !reloads.has(path)) reloads.set(path, vi.fn<() => void>())
      return {
        data: path ? populated[path] : undefined,
        error: null,
        loading: false,
        refreshing: false,
        reload: (path && reloads.get(path)) || vi.fn<() => void>(),
      }
    })
    const calls: { url: string; method: string; body: unknown }[] = []
    vi.spyOn(portal, "portalFetch").mockImplementation(async (path, init) => {
      calls.push({
        url: path,
        method: (init?.method ?? "GET").toUpperCase(),
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      })
      return new Response(JSON.stringify({ id: "sa-ci", revision: 4, owner: "alice" }), {
        status: 200,
        headers: { "Content-Type": "application/json", "X-Tollarch-Request-Id": "req-sa" },
      })
    })

    const { container, unmount } = await mountHost(createElement(InboxPage), "zh-CN")
    const trigger = container.byTestId("inbox-sa-owner-sa-ci")!
    await trigger.click()
    const searchInput = container.byTestId("inbox-sa-owner-sa-ci-search")!
    await searchInput.changeValue("eric")
    expect(container.all().some((n) => n.getAttribute("data-picker-option") === "dana@acme.dev")).toBe(false)
    await searchInput.changeValue("alice")
    const option = container.all().find((n) => n.getAttribute("data-picker-option") === "alice")!
    await option.click()
    const assignBtn = container.byTestId("inbox-sa-assign-sa-ci")!
    expect(assignBtn.textContent).toBe("指派")
    await assignBtn.click()

    expect(calls).toEqual([
      {
        url: "/admin/api/service-accounts/sa-ci/transfer",
        method: "POST",
        body: { revision: 3, owner: "alice" },
      },
    ])
    expect(reloads.get("/admin/api/service-accounts")).toHaveBeenCalled()
    expect(reloads.get("/admin/api/overview")).toHaveBeenCalled()

    await unmount()
  })

  it("keeps UI-managed group model checkboxes editable even when all_members is true and explains config-locked models (#309)", async () => {
    const summaryBase = {
      status: "ready",
      providers: ["openai"],
      mixed_upstreams: false,
      ready_route_count: 1,
      route_count: 1,
      price: null,
      capabilities_known: false,
      requests_30d: 0,
      success_rate_30d: null,
      failovers_30d: 0,
      cost_30d: {},
      pending_cost_rows_30d: 0,
    }
    const dirPayload = {
      channels: [],
      channel_status: {},
      route_stats: {},
      model_clients: {},
      protocols: [{ id: "openai-chat", name: "OpenAI Chat" }],
      groups: [
        { name: "admins", admin: true, member_count: 2 },
        { name: "product_team", admin: false, member_count: 2 },
      ],
      stats_30d: { available: false, requests: null, success_rate: null, failovers: null, cost: {}, pending_cost_rows: null },
      model_summaries: {
        "ui-open-model": {
          ...summaryBase,
          public_model: "ui-open-model",
          member_groups: ["product_team"],
          inherited_groups: ["admins"],
          all_members: true,
        },
        "yaml-locked-model": {
          ...summaryBase,
          public_model: "yaml-locked-model",
          member_groups: ["product_team"],
          inherited_groups: ["admins", "product_team"],
          all_members: true,
        },
      },
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (path === "/admin/api/channels?model_metrics=1") {
        return { data: dirPayload, error: null, loading: false, refreshing: false, reload: vi.fn() }
      }
      if (path === "/portal/api/me") {
        return { data: { principal: { user: "eric@acme.dev", admin: true } }, error: null, loading: false, refreshing: false, reload: vi.fn() }
      }
      if (path === "/auth/info") {
        return { data: { password: true }, error: null, loading: false, refreshing: false, reload: vi.fn() }
      }
      return { data: path ? populated[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }
    })

    const { container, unmount } = await mountHost(createElement(PeoplePage, { hash: "#people?groups" }), "zh-CN")
    await container.byTestId("group-models-product_team")!.click()

    const sheet = container.byTestId("mock-sheet-open")!
    expect(sheet.textContent).toContain("联网搜索")
    expect(sheet.all().some((n) => n.getAttribute("aria-label") === "联网搜索" && n.disabled)).toBe(true)
    const hintMatches = sheet.textContent.match(/保存后生效。/g) ?? []
    expect(hintMatches).toHaveLength(1)

    const checkboxes = sheet.all().filter((n) => n.tagName === "INPUT" && n.type === "checkbox" && n.getAttribute("data-family") === null && n.getAttribute("aria-label") !== "联网搜索")
    expect(checkboxes).toHaveLength(2)
    expect(checkboxes[0].disabled).toBe(false)
    expect(checkboxes[1].disabled).toBe(true)
    expect(sheet.textContent).toContain("配置文件已授权")
    expect(sheet.all().some((n) => n.tagName === "A" && n.getAttribute("href")?.includes("yaml-locked-model"))).toBe(true)

    await unmount()
  })

  it("exposes group access picker on AddRoute defaulting to Admins only (#309)", async () => {
    const dirPayload: Directory = {
      channels: [],
      channel_status: {},
      route_stats: {},
      model_clients: {},
      protocols: [{ id: "openai-chat", name: "OpenAI Chat" }],
      groups: [
        { name: "admins", admin: true, member_count: 1 },
        { name: "engineering", admin: false, member_count: 3 },
      ],
      stats_30d: { available: false, requests: null, success_rate: null, failovers: null, cost: {}, pending_cost_rows: null },
      model_summaries: {},
    }
    const accounts: Account[] = [{
      id: "acc-1",
      name: "Demo Provider",
      base_url: "https://api.example.test/v1",
      revision: 1,
      default_groups: ["engineering"],
      deployments: [],
    }]
    const changes: Changes = { busy: false, feedback: null, save: vi.fn() }

    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(AddRoute, { d: dirPayload, accounts, initial: "acc-1", changes }),
    }))
    expect(html).toContain('data-testid="model-add-groups-picker"')
    expect(html).toContain("Admins only")
  })

  function delayedResponse() {
    let resolve!: (value: unknown) => void
    const promise = new Promise<unknown>(done => { resolve = done })
    return { promise, resolve }
  }

  it("focuses the limit panel and then its first field when the policy arrives", async () => {
    const data = { revision: 3, limits: [], groups: [], shared: [], missing_exchange_rates: [],
      periods: ["monthly", "weekly", "daily"].map(period => ({ period, source: "none", in_effect: [] })) }
    let loaded = false
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: loaded && path ? data : undefined, error: null, loading: !loaded, refreshing: false, reload: vi.fn(),
    }))
    function LoadingLimit() {
      const [, refresh] = useState(false)
      return createElement("div", null,
        createElement("button", { onClick: () => { loaded = true; refresh(true) } }, "Load"),
        createElement(ChangeLimit, { user: "alice", name: "Alice", groupName: g => g, close: vi.fn() }))
    }
    const { container, unmount } = await mountHost(createElement(LoadingLimit))
    const panel = container.byTestId("mock-sheet-open")!
    panel.setAttribute("role", "dialog")
    const event = new Event("open", { cancelable: true })
    Object.defineProperty(event, "target", { value: panel })
    openSheet?.(event)
    expect.soft(document.activeElement === (panel as unknown as HTMLElement)).toBe(true)
    panel.focus()
    await container.buttonsByText("Load")[0].click()
    expect(document.activeElement?.tagName).toBe("INPUT")
    expect(document.activeElement).toBe(panel.all().find(n => n.tagName === "INPUT" && !n.disabled))
    await unmount()
  })

  it("keeps incomplete costs visible in the spending limit panel", async () => {
    const month = { spent: 2000000, held: 0, currency: "USD", unpriced_requests: 1 }
    const data = { revision: 3, limits: [], groups: [], shared: [], missing_exchange_rates: [],
      periods: ["monthly", "weekly", "daily"].map(period => ({ period, source: "none", in_effect: period === "monthly" ? [month] : [] })) }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? data : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    const { container, unmount } = await mountHost(createElement(ChangeLimit, { user: "alice", name: "Alice", groupName: g => g, saved: vi.fn(), close: vi.fn() }))
    expect.soft(container.all().find(n => n.tagName === "H2")?.getAttribute("class")).toBeNull()
    expect(container.textContent).toContain("$2.00 used this month, incomplete")
    await unmount()
  })

  it("puts Save first and ignores a limit save after unmount", async () => {
    const data = {
      revision: 3, limits: [{ period: "monthly", currency: "USD", amount: 100000000 }],
      periods: ["monthly", "weekly", "daily"].map(period => ({ period, source: "none", in_effect: [] })),
      groups: [], shared: [], missing_exchange_rates: [],
    }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? data : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    vi.spyOn(portal, "useDebounced").mockImplementation(v => v)
    const pending = delayedResponse()
    const post = vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const close = vi.fn(), saved = vi.fn()
    const { container, unmount } = await mountHost(createElement(ChangeLimit, { user: "alice", name: "Alice", groupName: g => g, saved, close }))
    const cancel = container.buttonsByText("Cancel")[0]
    expect.soft(cancel.parentNode!.children[0].getAttribute("data-variant")).toBe("default")
    await container.all().find(n => n.tagName === "INPUT" && n.value === "100")!.changeValue("10")
    await container.all().find(n => n.tagName === "FORM")!.emit("submit")
    expect(post).toHaveBeenCalledOnce()
    await container.all().find(n => n.getAttribute("aria-label") === "Close details")!.click()
    expect.soft(container.textContent).toContain("The change is being saved")
    await unmount()
    await act(async () => pending.resolve({ revision: 4 }))
    expect.soft(saved).not.toHaveBeenCalled()
    expect(close).not.toHaveBeenCalled()
  })

  it("focuses the failure when revoking a personal key", async () => {
    const { unmount } = await mountHost(createElement(RevokeConfirm, {
      target: { id: "job", name: "Report", prefix: "demo" }, pending: false,
      error: new portal.PortalError(409, "changed"), onCancel: vi.fn(), onConfirm: vi.fn(),
    }))
    expect(document.activeElement?.getAttribute("role")).toBe("alert")
    await unmount()
  })

  it("clears the limit question on success while the panel closes", async () => {
    const data = { revision: 1, limits: [{ period: "monthly", currency: "USD", amount: 100000000 }],
      periods: ["monthly", "weekly", "daily"].map(period => ({ period, source: "none", in_effect: [] })),
      groups: [], shared: [], missing_exchange_rates: [] }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? data : undefined, error: null, loading: false, reload: vi.fn(),
    }))
    vi.spyOn(portal, "useDebounced").mockImplementation(v => v)
    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    function Page() {
      const [open, setOpen] = useState(true)
      return createElement(ChangeLimit, { user: open ? "alice" : undefined, name: "Alice", groupName: g => g, close: () => setOpen(false) })
    }
    const { container, unmount } = await mountHost(createElement(Page))
    await container.all().find(n => n.tagName === "INPUT" && n.value === "100")!.changeValue("10")
    await container.all().find(n => n.tagName === "FORM")!.emit("submit")
    await container.all().find(n => n.getAttribute("aria-label") === "Close details")!.click()
    expect(container.textContent).toContain("Leave while saving?")
    await act(async () => pending.resolve({ revision: 2 }))
    expect(!!container.byTestId("limit-discard-dialog")).toBe(false)
    await unmount()
  })

  it("starts fresh on Forward even when the previous limit sheet is still closing", async () => {
    retainClosingSheet = true
    const data = { revision: 1, limits: [{ period: "monthly", currency: "USD", amount: 100000000 }],
      periods: ["monthly", "weekly", "daily"].map(period => ({ period, source: "none", in_effect: [] })),
      groups: [], shared: [], missing_exchange_rates: [] }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? data : undefined, error: null, loading: false, reload: vi.fn(),
    }))
    function Page() {
      const [open, setOpen] = useState(true)
      return createElement("div", null, createElement("button", { onClick: () => setOpen(!open) }, "Navigate"),
        createElement(ChangeLimit, { user: open ? "alice" : undefined, name: "Alice", groupName: g => g, close: () => setOpen(false) }))
    }
    const { container, unmount } = await mountHost(createElement(Page))
    const amount = () => container.all().find(n => n.tagName === "INPUT" && ["100", "77"].includes(n.value))!
    await amount().changeValue("77")
    expect(amount().value).toBe("77")
    await container.buttonsByText("Navigate")[0].click()
    await container.buttonsByText("Navigate")[0].click()
    expect(amount().value).toBe("100")
    await unmount()
  })

  it("asks again when the previous guard ended before Back arrived", async () => {
    const ask = vi.fn<(go: () => void) => void>()
    function Guard() {
      const [active, set] = useState(true)
      usePageLeave("people", active ? ask : undefined, "dialog")
      return createElement("button", { onClick: () => set(!active) }, "Toggle")
    }
    const { container, win, unmount } = await mountHost(createElement(Guard), "en", "https://portal.invalid/people")
    win.history.replaceState(null, "", "/inbox")
    win.dispatchEvent(new Event("tollarch:before-popstate", { cancelable: true }))
    vi.spyOn(win.history, "back").mockImplementationOnce(() => {})
    ask.mock.calls[0][0]()
    await container.buttonsByText("Toggle")[0].click()
    win.history.back()
    win.history.pushState(null, "", "/people")
    await container.buttonsByText("Toggle")[0].click()
    win.history.back()
    expect(ask).toHaveBeenCalledTimes(2)
    await unmount()
  })

  async function task(panel: string, directory: unknown = { service_accounts: [] }, reload = vi.fn(), overrides: Record<string, unknown> = {}) {
    const answers: Record<string, unknown> = {
      ...populated, "/auth/info": { password: true }, "/admin/api/budget-pools": { pools: [] },
      "/portal/api/me": { principal: { user: "alice", admin: true } },
      "/admin/api/service-accounts": directory,
      "/admin/api/limits/groups/product_team": { revision: 1, paused: true, limits: [] },
      ...overrides,
    }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? answers[path] : undefined, error: null, loading: false, refreshing: false, reload,
    }))
    vi.stubGlobal("HTMLFormElement", class {})
    return mountHost(createElement(PeoplePage), "en", "https://portal.invalid/people?" + panel)
  }

  const job = { id: "job", name: "Report", owner: "alice", revision: 2, groups: [], keys: [] }
  async function choose(container: HostNode, user: string) {
    await container.byTestId("sa-owner-job")!.click()
    await container.all().find(n => n.getAttribute("data-picker-option") === user)!.click()
  }

  it.each(["new-service", "create-group", "manage"])("opens %s on the first field or the panel itself", async panel => {
    const { container, unmount } = await task(panel === "manage" ? "services=job" : "panel=" + panel, { service_accounts: [job] })
    const sheet = container.byTestId("mock-sheet-open")!
    const field = sheet.all().find(n => n.tagName === "INPUT")
    Object.assign(sheet, { querySelector: () => field })
    const event = new Event("open", { cancelable: true })
    Object.defineProperty(event, "target", { value: sheet })
    openSheet?.(event)
    expect(event.defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(panel === "manage" ? sheet : field)
    await unmount()
  })

  it.each(["new-service", "create-group"])("restores the tab for %s without a panel history entry", async panel => {
    const { container, win, unmount } = await task("panel=" + panel)
    win.history.replaceState(null, "", win.location.href)
    await container.byTestId("mock-sheet-open")!.buttonsByText("Cancel")[0].click()
    expect(win.location.search).toBe(panel === "create-group" ? "?groups=" : "?services=")
    await unmount()
  })

  it.each(["new-service", "create-group"])("disables creation until %s has a name", async panel => {
    const { container, unmount } = await task("panel=" + panel)
    const submit = container.byTestId(panel === "new-service" ? "service-account-create-submit" : "create-group-submit")!
    const input = container.byTestId("mock-sheet-open")!.all().find(n => n.tagName === "INPUT")!
    expect.soft(submit.disabled).toBe(true)
    await input.changeValue("  ")
    expect.soft(submit.disabled).toBe(true)
    await input.changeValue("Report")
    expect(submit.disabled).toBe(false)
    await unmount()
  })

  it("asks before removing a group and writes only after confirmation", async () => {
    const post = vi.spyOn(portal, "portalJSON").mockResolvedValue({})
    const { container, unmount } = await mountHost(createElement(MemberGroups, {
      person: { user: "bob", name: "Bob", groups: ["eng"], calls: 1, spent: {}, pending_cost_rows: 0, source: "local_account" },
      groups: [{ name: "eng", members: ["bob"], admin: false, allow: [] }], onChanged: vi.fn(),
    }))
    const remove = container.all().find(n => n.getAttribute("data-group-remove") === "eng")!
    await remove.click()
    expect(post).not.toHaveBeenCalled()
    const cancel = container.buttonsByText("Cancel")[0]
    cancel.focus()
    await cancel.click()
    expect(post).not.toHaveBeenCalled()
    expect.soft(document.activeElement?.getAttribute("data-group-remove")).toBe("eng")
    await remove.click()
    const confirm = container.byTestId("confirm-remove-group")!
    confirm.focus()
    await confirm.click()
    expect(post).toHaveBeenCalledOnce()
    expect(document.activeElement?.getAttribute("data-group-picker-trigger")).toBe("")
    await unmount()
  })

  it.each(["new-service", "create-group"])("retires the unanswered question when %s succeeds", async panel => {
    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, unmount } = await task("panel=" + panel)
    const sheet = container.byTestId("mock-sheet-open")!
    await sheet.all().find(n => n.tagName === "INPUT")!.changeValue("Report")
    await sheet.all().find(n => n.tagName === "FORM")!.emit("submit")
    await sheet.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect(container.byTestId("sa-create-discard-dialog")?.textContent).toContain("Leave while saving?")
    await act(async () => pending.resolve(job))
    expect.soft(!!container.byTestId("sa-create-discard-dialog")).toBe(false)
    await container.byTestId(panel === "new-service" ? "service-account-new-toggle" : "group-new-button")!.click()
    expect(!!container.byTestId("sa-create-discard-dialog")).toBe(false)
    await unmount()
  })

  it.each(["new-service", "create-group"])("loads the lists again when %s is saved after the reader left", async panel => {
    const pending = delayedResponse(), reload = vi.fn()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, unmount } = await task("panel=" + panel, undefined, reload)
    const sheet = container.byTestId("mock-sheet-open")!
    await sheet.all().find(n => n.tagName === "INPUT")!.changeValue("Report")
    await sheet.all().find(n => n.tagName === "FORM")!.emit("submit")
    await sheet.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    await container.byTestId("sa-create-discard-confirm")!.click()
    expect(container.byTestId("mock-sheet-open")).toBeUndefined()
    reload.mockClear()
    await act(async () => pending.resolve(job))
    expect(reload).toHaveBeenCalled()
    await unmount()
  })

  it("dismisses only the saved settings question even with another draft", async () => {
    function Settings() {
      const [dirty, change] = useState(true)
      const question = useLeaveQuestion(dirty ? ["Currency", "Proxies"] : ["Currency"])
      return createElement("div", null, createElement(LeaveQuestion, question),
        createElement("button", { onClick: () => question.ask(vi.fn(), ["Proxies"]) }, "Leave panel"),
        createElement("button", { onClick: () => change(false) }, "Saved"))
    }
    const { container, unmount } = await mountHost(createElement(Settings))
    await container.buttonsByText("Leave panel")[0].click()
    expect(container.textContent).toContain("Proxies")
    await container.buttonsByText("Saved")[0].click()
    expect(container.textContent).not.toContain("Proxies")
    await unmount()
  })

  it("keeps the Services tab after closing a direct account link", async () => {
    const { container, win, unmount } = await task("services=job", { service_accounts: [job] })
    await container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect(new URLSearchParams(win.location.search).get("services")).toBe("")
    expect(container.byTestId("service-account-new-toggle")).toBeDefined()
    await unmount()
  })

  it("keeps the Services tab without a panel history entry", async () => {
    const { container, win, unmount } = await task("services=job", { service_accounts: [job] })
    win.history.replaceState(null, "", win.location.href)
    await container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect(win.location.search).toBe("?services=")
    await unmount()
  })

  it("opens one panel for an address that names an account and the form for a new one", async () => {
    const { container, unmount } = await task("services=job&panel=new-service", { service_accounts: [job] })
    const open = container.all().filter(n => n.getAttribute("data-testid") === "mock-sheet-open")
    expect(open).toHaveLength(1)
    expect(open[0].byTestId("service-account-create-submit")).toBeDefined()
    await unmount()
  })

  it.each(["server", "clipboard"])("refreshes an issue abandoned while waiting for the %s", async stage => {
    const pending = delayedResponse(), reload = vi.fn(), writeText = vi.fn()
    const issued = { key: "example", meta: { name: "job" } }
    const post = vi.spyOn(portal, "portalJSON")
    if (stage === "server") post.mockReturnValue(pending.promise)
    else {
      post.mockResolvedValue(issued)
      writeText.mockReturnValue(pending.promise)
    }
    const { container, win, unmount } = await task("services=job", { service_accounts: [job] }, reload)
    vi.stubGlobal("navigator", { languages: ["en"], clipboard: { writeText } })
    win.confirm = () => true
    await container.byTestId("sa-issue-toggle-job")!.click()
    await container.byTestId("sa-issue-form-job")!.emit("submit")
    await act(async () => {
      win.dispatchEvent(new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go: vi.fn() } }))
    })
    expect(!!container.byTestId("sa-issue-dialog")).toBe(false)
    reload.mockClear()
    await act(async () => pending.resolve(stage === "server" ? issued : undefined))
    expect(writeText).toHaveBeenCalledTimes(stage === "server" ? 0 : 1)
    expect(container.textContent).not.toContain("example")
    expect(reload).toHaveBeenCalledOnce()
    await unmount()
  })

  it("focuses a failed group save in Manage", async () => {
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new portal.PortalError(409, "changed"))
    const { container, unmount } = await task("services=job", { service_accounts: [job] })
    await container.byTestId("sa-edit-groups-job")!.click()
    await container.byTestId("sa-groups-picker-job")!.all().find(n => n.getAttribute("data-group-picker-trigger") != null)!.click()
    await container.all().find(n => n.getAttribute("data-group-option") === "product_team")!.click()
    await container.byTestId("sa-save-groups-job")!.click()
    expect(document.activeElement?.getAttribute("role")).toBe("alert")
    await unmount()
  })

  it("dismisses the group limit question when the last draft saves", async () => {
    const pending = delayedResponse()
    const write = vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, unmount } = await task("groups&budget=product_team&mode=limits")
    const form = container.byTestId("group-limits-editor")!
    Object.assign(form, { querySelector: () => form.all().find(n => n.tagName === "INPUT") })
    await form.all().find(n => n.tagName === "INPUT")!.changeValue("10")
    await form.emit("submit")
    expect(write).toHaveBeenCalledOnce()
    await container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close details")!.click()
    expect(container.byTestId("limit-discard-dialog")).toBeDefined()
    await act(async () => pending.resolve({ revision: 2, paused: true, limits: [] }))
    expect(!!container.byTestId("limit-discard-dialog")).toBe(false)
    await unmount()
  })

  it("asks before Back with unsaved group limits and keeps or discards the edit", async () => {
    const ui = await task("groups&budget=product_team&mode=limits")
    const form = ui.container.byTestId("group-limits-editor")!
    const input = form.all().find(n => n.tagName === "INPUT")!
    Object.assign(form, { querySelector: () => input })
    await input.changeValue("10")
    const here = ui.win.location.href
    ui.win.history.replaceState(null, "", "/inbox")
    ui.win.history.pushState(null, "", here)
    await act(async () => ui.win.history.back())
    expect(ui.container.byTestId("limit-discard-dialog")).toBeDefined()
    expect(ui.win.location.href).toBe(here)
    expect(input.value).toBe("10")
    await ui.container.buttonsByText("Keep editing")[0].click()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect(input.value).toBe("10")
    await act(async () => ui.win.history.back())
    expect(ui.container.byTestId("limit-discard-dialog")).toBeDefined()
    await ui.container.byTestId("limit-discard-confirm")!.click()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect(ui.win.location.pathname).toBe("/inbox")
    await ui.unmount()
  })

  it("asks before Back to another address on the People page while group limits are unsaved", async () => {
    const ui = await task("groups&budget=product_team&mode=limits")
    const form = ui.container.byTestId("group-limits-editor")!
    const input = form.all().find(n => n.tagName === "INPUT")!
    Object.assign(form, { querySelector: () => input })
    await input.changeValue("10")
    const here = ui.win.location.href
    ui.win.history.replaceState(null, "", "/people?groups")
    ui.win.history.pushState(null, "", here)
    await act(async () => ui.win.history.back())
    expect(ui.container.byTestId("limit-discard-dialog")).toBeDefined()
    expect(ui.win.location.href).toBe(here)
    await ui.container.byTestId("limit-discard-confirm")!.click()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect(ui.win.location.pathname + ui.win.location.search).toBe("/people?groups")
    await ui.unmount()
  })

  it("asks before page navigation with unsaved group limits and not when clean or after saving", async () => {
    const ui = await task("groups&budget=product_team&mode=limits")
    const close = () => ui.container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close details")!.click()
    await close()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect(ui.container.byTestId("mock-sheet-open")).toBeUndefined()
    await ui.container.byTestId("group-budget-product_team")!.click()
    const form = ui.container.byTestId("group-limits-editor")!
    const input = form.all().find(n => n.tagName === "INPUT")!
    Object.assign(form, { querySelector: () => input })
    await input.changeValue("10")
    const go = vi.fn()
    const leave = async () => {
      const event = new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go } })
      await act(async () => { ui.win.dispatchEvent(event) })
      return event
    }
    expect((await leave()).defaultPrevented).toBe(true)
    expect(ui.container.byTestId("limit-discard-dialog")).toBeDefined()
    expect(go).not.toHaveBeenCalled()
    await ui.container.buttonsByText("Keep editing")[0].click()
    expect(go).not.toHaveBeenCalled()
    expect(input.value).toBe("10")
    await leave()
    await ui.container.byTestId("limit-discard-confirm")!.click()
    expect(go).toHaveBeenCalledOnce()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect((await leave()).defaultPrevented).toBe(false)
    await ui.unmount()

    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const saved = await task("groups&budget=product_team&mode=limits")
    const savedForm = saved.container.byTestId("group-limits-editor")!
    const savedInput = savedForm.all().find(n => n.tagName === "INPUT")!
    Object.assign(savedForm, { querySelector: () => savedInput })
    await savedInput.changeValue("10")
    await savedForm.emit("submit")
    await act(async () => pending.resolve({ revision: 2, paused: true, limits: [] }))
    const clean = new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go } })
    await act(async () => { saved.win.dispatchEvent(clean) })
    expect(clean.defaultPrevented).toBe(false)
    expect(saved.container.byTestId("limit-discard-dialog")).toBeUndefined()
    await saved.unmount()
  })

  it("tracks shared-pool and each-member drafts while switching modes and before Back", async () => {
    const pool = {
      group_id: "product_team", name: "Product team", shared_pool_enabled: true, shared_pool_currency: "USD",
      shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 100_000_000, revision: 1,
    }
    const ui = await task("groups&budget=product_team&mode=pool", { service_accounts: [] }, vi.fn(), { "/admin/api/budget-pools": { pools: [pool] } })
    await ui.container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close details")!.click()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect(ui.container.byTestId("mock-sheet-open")).toBeUndefined()
    await ui.container.byTestId("group-budget-product_team")!.click()
    await ui.container.byTestId("budget-mode-pool")!.click()
    const poolInput = ui.container.byTestId("shared-pool-editor")!.all().find(n => n.tagName === "INPUT" && ((n as unknown as { name?: string }).name === "pool-monthly" || n.getAttribute("name") === "pool-monthly"))!
    expect(poolInput.value).toBe("100")
    await poolInput.changeValue("200")
    const leave = async () => {
      const event = new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go: vi.fn() } })
      await act(async () => { ui.win.dispatchEvent(event) })
      return event
    }
    expect((await leave()).defaultPrevented).toBe(true)
    expect(ui.container.byTestId("limit-discard-dialog")).toBeDefined()
    await ui.container.buttonsByText("Keep editing")[0].click()
    await ui.container.byTestId("budget-mode-limits")!.click()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    const limitsInput = ui.container.byTestId("group-limits-editor")!.all().find(n => n.tagName === "INPUT")!
    await limitsInput.changeValue("10")
    await ui.container.byTestId("budget-mode-pool")!.click()
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    expect(poolInput.value).toBe("200")
    expect((await leave()).defaultPrevented).toBe(true)
    expect(ui.container.byTestId("limit-discard-dialog")).toBeDefined()
    await ui.container.buttonsByText("Keep editing")[0].click()
    await poolInput.changeValue("100")
    expect((await leave()).defaultPrevented).toBe(true)
    await ui.container.buttonsByText("Keep editing")[0].click()
    await ui.container.byTestId("budget-mode-limits")!.click()
    expect(limitsInput.value).toBe("10")
    await limitsInput.changeValue("")
    expect((await leave()).defaultPrevented).toBe(false)
    expect(ui.container.byTestId("limit-discard-dialog")).toBeUndefined()
    await ui.unmount()
  })

  it("keeps Disable available and forgets a handover back to the owner", async () => {
    const { container, win, unmount } = await task("services=job", { service_accounts: [job] })
    const ask = win.confirm = vi.fn(() => false)
    await choose(container, "bob")
    expect.soft(container.byTestId("sa-toggle-state-job")!.disabled).toBe(false)
    expect(container.byTestId("sa-issue-toggle-job")!.disabled).toBe(true)
    await act(async () => win.history.back())
    expect(ask).toHaveBeenCalledWith("Discard unsaved changes?")
    ask.mockClear()
    await choose(container, "alice")
    expect.soft(container.byTestId("sa-issue-toggle-job")!.disabled).toBe(false)
    await act(async () => win.history.back())
    expect(ask).not.toHaveBeenCalled()
    await unmount()
  })

  it("drops the stale handover after retrying a conflict", async () => {
    const data = { service_accounts: [job] }
    const { container, win, unmount } = await task("services=job", data, vi.fn(() => {
      data.service_accounts = [{ ...job, revision: 3 }]
    }))
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new portal.PortalError(409, "changed"))
    const ask = win.confirm = vi.fn(() => false)
    await choose(container, "bob")
    await container.byTestId("sa-transfer-job")!.click()
    expect.soft(document.activeElement?.getAttribute("role")).toBe("alert")
    await container.buttonsByText("Try again")[0].click()
    expect(container.byTestId("sa-transfer-job")).toBeUndefined()
    expect.soft(container.byTestId("sa-issue-toggle-job")!.disabled).toBe(false)
    await act(async () => win.history.back())
    expect(ask).not.toHaveBeenCalled()
    await unmount()
  })

  it("shows state, usage, owner warning and one save notice inside Manage", async () => {
    const review = { last_request_at: "2026-12-02T01:02:00Z", month_start: "2026-12-01T00:00:00Z", calls: 42, unknown_costs: 0, spent: { USD: 3 }, limits: [], limit_state: "none" }
    const { container, unmount } = await task("services=job&from=/inbox", { service_accounts: [{ ...job, review, owner: "retired@acme.dev", needs_owner: true }] })
    const sheet = container.byTestId("mock-sheet-open")!
    expect.soft(sheet.textContent.split("Last request")).toHaveLength(2)
    expect.soft(sheet.all().find(n => n.tagName === "SPAN" && n.textContent.startsWith("Last request"))?.getAttribute("title")).toContain("2026-12-02")
    expect.soft(sheet.all().some(n => n.getAttribute("class")?.includes("pt-3") && n.byTestId("sa-owner-job") && !n.byTestId("sa-usage-job"))).toBe(true)
    for (const text of ["Active", "Requests this month: 42", "Owner disabled"]) {
      expect.soft(sheet.textContent.split(text)).toHaveLength(2)
    }
    vi.spyOn(portal, "portalJSON").mockResolvedValue({ ...job, revision: 3, owner: "bob" })
    expect.soft(sheet.textContent).not.toContain("The new owner can")
    await choose(container, "bob")
    expect(container.byTestId("sa-transfer-job")!.parentNode!.textContent).toContain("The new owner can issue and revoke keys")
    await container.byTestId("sa-transfer-job")!.click()
    expect.soft(sheet.textContent).not.toContain("The new owner can")
    expect(sheet.byTestId("sa-saved-job")?.getAttribute("role")).toBe("status")
    expect(container.all().filter(n => n.getAttribute("data-testid") === "sa-saved-job")).toHaveLength(1)
    await unmount()
  })

  it("asks before leaving a saving handover and ignores a late success", async () => {
    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, win, unmount } = await task("services=job", { service_accounts: [job] })
    const ask = win.confirm = vi.fn(() => true)
    await choose(container, "bob")
    await container.byTestId("sa-transfer-job")!.click()
    await act(async () => win.history.back())
    expect(ask).toHaveBeenCalledWith("Leave while saving?")
    await act(async () => pending.resolve({ ...job, revision: 3, owner: "bob" }))
    expect(container.byTestId("sa-saved-job")).toBeUndefined()
    await unmount()
  })

  it("keeps approval groups across panels and discards only on confirmed leave", async () => {
    const requests = [{ id: "req", name: "Daily", status: "pending", revision: 1, requester: "bob" }]
    const { container, win, unmount } = await task("services", { service_accounts: [job], requests })
    const ask = win.confirm = vi.fn(() => false)
    await container.byTestId("sa-review-request-req")!.click()
    await container.byTestId("sa-approval-groups")!.all().find(n => n.getAttribute("data-group-picker-trigger") != null)!.click()
    await container.all().find(n => n.getAttribute("data-group-option") === "product_team")!.click()
    const picked = () => container.all().some(n => n.getAttribute("data-group-tag") === "product_team")
    expect(picked()).toBe(true)
    await container.byTestId("sa-manage-job")!.click()
    await act(async () => win.history.back())
    expect.soft(ask).not.toHaveBeenCalled()
    expect.soft(container.byTestId("mock-sheet-open")).toBeUndefined()
    expect(picked()).toBe(true)
    const go = vi.fn()
    const leave = (to: string) => act(async () => {
      win.dispatchEvent(new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to, go } }))
    })
    ask.mockClear()
    await leave("/people?services=&panel=new-service")
    expect.soft(ask).not.toHaveBeenCalled()
    await leave("/people?groups")
    expect(ask).toHaveBeenCalledWith("Discard unsaved changes?")
    expect(go).not.toHaveBeenCalled()
    expect(picked()).toBe(true)
    ask.mockReturnValue(true)
    await leave("/inbox")
    expect(go).toHaveBeenCalledOnce()
    expect(picked()).toBe(false)
    await unmount()
  })

  it("focuses the address after an approval is refused", async () => {
    const requests = [{ id: "req", name: "Daily", status: "pending" as const, revision: 1, requester: "bob" }]
    const origin = "https://portal.invalid"
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new portal.PortalError(403, "denied", "", "origin_mismatch", { expectedOrigin: origin }))
    const { container, unmount } = await mountHost(createElement(ServiceApprovals, { requests, options: [], reload: vi.fn() }))
    await container.byTestId("sa-review-request-req")!.click()
    await container.byTestId("sa-approve-request-req")!.click()
    expect(document.activeElement?.getAttribute("role")).toBe("alert")
    expect(document.activeElement?.textContent).toContain(origin)
    await unmount()
  })

  it("opens the newly created account after closing the form", async () => {
    const data = { service_accounts: [] as typeof job[] }
    vi.spyOn(portal, "portalJSON").mockResolvedValue(job)
    const { container, win, unmount } = await task("panel=new-service", data, vi.fn(() => { data.service_accounts = [job] }))
    const sheet = container.byTestId("mock-sheet-open")!
    await sheet.all().find(n => n.tagName === "INPUT")!.changeValue(job.name)
    await sheet.all().find(n => n.tagName === "FORM")!.emit("submit")
    expect(new URLSearchParams(win.location.search).get("services")).toBe("job")
    expect(container.byTestId("mock-sheet-open")?.byTestId("sa-owner-job")).toBeDefined()
    await unmount()
  })

  it("asks before leaving a saving Action", async () => {
    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, win, unmount } = await mountHost(createElement(Action, {
      path: "/admin/api/example", label: "Revoke", prompt: "Revoke key?", validate: () => true, done: vi.fn(),
    }), "en", "https://portal.invalid/people")
    const ask = win.confirm = vi.fn(() => false)
    await container.buttonsByText("Revoke")[0].click()
    await container.byTestId("action-confirm-submit")!.click()
    const go = vi.fn()
    win.dispatchEvent(new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go } }))
    expect(ask).toHaveBeenCalledWith("Leave while saving?")
    expect(go).not.toHaveBeenCalled()
    await act(async () => pending.resolve({}))
    await unmount()
  })

  it("returns a direct create-group link to Groups", async () => {
    const { container, win, unmount } = await task("panel=create-group")
    await container.byTestId("mock-sheet-open")!.buttonsByText("Cancel")[0].click()
    expect(new URLSearchParams(win.location.search).has("groups")).toBe(true)
    expect(container.byTestId("group-new-button")).toBeDefined()
    await unmount()
  })

  it.each(["groups", "services"])("ignores a late save after reopening %s", async tab => {
    const pending = delayedResponse()
    const post = vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, unmount } = await task(tab)
    const open = () => container.byTestId(tab === "groups" ? "group-new-button" : "service-account-new-toggle")!.click()
    const field = (tag: string) => container.byTestId("mock-sheet-open")!.all().find(n => n.tagName === tag)!
    await open()
    await field("INPUT").changeValue("First")
    await field("FORM").emit("submit")
    expect(post).toHaveBeenCalledOnce()
    await container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect.soft(container.byTestId("sa-create-discard-dialog")!.textContent).toContain("The change is being saved")
    await container.byTestId("sa-create-discard-confirm")!.click()
    await open()
    await field("INPUT").changeValue("Second")
    await act(async () => pending.resolve({ id: "first" }))
    expect(container.byTestId("mock-sheet-open")).toBeDefined()
    expect(field("INPUT").value).toBe("Second")
    await container.byTestId("mock-sheet-open")!.buttonsByText("Cancel")[0].click()
    expect(container.byTestId("sa-create-discard-confirm")).toBeDefined()
    await unmount()
  })

  it("warns about losing a pending invitation and returns to Copy link from the body", async () => {
    vi.stubGlobal("FormData", class { get() { return "a@example.org" } })
    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, unmount } = await task("panel=invite")
    const sheet = container.byTestId("mock-sheet-open")!
    await sheet.all().find(n => n.tagName === "FORM")!.emit("submit")
    await sheet.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect.soft(container.textContent).toContain("Leave while the invitation is being created?")
    expect.soft(container.textContent).toContain("may still be created")
    expect.soft(container.textContent).toContain("Change history")
    expect.soft(container.textContent).toContain("same email address to invalidate the old link")
    Object.assign(document, { querySelector: (selector: string) => selector === '[data-slot="sheet-content"][data-state="open"]' ? sheet : null })
    Object.assign(sheet, { querySelector: (selector: string) => selector === "[data-copy-link]" ? sheet.all().find(n => n.getAttribute("data-copy-link") != null) : null })
    opener.keep!()
    await act(async () => pending.resolve({ url: "https://portal.invalid/invite/accept#example", expires_at: "2030-01-01T00:00:00Z" }))
    const cancel = container.byTestId("sa-create-discard-dialog")!.buttonsByText("Cancel")[0]
    cancel.focus()
    await cancel.click()
    opener.restore!(new Event("close"))
    expect(document.activeElement?.textContent).toBe("Copy link")
    await unmount()
  })

  it("creating an invitation copies its link and lets Close leave without a warning", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal("FormData", class { get(key: string) { return key === "name" ? "Alex" : "a@example.org" } })
    vi.stubGlobal("navigator", { languages: ["en"], clipboard: { writeText } })
    vi.spyOn(portal, "portalJSON").mockResolvedValue({ url: "https://portal.invalid/invite/accept#example", expires_at: "2030-01-01T00:00:00Z" })
    const { container, unmount } = await task("panel=invite")
    await container.byTestId("mock-sheet-open")!.all().find(n => n.tagName === "FORM")!.emit("submit")
    expect(writeText).toHaveBeenCalledWith("https://portal.invalid/invite/accept#example")
    expect.soft(container.byTestId("mock-sheet-open")?.textContent).toContain("Alex · a@example.org")
    expect.soft(container.byTestId("mock-sheet-open")?.textContent).toMatch(/Product Team/i)
    expect.soft(container.byTestId("mock-sheet-open")?.textContent).toContain("You can't view this link again after closing.")
    expect.soft(document.activeElement?.textContent).toBe("Copied")
    expect(container.buttonsByText("Close")[0].getAttribute("data-variant")).toBe("default")
    await container.buttonsByText("Close")[0].click()
    expect(container.byTestId("sa-create-discard-dialog")).toBeUndefined()
    await unmount()
  })

  it("shows the invitation link before a stalled clipboard write settles", async () => {
    let finishCopy: (() => void) | undefined
    const writeText = vi.fn(() => new Promise<void>(done => { finishCopy = done }))
    vi.stubGlobal("FormData", class { get(key: string) { return key === "name" ? "Alex" : "a@example.org" } })
    vi.stubGlobal("navigator", { languages: ["en"], clipboard: { writeText } })
    vi.spyOn(portal, "portalJSON").mockResolvedValue({ url: "https://portal.invalid/invite/accept#stalled", expires_at: "2030-01-01T00:00:00Z" })
    const { container, unmount } = await task("panel=invite")
    await container.byTestId("mock-sheet-open")!.all().find(n => n.tagName === "FORM")!.emit("submit")
    expect(writeText).toHaveBeenCalledTimes(1)
    expect(container.byTestId("mock-sheet-open")?.textContent).toContain("https://portal.invalid/invite/accept#stalled")
    expect(container.buttonsByText("Copy link").length).toBeGreaterThan(0)
    await act(async () => { finishCopy?.(); await Promise.resolve() })
    expect(container.buttonsByText("Copied").length).toBeGreaterThan(0)
    expect(container.buttonsByText("Close")[0].getAttribute("data-variant")).toBe("default")
    await unmount()
  })

  it("keeps the uncopied-link warning when the automatic copy is refused and lets the manual copy work", async () => {
    const writeText = vi.fn().mockRejectedValueOnce(new Error("denied")).mockResolvedValue(undefined)
    vi.stubGlobal("FormData", class { get(key: string) { return key === "name" ? "Alex" : "a@example.org" } })
    vi.stubGlobal("navigator", { languages: ["en"], clipboard: { writeText } })
    vi.spyOn(portal, "portalJSON").mockResolvedValue({ url: "https://portal.invalid/invite/accept#example", expires_at: "2030-01-01T00:00:00Z" })
    const { container, unmount } = await task("panel=invite")
    await container.byTestId("mock-sheet-open")!.all().find(n => n.tagName === "FORM")!.emit("submit")
    expect(writeText).toHaveBeenCalledTimes(1)
    expect.soft(document.activeElement?.textContent).toBe("Copy link")
    expect(container.byTestId("mock-sheet-open")?.textContent).toContain("https://portal.invalid/invite/accept#example")
    await container.buttonsByText("Close")[0].click()
    const question = container.byTestId("sa-create-discard-dialog")!
    expect.soft(question.textContent).toContain("You haven't copied the invitation link. It won't be shown again.")
    expect.soft(question.getAttribute("data-close")).toBe("Close")
    expect.soft(container.byTestId("sa-create-discard-confirm")!.textContent).toBe("Close anyway")
    await question.buttonsByText("Cancel")[0].click()
    await container.buttonsByText("Copy link")[0].click()
    expect(writeText).toHaveBeenCalledTimes(2)
    expect(container.buttonsByText("Copied").length).toBeGreaterThan(0)
    expect(container.buttonsByText("Close")[0].getAttribute("data-variant")).toBe("default")
    await unmount()
  })

  it("explains shared demo refusals inside the tool dialog", async () => {
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? populated[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    vi.spyOn(portal, "portalFetch").mockRejectedValue(new portal.PortalError(403, "demo", "", "public_demo_not_available"))
    const { container, unmount } = await mountHost(createElement(InboxPage))
    await container.byTestId("inbox-drift-allow-mcp-docs/search")!.click()
    await container.byTestId("inbox-drift-confirm")!.click()
    const dialog = container.byTestId("inbox-drift-dialog")!
    expect.soft(dialog.getAttribute("data-close")).toBe("Close")
    expect(dialog.textContent).toContain("This action is unavailable in the shared demo. Alice and Bob must keep their roles. Only simulated providers are reachable.")
    expect(document.activeElement?.getAttribute("role")).toBe("alert")
    await unmount()
  })

  it.each([false, true])("keeps the issue button mounted during reload (conflict %s)", async conflict => {
    let loading = false
    const data = { service_accounts: [{ id: "sa-ci", name: "CI", owner: "alice", revision: 2, groups: [], keys: [] }] }
    const reload = vi.fn(() => { loading = !conflict })
    vi.spyOn(portal, "usePortal").mockImplementation(() => ({
      data: loading ? undefined : data, error: null, loading, refreshing: false, reload,
    }))
    const post = vi.spyOn(portal, "portalJSON")
    if (conflict) post.mockRejectedValue(new portal.PortalError(409, "changed"))
    else post.mockResolvedValue({ key: "example", meta: { name: "CI-key" } })
    vi.stubGlobal("navigator", { languages: ["en"], clipboard: { writeText: vi.fn() } })
    const { container, win, unmount } = await mountHost(createElement(Services, { groups: [], people: [], selfUser: "alice" }), "en", "https://portal.invalid/people")
    const trigger = container.byTestId("sa-issue-toggle-sa-ci")!
    await trigger.click()
    await container.byTestId("sa-key-name-sa-ci")!.changeValue("custom")
    await container.byTestId("sa-issue-form-sa-ci")!.emit("submit")
    if (conflict) {
      win.confirm = () => false
      await container.byTestId("sa-issue-dialog")!.buttonsByText("Try again")[0].click()
      expect(container.byTestId("sa-key-name-sa-ci")!.value).toBe("custom")
      expect(container.byTestId("sa-key-submit-sa-ci")!.getAttribute("disabled")).toBeNull()
    } else {
      await container.byTestId("sa-hide-key-sa-ci")!.click()
    }
    expect(reload).toHaveBeenCalledOnce()
    expect(container.byTestId("sa-issue-toggle-sa-ci")).toBe(trigger)
    await unmount()
  })

  it("dismisses the standalone service question when creation succeeds", async () => {
    const data = { service_accounts: [] }
    vi.spyOn(portal, "usePortal").mockReturnValue({ data, error: null, loading: false, reload: vi.fn() })
    const pending = delayedResponse()
    vi.spyOn(portal, "portalJSON").mockReturnValue(pending.promise)
    const { container, unmount } = await mountHost(createElement(Services, { selfUser: "alice" }))
    await container.byTestId("service-account-new-toggle")!.click()
    const sheet = container.byTestId("mock-sheet-open")!
    await sheet.all().find(n => n.tagName === "INPUT")!.changeValue("Report")
    await sheet.all().find(n => n.tagName === "FORM")!.emit("submit")
    await sheet.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect(container.byTestId("sa-create-discard-dialog")).toBeDefined()
    await act(async () => pending.resolve(job))
    expect(!!container.byTestId("sa-create-discard-dialog")).toBe(false)
    await unmount()
  })

  it("shows no late error of an earlier service account in the next draft", async () => {
    const answers: Record<string, unknown> = { ...populated, "/admin/api/service-accounts": { service_accounts: [] } }
    vi.spyOn(portal, "usePortal").mockImplementation(path => ({
      data: path ? answers[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    vi.stubGlobal("HTMLFormElement", class {})
    let fail: (reason: unknown) => void = () => {}
    vi.spyOn(portal, "portalJSON").mockReturnValue(new Promise((_, reject) => { fail = reject }))
    const { container, unmount } = await mountHost(createElement(Services, { groups: [], people: [], selfUser: "alice" }), "en", "https://portal.invalid/people")
    const open = () => container.byTestId("service-account-new-toggle")!.click()
    const field = (tag: string) => container.byTestId("mock-sheet-open")!.all().find(n => n.tagName === tag)!
    await open()
    await field("INPUT").changeValue("First")
    await field("FORM").emit("submit")
    await container.byTestId("mock-sheet-open")!.all().find(n => n.getAttribute("aria-label") === "Close")!.click()
    expect.soft(container.byTestId("sa-create-discard-dialog")!.textContent).toContain("The change is being saved")
    await container.byTestId("sa-create-discard-confirm")!.click()
    await open()
    await field("INPUT").changeValue("Second")
    await act(async () => fail(new portal.PortalError(500, "late-request")))
    expect(container.byTestId("mock-sheet-open")!.textContent).not.toContain("late-request")
    expect(field("INPUT").value).toBe("Second")
    await unmount()
  })

  it("says Saved and lets a key be issued only after the list was read again", async () => {
    let refreshing = false
    const data = { service_accounts: [{ id: "sa-ci", name: "CI", owner: "alice", revision: 2, groups: [], keys: [], disabled: true }] }
    vi.spyOn(portal, "usePortal").mockImplementation(() => ({
      data, error: null, loading: false, refreshing, reload: () => { refreshing = true },
    }))
    const post = vi.spyOn(portal, "portalJSON").mockResolvedValue({ ...data.service_accounts[0], revision: 3, disabled: false })
    const { container, unmount } = await mountHost(createElement(Services, { groups: [], people: [], selfUser: "alice" }), "en", "https://portal.invalid/people")
    await container.byTestId("sa-toggle-state-sa-ci")!.click()
    expect(post).toHaveBeenCalledOnce()
    expect(container.byTestId("sa-saved-sa-ci")).toBeUndefined()
    await container.byTestId("sa-issue-toggle-sa-ci")!.click()
    expect(container.byTestId("sa-key-submit-sa-ci")!.getAttribute("disabled")).not.toBeNull()
    refreshing = false
    await container.byTestId("sa-key-name-sa-ci")!.changeValue("nightly")
    expect(container.byTestId("sa-saved-sa-ci")).toBeDefined()
    expect(container.byTestId("sa-key-submit-sa-ci")!.getAttribute("disabled")).toBeNull()
    await unmount()
  })

  it("restores the latest Members address without panel state and passes Back once after discard", async () => {
    const ask = vi.fn<(go: () => void) => void>()
    function Draft() {
      const [edited, edit] = useState(false)
      usePageLeave("people", ask, "panel")
      return createElement("button", { onClick: () => edit(true) }, edited ? "Edited" : "Edit")
    }
    const ui = await mountHost(createElement(Draft), "en", "https://portal.invalid/people")
    ui.win.history.replaceState(null, "", "/inbox")
    ui.win.history.pushState({ panelField: "panel" }, "", "/people?panel=invite")
    await ui.container.buttonsByText("Edit")[0].click()
    ui.win.history.back()
    expect(ask).toHaveBeenCalledOnce()
    expect(ui.win.location.search).toBe("?panel=invite")
    expect(ui.win.history.state).toBeNull()
    ask.mock.calls[0][0]()
    expect(ui.win.location.pathname).toBe("/inbox")
    expect(ask).toHaveBeenCalledOnce()
    await ui.unmount()
  })

  it.each(["invite", "create-group", "new-service"])("protects the %s draft on Back and navigation", async (panel) => {
    const answers: Record<string, unknown> = {
      ...populated, "/auth/info": { password: true }, "/admin/api/budget-pools": { pools: [] },
      "/portal/api/me": { principal: { user: "alice", admin: true } },
      "/admin/api/service-accounts": { service_accounts: [] },
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? answers[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    vi.stubGlobal("HTMLFormElement", class {})
    const ui = await mountHost(createElement(PeoplePage), "en", "https://portal.invalid/people?panel=" + panel)
    const sheet = ui.container.byTestId("mock-sheet-open")!
    const field = sheet.all().find((n) => n.tagName === "INPUT")!
    await field.changeValue("draft")
    const cancel = sheet.buttonsByText("Cancel")[0]
    expect(cancel.getAttribute("data-variant")).toBe("outline")
    expect(cancel.parentNode?.children[0].getAttribute("data-variant")).toBe("default")
    cancel.focus()
    await cancel.click()
    expect.soft(ui.container.byTestId("sa-create-discard-dialog")?.getAttribute("data-close")).toBe("Close")
    opener.keep!()
    ui.container.buttonsByText("Keep editing")[0].focus()
    await ui.container.buttonsByText("Keep editing")[0].click()
    opener.restore!(new Event("close"))
    expect(document.activeElement === (cancel as unknown as HTMLElement)).toBe(true)
    expect(field.value).toBe("draft")
    const go = vi.fn()
    await act(async () => {
      ui.win.dispatchEvent(new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go } }))
    })
    expect(ui.container.byTestId("sa-create-discard-dialog")).toBeDefined()
    await ui.container.buttonsByText("Keep editing")[0].click()
    expect(go).not.toHaveBeenCalled()
    await act(async () => ui.win.history.back())
    expect(field.value).toBe("draft")
    expect(ui.win.location.search).toBe("?panel=" + panel)
    expect(ui.win.history.state).toMatchObject({ panelField: "panel" })
    await ui.container.byTestId("sa-create-discard-confirm")!.click()
    expect(ui.container.byTestId("mock-sheet-open")).toBeUndefined()
    if (panel !== "invite") {
      expect(ui.win.location.search).toBe(panel === "create-group" ? "?groups=" : "?services=")
      closeSheet?.(new Event("close", { cancelable: true }))
      expect(document.activeElement?.getAttribute("data-testid")).toBe(panel === "create-group" ? "group-new-button" : "service-account-new-toggle")
    }
    await ui.unmount()
  })

  it("rejects an unknown history view and shows a failed read inside history", async () => {
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? clean[path] : undefined, loading: false, refreshing: false, reload: vi.fn(),
      error: path === "/admin/api/requests" ? new portal.PortalError(500, "req-history") : null,
    }))
    const ui = await mountHost(createElement(InboxPage), "en", "https://portal.invalid/inbox?history=nonsense")
    expect(ui.container.byTestId("inbox-history")).toBeUndefined()
    await ui.container.buttonsByText("History")[0].click()
    expect(ui.container.byTestId("inbox-history")?.textContent).toContain("req-history")
    expect(ui.container.textContent.match(/req-history/g)).toHaveLength(1)
    await ui.unmount()
  })

  it("opens decision history via ?history=1 across reload and Back (#494)", async () => {
    const requested: (string | null)[] = []
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      requested.push(path)
      return { data: path ? populated[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }
    })
    const direct = await mountHost(createElement(InboxPage), "en", "https://portal.invalid/inbox?history=1")
    expect(requested).toContain("/admin/api/requests")
    expect(direct.container.byTestId("inbox-history")).toBeDefined()
    await act(async () => { direct.win.history.back() })
    expect(direct.win.location.search).toBe("")
    expect(direct.container.byTestId("inbox-history")).toBeUndefined()
    await direct.unmount()

    const fresh = await mountHost(createElement(InboxPage), "en")
    await fresh.container.buttonsByText("History")[0].click()
    expect(fresh.win.location.search).toBe("?history=1")
    expect(fresh.container.byTestId("inbox-history")).toBeDefined()
    await act(async () => { fresh.win.history.back() })
    expect(fresh.win.location.search).toBe("")
    await fresh.unmount()
  })

  it("confirms tool description drift in a centered dialog instead of inline (#494)", async () => {
    const driftReload = vi.fn()
    const overviewReload = vi.fn()
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? populated[path] : undefined, error: null, loading: false, refreshing: false,
      reload: path === "/admin/api/drift" ? driftReload : path === "/admin/api/overview" ? overviewReload : vi.fn(),
    }))
    const calls: { url: string; method: string; body: unknown }[] = []
    vi.spyOn(portal, "portalFetch").mockImplementation(async (path, init) => {
      calls.push({ url: path, method: (init?.method ?? "GET").toUpperCase(), body: init?.body ? JSON.parse(String(init.body)) : undefined })
      return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json", "X-Tollarch-Request-Id": "req-drift" } })
    })
    const { container, unmount } = await mountHost(createElement(InboxPage), "en")
    const allow = container.byTestId("inbox-drift-allow-mcp-docs/search")!
    expect(allow.getAttribute("aria-haspopup")).toBe("dialog")
    await allow.click()
    expect(container.byTestId("inbox-drift-dialog")).toBeDefined()
    expect(container.byTestId("inbox-drift")!.byTestId("inbox-drift-confirm")).toBeUndefined()
    await container.buttonsByText("Cancel")[0].click()
    expect(container.byTestId("inbox-drift-dialog")).toBeUndefined()
    expect(calls).toHaveLength(0)
    await allow.click()
    await container.byTestId("inbox-drift-confirm")!.click()
    expect(calls).toEqual([{ url: "/admin/api/drift/mcp-docs/search", method: "POST", body: { pending: undefined } }])
    expect(driftReload).toHaveBeenCalledTimes(1)
    expect(overviewReload).toHaveBeenCalledTimes(1)
    expect(container.byTestId("inbox-drift-dialog")).toBeUndefined()
    await unmount()
  })

  describe("focus fallbacks when the opened row is gone (#24 item 5)", () => {
    it("keeps focus in the Inbox after approving a tool version while its row is still present", async () => {
      const data: Record<string, unknown> = {
        ...populated, "/admin/api/drift": { drifted: { "mcp-docs/search": { pending_description: "Updated search parameter schema" } } },
      }
      vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
        data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
      }))
      vi.spyOn(portal, "portalFetch").mockResolvedValue(new Response("{}", { status: 200 }))
      const { container, unmount } = await mountHost(createElement(InboxPage), "en")
      const allow = container.byTestId("inbox-drift-allow-mcp-docs/search")!
      allow.focus()
      await allow.click()
      await container.buttonsByText("Cancel")[0].click()
      const cancelPrevent = vi.fn()
      closeDialog!({ preventDefault: cancelPrevent } as unknown as Event)
      expect(cancelPrevent).toHaveBeenCalled()
      expect(document.activeElement).toBe(allow)

      await allow.click()
      await container.byTestId("inbox-drift-confirm")!.click()
      expect(container.byTestId("inbox-drift-dialog")).toBeUndefined()
      // The drift list reloads asynchronously, so the row and its button can still be present here.
      expect(container.byTestId("inbox-drift-allow-mcp-docs/search")).toBeDefined()
      const preventDefault = vi.fn()
      closeDialog!({ preventDefault } as unknown as Event)
      expect(preventDefault).toHaveBeenCalled()
      const active = document.activeElement as unknown as HostNode
      expect(active).not.toBe(document.body)
      expect(active.isConnected).toBe(true)
      expect(active.getAttribute("data-testid")).toBe("inbox-content")
      await unmount()
    })

    it("moves focus to the notice after a declined request row is gone", async () => {
      const data: Record<string, unknown> = { ...populated, "/admin/api/requests?status=pending": { requests: (populated["/admin/api/requests?status=pending"] as { requests: unknown[] }).requests.slice() } }
      vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
        data: path ? data[path] : undefined, error: null, loading: false, refreshing: false,
        reload: path === "/admin/api/requests?status=pending" ? () => { data["/admin/api/requests?status=pending"] = { requests: [] } } : vi.fn(),
      }))
      vi.spyOn(portal, "portalFetch").mockResolvedValue(new Response(JSON.stringify({ id: "req-2", status: "rejected" }), { status: 200 }))
      const { container, unmount } = await mountHost(createElement(InboxPage), "en")
      await container.byTestId("inbox-reject-req-2")!.click()
      await container.byTestId("inbox-decline-dialog")!.all().find(n => n.tagName === "FORM")!.emit("submit")
      expect(container.byTestId("inbox-decline-dialog")).toBeUndefined()
      expect(container.byTestId("inbox-reject-req-2")).toBeUndefined()
      const notice = container.byTestId("inbox-notice")!
      expect(notice).toBeDefined()
      closeDialog!({ preventDefault: vi.fn() } as unknown as Event)
      expect(document.activeElement).toBe(notice)
      await unmount()
    })

    it("keeps focus in the Inbox after closing Decline when its row is gone, and returns to the button when it remains", async () => {
      const rows = (populated["/admin/api/requests?status=pending"] as { requests: { id?: string }[] }).requests
      const data: Record<string, unknown> = { ...populated, "/admin/api/requests?status=pending": { requests: rows.slice() } }
      vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
        data: path ? data[path] : undefined, error: null, loading: false, refreshing: false, reload: vi.fn(),
      }))
      const { container, unmount } = await mountHost(createElement(InboxPage), "en")
      const decline = container.byTestId("inbox-reject-req-2")!
      decline.focus()
      await decline.click()
      await container.byTestId("inbox-decline-dialog")!.buttonsByText("Cancel")[0].click()
      closeDialog!({ preventDefault: vi.fn() } as unknown as Event)
      expect(document.activeElement).toBe(decline)

      await decline.click()
      data["/admin/api/requests?status=pending"] = { requests: rows.filter((r) => r.id !== "req-2") }
      await container.byTestId("inbox-decline-dialog")!.buttonsByText("Cancel")[0].click()
      expect(container.byTestId("inbox-reject-req-2")).toBeUndefined()
      closeDialog!({ preventDefault: vi.fn() } as unknown as Event)
      const active = document.activeElement as unknown as HostNode
      expect(active).not.toBe(document.body)
      expect(active.isConnected).toBe(true)
      expect(active.getAttribute("data-testid")).toBe("inbox-content")
      await unmount()
    })

    it("returns focus to a still-present Action trigger and recovers when its row is removed by a later reload", async () => {
      vi.spyOn(portal, "portalJSON").mockResolvedValue({ revoked: true, id: "k1" })
      function RevokeRow() {
        const [shown, setShown] = useState(true)
        return createElement("div", null,
          createElement("main", { id: "main", tabIndex: -1 }),
          createElement("button", { type: "button", "data-testid": "drop-action-row", onClick: () => setShown(false) }, "drop"),
          shown && createElement(Action, {
            path: "/admin/api/people/alice/keys/k1/revoke", label: "Revoke", prompt: "Revoke key?", destructive: true, validate: () => true, done: vi.fn(),
          }),
        )
      }
      const ui = await mountHost(createElement(RevokeRow), "en", "https://portal.invalid/people")
      const trigger = ui.container.buttonsByText("Revoke")[0]
      trigger.focus()
      await trigger.click()
      await ui.container.byTestId("action-confirm-submit")!.click()
      expect(ui.container.byTestId("action-confirm-dialog")).toBeUndefined()
      const preventDefault = vi.fn()
      closeDialog!({ preventDefault } as unknown as Event)
      expect(preventDefault).toHaveBeenCalled()
      expect(document.activeElement).toBe(trigger)
      await ui.container.byTestId("drop-action-row")!.click()
      const active = document.activeElement as unknown as HostNode
      expect(active).not.toBe(document.body)
      expect(active.isConnected).toBe(true)
      expect(active.getAttribute("id")).toBe("main")
      await ui.unmount()

      function RevokeNow() {
        const [shown, setShown] = useState(true)
        return createElement("div", null,
          createElement("main", { id: "main", tabIndex: -1 }),
          shown && createElement(Action, {
            path: "/admin/api/people/alice/keys/k1/revoke", label: "Revoke", prompt: "Revoke key?", destructive: true, validate: () => true, done: () => setShown(false),
          }),
        )
      }
      const now = await mountHost(createElement(RevokeNow), "en", "https://portal.invalid/people")
      const rowTrigger = now.container.buttonsByText("Revoke")[0]
      rowTrigger.focus()
      await rowTrigger.click()
      await now.container.byTestId("action-confirm-submit")!.click()
      expect(now.container.byTestId("action-confirm-dialog")).toBeUndefined()
      expect(now.container.buttonsByText("Revoke")).toHaveLength(0)
      const rowPreventDefault = vi.fn()
      closeDialog!({ preventDefault: rowPreventDefault } as unknown as Event)
      expect(rowPreventDefault).toHaveBeenCalled()
      const after = document.activeElement as unknown as HostNode
      expect(after).not.toBe(document.body)
      expect(after.isConnected).toBe(true)
      expect(after.getAttribute("id")).toBe("main")
      await now.unmount()
    })
    it("keeps focus on a status message focused by the action when its trigger unmounts", async () => {
      vi.spyOn(portal, "portalJSON").mockResolvedValue({ count: 1 })
      function KeyedAction() {
        const [count, setCount] = useState(0)
        const status = useRef<HTMLParagraphElement>(null)
        return createElement("div", null,
          createElement("main", { id: "main", tabIndex: -1 }),
          createElement("p", { ref: status, role: "status", tabIndex: -1 }, "Signed out of other devices"),
          createElement(Action, {
            key: count, path: "/portal/api/session/sign-out-others", label: "Sign out others", prompt: "Sign out other devices?",
            validate: () => true, done: () => { status.current?.focus(); setCount((n) => n + 1) },
          }),
        )
      }
      const ui = await mountHost(createElement(KeyedAction), "en", "https://portal.invalid/account")
      const trigger = ui.container.buttonsByText("Sign out others")[0]
      trigger.focus()
      await trigger.click()
      await ui.container.byTestId("action-confirm-submit")!.click()
      expect(ui.container.byTestId("action-confirm-dialog")).toBeUndefined()
      const notice = ui.container.all().find((n) => n.getAttribute("role") === "status")!
      expect(notice).toBeDefined()
      const preventDefault = vi.fn()
      closeDialog!({ preventDefault } as unknown as Event)
      expect(preventDefault).toHaveBeenCalled()
      expect(document.activeElement).toBe(notice)
      await ui.unmount()
    })
  })
})

it("keeps a manager's key label across conflict and asks before hiding the secret", async () => {
  const account = { id: "job", name: "Report", disabled: false, revision: 2, keys: [] }
  const data = { service_accounts: [account], requests: [] }
  const reload = vi.fn(() => { data.service_accounts = [{ ...account, revision: 3 }] })
  vi.spyOn(portal, "usePortal").mockImplementation(() => ({ data, loading: false, error: null, reload }))
  const post = vi.spyOn(portal, "portalJSON").mockResolvedValueOnce(data)
    .mockRejectedValueOnce(new portal.PortalError(409, "changed")).mockResolvedValueOnce(data)
    .mockResolvedValueOnce({ key: "example", meta: { name: "nightly" } })
  const { container, win, unmount } = await mountHost(createElement(ManagedServiceContents), "en", "https://portal.invalid/keys")
  const confirm = vi.fn(() => false)
  win.confirm = confirm
  await container.byTestId("service-key-issue")!.click()
  await container.byTestId("service-key-name")!.changeValue("nightly")
  const submit = () => container.byTestId("service-key-confirm")!.parentNode!.parentNode!.emit("submit")
  await submit()
  expect.soft(document.activeElement?.getAttribute("role")).toBe("alert")
  await container.buttonsByText("Try again")[0].click()
  expect(container.byTestId("service-key-name")?.value).toBe("nightly")
  await submit()
  expect(post).toHaveBeenLastCalledWith("/portal/api/service-accounts/job/keys",
    expect.objectContaining({ body: { revision: 3, name: "nightly" } }))
  const buttons = container.byTestId("service-key-secret")!.all().filter(n => n.tagName === "BUTTON")
  expect.soft(buttons.map(n => n.textContent)).toEqual(["Copy key", "Close"])
  expect.soft(buttons[0].parentNode?.getAttribute("class")?.split(" ")).toContain("flex-col")
  expect.soft(container.buttonsByText("Copy key")[0].getAttribute("data-variant")).toBe("default")
  expect.soft(container.byTestId("service-key-secret")!.textContent).toContain("New key for ReportThis key is shown only once. Copy it and keep it in a safe place.")
  expect.soft(container.buttonsByText("Close")[0].getAttribute("data-variant")).toBe("outline")
  for (const hidden of [true, false]) {
    Object.assign(document, { hidden })
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")) })
    const code = container.byTestId("service-key-secret")!.all().find(n => n.tagName === "CODE")!
    expect(code.textContent).toBe("example")
    expect(code.getAttribute("hidden") != null).toBe(hidden)
  }
  const leave = new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to: "/inbox", go: vi.fn() } })
  win.dispatchEvent(leave)
  expect(leave.defaultPrevented).toBe(true)
  expect(confirm).toHaveBeenCalledOnce()
  confirm.mockClear()
  const hide = () => container.byTestId("service-key-secret")!.all().filter(n => n.tagName === "BUTTON").at(-1)!.click()
  await hide()
  expect(confirm).toHaveBeenCalledOnce()
  expect(container.byTestId("service-key-secret")?.textContent).toContain("example")
  confirm.mockReturnValue(true)
  await hide()
  expect(container.byTestId("service-key-secret")).toBeUndefined()
  await unmount()
})
