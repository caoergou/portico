import { act, createElement } from "react"
import { afterEach, expect, it, vi } from "vitest"

// Radix checks for a DOM at module load, before the test host is installed.
vi.hoisted(() => {
  vi.stubGlobal("window", { document: { createElement: () => {} } })
})
vi.unstubAllGlobals()

vi.mock("@/components/ui/dialog", async () => {
  const { createElement: h } = await import("react")
  const pass = ({ children }: { children?: React.ReactNode }) => h("div", null, children)
  return {
    Dialog: ({ open, children }: { open?: boolean; children?: React.ReactNode }) =>
      open ? h("div", { "data-dialog": "" }, children) : null,
    DialogContent: pass,
    DialogHeader: pass,
    DialogFooter: pass,
    DialogTitle: pass,
    DialogDescription: pass,
  }
})

vi.mock("@/components/ui/dropdown-menu", async () => {
  const { createElement: h } = await import("react")
  const pass = ({ children }: { children?: React.ReactNode }) => h("div", null, children)
  return {
    DropdownMenu: pass,
    DropdownMenuTrigger: pass,
    DropdownMenuContent: pass,
    DropdownMenuItem: ({ children, onSelect, ...props }: { children?: React.ReactNode; onSelect?: () => void } & Record<string, unknown>) =>
      h("button", { type: "button", ...props, onClick: () => onSelect?.() }, children),
  }
})

vi.mock("@/components/ui/popover", async () => {
  const { createElement: h } = await import("react")
  const pass = ({ children }: { children?: React.ReactNode }) => h("div", null, children)
  return { Popover: pass, PopoverAnchor: pass, PopoverTrigger: pass, PopoverContent: pass }
})

import { I18nProvider } from "@/i18n"
import { SessionContext, useSessionReads } from "@/lib/portal"
import KeysPage from "../keys"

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
  scrollTop = 0
  clientWidth = 1440
  scrollWidth = 1440
  scrollHeight = 900
  clientHeight = 900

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
  scrollTo({ top }: { top: number }) { this.scrollTop = top }
  scrollIntoView() {}
  getBoundingClientRect() { return { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0, x: 0, y: 0 } }
  getClientRects() { return [] }
  matches() { return false }
  closest(selector: string): HostNode | null {
    if (selector !== '[role="dialog"]') return null
    if (this.getAttribute("role") === "dialog") return this
    return this.parentNode?.closest(selector) ?? null
  }
  querySelector() { return null }
  querySelectorAll() { return [] }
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
  async emit(type: string) {
    const ev = { type, target: this, currentTarget: this, preventDefault() {}, stopPropagation() {} }
    const chain: HostNode[] = [this]
    for (let n: HostNode | null = this.parentNode; n; n = n.parentNode) chain.push(n)
    await act(async () => {
      for (const capture of [true, false]) {
        for (const node of capture ? chain.toReversed() : chain) {
          for (const fn of node.listeners.get(type + capture) ?? []) fn.call(node, ev)
        }
      }
    })
  }
  async click() { await this.emit("click") }
  all(): HostNode[] {
    return [this, ...this.children.flatMap((c) => c.all())]
  }
  buttons(label: string): HostNode[] {
    return this.all().filter((n) => n.tagName === "BUTTON" && (n.textContent.trim() === label || n.getAttribute("aria-label") === label))
  }
}

const me = { public_url: "https://gateway.test", principal: { user: "member" }, capabilities: [] }
const laptop = { id: "k1", name: "Laptop key", prefix: "tla_laptop_prefix" }
const phone = { id: "k2", name: "Phone key", prefix: "tla_phone_prefix" }
const json = (value: unknown, status = 200) => Response.json(value, { status })

async function mountKeys(initial = { profile: () => json(me), keys: () => json({ keys: [laptop] }) }) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("localStorage", { getItem: () => "en", setItem: () => {} })
  const body = new HostNode("body")
  const doc = Object.assign(new EventTarget(), {
    nodeType: 9,
    body,
    documentElement: new HostNode("html"),
    activeElement: body,
    hidden: false,
    querySelector: () => null,
    createElement: (tag: string) => new HostNode(tag),
    createElementNS: (_ns: string, tag: string) => new HostNode(tag),
    createTextNode: (text: string) => Object.assign(new HostNode("#text", 3), { nodeValue: String(text) }),
  })
  body.ownerDocument = doc
  const container = new HostNode("div")
  container.ownerDocument = doc
  body.appendChild(container)
  vi.stubGlobal("document", doc)
  const win = Object.assign(new EventTarget(), {
    document: doc,
    location: new URL("https://portal.invalid/keys"),
    navigator: { languages: ["en-US"] },
    HTMLIFrameElement: class {},
    HTMLSelectElement: HostNode,
    getComputedStyle: () => ({ animationName: "none", display: "block" }),
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
    setTimeout,
    clearTimeout,
    requestAnimationFrame: (fn: () => void) => setTimeout(fn, 0),
    cancelAnimationFrame: clearTimeout,
  })
  Object.assign(doc, { defaultView: win, oninput: null })
  vi.stubGlobal("Node", HostNode)
  vi.stubGlobal("DocumentFragment", class extends HostNode {
    constructor() { super("#document-fragment", 11) }
  })
  vi.stubGlobal("MutationObserver", class {
    observe() {}
    disconnect() {}
  })
  vi.stubGlobal("Element", HostNode)
  vi.stubGlobal("HTMLElement", HostNode)
  vi.stubGlobal("window", win)

  const answer = { ...initial }
  const calls: { path: string; method: string }[] = []
  vi.stubGlobal("fetch", async (url: string | URL, init: RequestInit = {}) => {
    const { pathname } = new URL(String(url), "https://portal.invalid")
    const method = (init.method ?? "GET").toUpperCase()
    calls.push({ path: pathname, method })
    if (pathname === "/portal/api/keys") return answer.keys()
    if (pathname === "/portal/api/me") return answer.profile()
    if (method === "DELETE" && pathname.startsWith("/portal/api/keys/")) return new Response(null, { status: 204 })
    return json({}, 404)
  })

  const rejected = vi.fn()
  const { createRoot } = await import("react-dom/client")
  const root = createRoot(container as unknown as HTMLElement)
  function SignedIn() {
    const session = useSessionReads(me, rejected)
    return createElement(SessionContext.Provider, { value: session }, createElement(KeysPage, { hash: "#keys", title: "Personal keys" }))
  }
  await act(async () => {
    root.render(createElement(I18nProvider, { children: createElement(SignedIn) }))
  })
  const settle = () => act(async () => { await new Promise((done) => setTimeout(done, 20)) })
  await settle()
  return {
    container,
    calls,
    rejected,
    answer,
    settle,
    unmount: async () => { await act(async () => root.unmount()) },
    text: () => container.textContent,
    alerts: () => container.all().filter((n) => n.getAttribute("role") === "alert"),
  }
}

afterEach(() => {
  vi.unstubAllGlobals()
})

it("keeps the loaded keys page and shows a retryable notice when a profile refresh fails temporarily", async () => {
  const ui = await mountKeys()
  expect(ui.text()).toContain("Laptop key")
  const profileCalls = () => ui.calls.filter((c) => c.path === "/portal/api/me").length
  const keyCalls = () => ui.calls.filter((c) => c.path === "/portal/api/keys").length
  expect(profileCalls()).toBe(0)
  expect(keyCalls()).toBe(1)

  // The profile read fails once while the keys read succeeds with a new row.
  ui.answer.profile = () => json({ error: "unavailable" }, 503)
  ui.answer.keys = () => json({ keys: [laptop, phone] })
  await ui.container.buttons("Refresh")[0].click()
  await ui.settle()

  expect(profileCalls()).toBe(1)
  expect(keyCalls()).toBe(2)
  expect(ui.text()).toContain("Laptop key")
  expect(ui.text()).toContain("Phone key")
  expect(ui.alerts().some((n) => n.textContent.includes("Refresh failed. Showing the last successful result."))).toBe(true)
  expect(ui.container.buttons("Try again")).toHaveLength(1)
  // Writes stay closed until the profile is verified again.
  expect(ui.container.buttons("Create key")).toHaveLength(0)
  const actions = () => ui.container.all().filter((n) => n.getAttribute("aria-label")?.includes("Actions for"))
  expect(actions()).toHaveLength(0)

  ui.answer.profile = () => json(me)
  await ui.container.buttons("Try again")[0].click()
  await ui.settle()
  expect(profileCalls()).toBe(2)
  expect(ui.alerts()).toHaveLength(0)
  expect(ui.text()).toContain("Laptop key")
  expect(ui.text()).toContain("Phone key")
  expect(ui.container.buttons("Create key").length).toBeGreaterThan(0)
  expect(actions().length).toBeGreaterThan(0)
  await ui.unmount()
})

it("hides the empty-state create action while the profile is unavailable and restores it after a retry", async () => {
  const ui = await mountKeys({ profile: () => json(me), keys: () => json({ keys: [] }) })
  expect(ui.container.buttons("Create key").length).toBeGreaterThan(0)
  ui.answer.profile = () => json({}, 503)
  await ui.container.buttons("Refresh")[0].click()
  await ui.settle()
  expect(ui.alerts().some((n) => n.textContent.includes("Refresh failed. Showing the last successful result."))).toBe(true)
  expect(ui.container.buttons("Create key")).toHaveLength(0)
  expect(ui.text()).toContain("No personal keys yet")
  ui.answer.profile = () => json(me)
  await ui.container.buttons("Try again")[0].click()
  await ui.settle()
  expect(ui.alerts()).toHaveLength(0)
  expect(ui.container.buttons("Create key").length).toBeGreaterThan(0)
  await ui.unmount()
})

it.each([401, 403] as const)("ends the session and drops the loaded keys on a %i profile refusal", async (status) => {
  const ui = await mountKeys()
  expect(ui.text()).toContain("Laptop key")
  ui.answer.profile = () => json({}, status)
  await ui.container.buttons("Refresh")[0].click()
  await ui.settle()
  expect(ui.rejected).toHaveBeenCalledWith(expect.objectContaining({ status }))
  expect(ui.text()).not.toContain("Laptop key")
  expect(ui.alerts().some((n) => n.textContent.includes(status === 401 ? "Your session expired" : "You don't have access"))).toBe(true)
  await ui.unmount()
})

it("moves focus to the deleted notice after revoking a key from the list", async () => {
  const ui = await mountKeys({ profile: () => json(me), keys: () => json({ keys: [laptop] }) })
  await ui.container.buttons("Actions for Laptop key")[0].click()
  const menuRevoke = ui.container.buttons("Revoke")[0]
  expect(menuRevoke).toBeDefined()
  ui.answer.keys = () => json({ keys: [] })
  await menuRevoke.click()
  const confirmRevoke = ui.container.buttons("Revoke")
  await confirmRevoke[confirmRevoke.length - 1].click()
  await ui.settle()
  expect(ui.text()).toContain("Key revoked.")
  const active = document.activeElement as unknown as HostNode
  expect(active.getAttribute("role")).toBe("status")
  expect(active.textContent).toBe("Key revoked.")
  await ui.unmount()
})
