import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { FlowSankey } from "./flow-sankey"
import { buildSankey, type FlowRow, type FlowStats } from "./overview-data"

let mobileView = true
vi.mock("@/hooks/use-mobile", () => ({ useIsMobile: () => mobileView }))

afterEach(() => {
  mobileView = true
  vi.unstubAllGlobals()
})

const sender = "Deleted service account · svc_0123456789abcdef0123456789abcdef"
const flow = (user: string, calls: number) => ({ user, group: "", client: "c", model: "m", connection: "p", outcome: "ok", calls, usd: calls }) as FlowRow
const model = buildSankey({ flows: [flow(sender, 1), flow("Bob", 2)], accounts: [{ id: "p", name: "Provider" }] } as unknown as FlowStats, [], "user", "calls",
  { other: "Other", noGroup: "None", unknownClient: "Unknown", adminGroup: "Admins" })

function draw(locale: string, measure: "calls" | "usd" = "calls") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, null, h(FlowSankey, { model, measure, outside: 0 })))
}

it("wraps a long sender on a phone, apart from a count that stays on one line", () => {
  const [, row, name, value] = draw("en").match(new RegExp(`<div class="([^"]*)"><span class="([^"]*)">${sender}</span><span class="([^"]*)">1 call</span>`))!
  expect(row.split(" ")).toContain("gap-3")
  expect(name.split(" ")).toEqual(expect.arrayContaining(["min-w-0", "wrap-anywhere"]))
  expect(value.split(" ")).toEqual(expect.arrayContaining(["shrink-0", "whitespace-nowrap"]))
})

it("opens exactly the tests that it counts", () => {
  const line = (count: number, locale = "en", outside = 5) => {
    vi.stubGlobal("localStorage", { getItem: () => locale })
    return renderToStaticMarkup(h(I18nProvider, null, h(FlowSankey, { model, measure: "calls", outside, tests: { count, from: "2026-12-01", to: "2026-12-24" } })))
  }
  expect(line(3)).toMatch(/<a [^>]*href="\/traces\?from=2026-12-01&amp;to=2026-12-24&amp;origin=test">View 3 administrator tests<\/a>/)
  expect(line(1)).toContain(">View 1 administrator test<")
  expect(line(1, "en", 2)).toContain("The request total includes 2 more, such as tool calls or administrator tests.")
  expect(line(1, "zh-CN", 2)).toContain("请求总数还包括其他 2 笔，例如工具调用或管理员测试。 <a ")
  expect(line(1, "zh-CN", 2)).toContain(">查看 1 笔管理员测试<")
  expect(line(0, "en", 1)).toContain("The request total includes 1 more,")
  expect(line(0, "zh-CN", 1)).toContain("请求总数还包括其他 1 笔")
  expect(line(0, "zh-CN", 1)).not.toContain("origin=test")
  expect(line(0, "en", 0)).not.toContain("The request total includes")
  expect(line(0)).not.toContain("origin=test")
})

it("counts running requests apart from those that were served", () => {
  const footer = (calls: number, locale = "en") => {
    vi.stubGlobal("localStorage", { getItem: () => locale })
    const running = buildSankey({ flows: [flow("Bob", 2), { ...flow("Bob", calls), outcome: "running" }], accounts: [{ id: "p", name: "Provider" }] } as unknown as FlowStats, [], "user", "calls",
      { other: "Other", noGroup: "None", unknownClient: "Unknown", adminGroup: "Admins" })
    expect([running.served, running.running, running.nodes[0].value]).toEqual([2, calls, 2])
    return renderToStaticMarkup(h(I18nProvider, null, h(FlowSankey, { model: running, measure: "calls", outside: 0, tests: { count: 0, from: "2026-12-01", to: "2026-12-24" } })))
  }
  expect(footer(3)).toMatch(/2 requests were served<.*>3 more are still running <a [^>]*href="\/traces\?status=pending&amp;type=model&amp;from=2026-12-01&amp;to=2026-12-24&amp;origin=all"/)
  expect(footer(1)).toContain(">1 more is still running ")
  expect(footer(3, "zh-CN")).toContain(">另有 3 次还在进行中 ")
  expect(draw("en")).not.toContain("still running")
})

it("counts one call and several, and leaves an amount of money alone", () => {
  expect(draw("en")).toContain(">2 calls<")
  expect(draw("en")).not.toContain("1 calls")
  expect(draw("zh-CN")).toContain(">1 次<")
  expect(draw("en", "usd")).not.toContain("call<")
})

it("exposes a single tab stop and group semantics on desktop", () => {
  mobileView = false
  const html = draw("en")
  expect(html.match(/tabindex="0"/g)).toHaveLength(1)
  expect(html).toContain('role="group"')
  expect(html).toContain('aria-label="Request route map"')
  expect(html).toContain("focus-visible:outline-ring")
  expect(html).not.toContain("focus:outline-hidden")
})

it("explains the red dots on failed nodes in both languages", () => {
  const failed = buildSankey({
    flows: [flow(sender, 1), { ...flow("Bob", 2), outcome: "error" }],
    accounts: [{ id: "p", name: "Provider" }],
  } as unknown as FlowStats, [], "user", "calls",
  { other: "Other", noGroup: "None", unknownClient: "Unknown", adminGroup: "Admins" })
  mobileView = false
  const show = (locale: string, data = failed) => {
    vi.stubGlobal("localStorage", { getItem: () => locale })
    return renderToStaticMarkup(h(I18nProvider, null, h(FlowSankey, { model: data, measure: "calls", outside: 0 })))
  }
  const html = show("en")
  expect(html).toContain('aria-label="Request routes legend"')
  expect(html).toContain("Failed requests")
  expect(html).toMatch(/aria-hidden="true" class="size-2\.5 shrink-0 rounded-full bg-destructive"/)
  expect(show("zh-CN")).toContain("失败请求")
  expect(show("en", model)).not.toContain("Failed requests")
})

// Minimal DOM host to exercise React desktop SVG interactions without jsdom.
class TestNode {
  children: TestNode[] = []
  parentNode: TestNode | null = null
  attrs = new Map<string, string>()
  listeners = new Map<string, Array<(event: unknown) => void>>()
  nodeValue: string | null = null
  nodeType: number
  tagName: string
  nodeName: string
  clientWidth = 0
  style = { setProperty() {} }
  constructor(tag: string, type = 1, value: string | null = null) {
    this.nodeType = type
    this.tagName = this.nodeName = tag.toUpperCase()
    this.nodeValue = value
  }
  get textContent(): string {
    return this.nodeValue ?? this.children.map((c) => c.textContent).join("")
  }
  set textContent(text: string) {
    this.children = []
    if (text !== "") this.appendChild(new TestNode("#text", 3, text))
  }
  get firstChild() { return this.children[0] ?? null }
  get ownerDocument() { return globalThis.document }
  get isConnected(): boolean { return this.tagName === "BODY" || !!this.parentNode?.isConnected }
  contains(node: TestNode | null): boolean {
    for (let cur: TestNode | null = node; cur; cur = cur.parentNode) if (cur === this) return true
    return false
  }
  appendChild(node: TestNode) { this.insertBefore(node, null) }
  insertBefore(node: TestNode, next: TestNode | null) {
    node.parentNode?.removeChild(node)
    node.parentNode = this
    this.children.splice(next ? this.children.indexOf(next) : this.children.length, 0, node)
  }
  removeChild(node: TestNode) {
    const idx = this.children.indexOf(node)
    if (idx >= 0) this.children.splice(idx, 1)
    node.parentNode = null
  }
  setAttribute(k: string, v: string) { this.attrs.set(k, String(v)) }
  setAttributeNS(_ns: string, k: string, v: string) { this.setAttribute(k, v) }
  removeAttribute(k: string) { this.attrs.delete(k) }
  getAttribute(k: string) { return this.attrs.get(k) ?? null }
  addEventListener(type: string, fn: (event: unknown) => void, capture?: boolean) {
    const key = type + !!capture
    this.listeners.set(key, [...(this.listeners.get(key) ?? []), fn])
  }
  removeEventListener(type: string, fn: (event: unknown) => void, capture?: boolean) {
    const key = type + !!capture
    this.listeners.set(key, (this.listeners.get(key) ?? []).filter((f) => f !== fn))
  }
  dispatchEvent() { return true }
  focus() { (globalThis.document as unknown as { activeElement: TestNode }).activeElement = this }
  findAll(pred: (n: TestNode) => boolean): TestNode[] {
    const out: TestNode[] = []
    if (pred(this)) out.push(this)
    for (const c of this.children) out.push(...c.findAll(pred))
    return out
  }
  async emit(type: string, fields: Record<string, unknown> = {}) {
    const event = { type, target: this, preventDefault() {}, stopPropagation() {}, ...fields }
    const chain: TestNode[] = [this]
    for (let cur = this.parentNode; cur; cur = cur.parentNode) chain.push(cur)
    await act(async () => {
      for (const capture of [true, false]) {
        for (const node of capture ? [...chain].reverse() : chain) {
          for (const fn of node.listeners.get(type + capture) ?? []) fn.call(node, event)
        }
      }
    })
  }
}

function chartHost(initialWidth = 800) {
  const body = new TestNode("body")
  const doc = Object.assign(new EventTarget(), {
    body,
    documentElement: { lang: "" },
    activeElement: body as TestNode,
    createElement: (tag: string) => new TestNode(tag),
    createElementNS: (_ns: string, tag: string) => new TestNode(tag),
    createTextNode: (text: string) => new TestNode("#text", 3, text),
    nodeType: 9,
  })
  const host = new TestNode("div")
  body.appendChild(host)
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", Object.assign(new EventTarget(), { document: doc, HTMLIFrameElement: class {}, setTimeout, clearTimeout }))
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  let target: TestNode | undefined
  let notify: (entries: { contentRect: { width: number } }[]) => void
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: typeof notify) { notify = callback }
    observe(node: TestNode) {
      target = node
      node.clientWidth = initialWidth
    }
    disconnect() { target = undefined }
  })
  const root = createRoot(host as unknown as HTMLElement)
  function resize(width: number) {
    if (target?.isConnected) notify([{ contentRect: { width } }])
  }
  return { body, host, root, resize }
}

it.each(["phone", "narrow container", "empty range"])("draws the route map at its measured width after the %s view", async (start) => {
  mobileView = start === "phone"
  const empty = start === "empty range"
  const { host, root, resize } = chartHost(empty ? 800 : 375)
  const render = (data: typeof model) => root.render(h(I18nProvider, null, h(FlowSankey, { model: data, measure: "calls", outside: 0 })))
  const widths = () => host.findAll((n) => n.tagName === "SVG").map((n) => n.getAttribute("width"))
  try {
    await act(async () => render(empty ? { ...model, nodes: [], links: [], rows: [], served: 0 } : model))
    expect(widths()).toEqual([])
    expect(host.textContent).toContain(empty ? "Nothing to show for this range" : sender)
    await act(async () => {
      mobileView = false
      if (!empty) resize(945.75)
      render(model)
    })
    expect(widths()).toEqual([empty ? "800" : "945"])
  } finally {
    await act(async () => root.unmount())
  }
})

it("supports desktop keyboard stepping, edge-aware callout, focus ring, and band selection", async () => {
  mobileView = false
  const { body, host, root } = chartHost()
  try {
    await act(async () => {
      root.render(h(I18nProvider, null, h(FlowSankey, { model, measure: "calls", outside: 0 })))
    })
    const plot = host.findAll((n) => n.getAttribute("role") === "group")[0]
    expect(plot).toBeDefined()
    expect(host.findAll((n) => n.getAttribute("tabindex") === "0")).toHaveLength(1)
    // Live region is mounted before any selection occurs.
    const live = host.findAll((n) => n.getAttribute("aria-live") === "polite")
    expect(live).toHaveLength(1)
    expect(live[0].getAttribute("aria-atomic")).toBe("true")
    expect(live[0].textContent).toBe("")

    // Keyboard focus selects node 0 with an SVG focus ring and live announcement.
    await plot.emit("focusin", { target: plot, relatedTarget: null })
    expect(host.findAll((n) => n.tagName === "RECT" && n.getAttribute("stroke") === "var(--ring)")).toHaveLength(1)
    const closeBtn = host.findAll((n) => n.getAttribute("aria-label") === "Close details")
    expect(closeBtn).toHaveLength(1)
    expect(closeBtn[0].getAttribute("class")).toContain("absolute top-0.5 right-0.5")
    expect(host.findAll((n) => (n.getAttribute("class") ?? "").includes("max-md:pr-11"))).toHaveLength(1)
    expect(host.findAll((n) => n.getAttribute("aria-live") === "polite")[0].textContent).not.toBe("")

    // Step with ArrowRight to column 2 (the Provider node) and verify left-edge callout.
    for (let i = 0; i < model.nodes.length; i++) {
      await plot.emit("keydown", { key: "ArrowRight" })
    }
    const callout = host.findAll((n) => (n.getAttribute("class") ?? "").includes("bg-popover"))[0]
    expect(callout.getAttribute("class")).toContain("left-2")

    // Tabbing out clears auto-selected keyboard callout and focus ring.
    await plot.emit("focusout", { target: plot, relatedTarget: body })
    expect(host.findAll((n) => (n.getAttribute("class") ?? "").includes("bg-popover"))).toHaveLength(0)
    expect(host.findAll((n) => n.tagName === "RECT" && n.getAttribute("stroke") === "var(--ring)")).toHaveLength(0)

    // Re-focus then Escape clears selection.
    await plot.emit("focusin", { target: plot, relatedTarget: null })
    await plot.emit("keydown", { key: "Escape" })
    expect(host.findAll((n) => (n.getAttribute("class") ?? "").includes("bg-popover"))).toHaveLength(0)

    // Clicking a flow band pins a source → target callout with the Close button.
    const bandGroup = host.findAll((n) => n.tagName === "G" && n.children.some((c) => c.tagName === "PATH"))[0]
    await bandGroup.emit("mouseover")
    await bandGroup.emit("click")
    const bandCallout = host.findAll((n) => (n.getAttribute("class") ?? "").includes("bg-popover"))[0]
    expect(bandCallout.textContent).toContain("→")
    expect(host.findAll((n) => n.getAttribute("aria-label") === "Close details")).toHaveLength(1)

    // Second tap/click on the same band dismisses even with stale synthesized hover.
    await bandGroup.emit("mouseover")
    await bandGroup.emit("click")
    expect(host.findAll((n) => (n.getAttribute("class") ?? "").includes("bg-popover"))).toHaveLength(0)
  } finally {
    await act(async () => root.unmount())
  }
})
