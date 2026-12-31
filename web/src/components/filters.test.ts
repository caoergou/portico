import { act, cloneElement, createContext, createElement as h, isValidElement, useContext, type ReactElement, type ReactNode } from "react"
import { afterEach, describe, expect, it, vi } from "vitest"

import { ListFilters, type FilterField } from "@/components/filters"
import { I18nProvider } from "@/i18n"

// Radix checks for a DOM at module load, before the test host is installed.
vi.hoisted(() => {
  vi.stubGlobal("window", { document: { createElement: () => {} } })
})
vi.unstubAllGlobals()

type CloseFocus = (event: { defaultPrevented: boolean; preventDefault(): void }) => void

const sheet = vi.hoisted(() => ({
  closeAutoFocus: undefined as CloseFocus | undefined,
  openAutoFocus: undefined as ((event: unknown) => void) | undefined,
  onOpenChange: undefined as ((open: boolean) => void) | undefined,
}))

const SheetCtx = createContext<{ open?: boolean; onOpenChange?: (open: boolean) => void }>({})

vi.mock("@/components/ui/sheet", () => ({
  Sheet: ({ open, onOpenChange, children }: { open?: boolean; onOpenChange?: (open: boolean) => void; children?: ReactNode }) => {
    sheet.onOpenChange = onOpenChange
    return h(SheetCtx.Provider, { value: { open, onOpenChange } }, children)
  },
  SheetTrigger: ({ asChild, children, ...rest }: { asChild?: boolean; children?: ReactNode } & Record<string, unknown>) => {
    const ctx = useContext(SheetCtx)
    if (asChild && isValidElement(children)) {
      const child = children as ReactElement<{ onClick?: (event: unknown) => void }>
      return cloneElement(child, {
        ...rest,
        onClick: (event: unknown) => {
          child.props.onClick?.(event)
          ctx.onOpenChange?.(true)
        },
      })
    }
    return h("button", { type: "button", ...rest, onClick: () => ctx.onOpenChange?.(true) }, children)
  },
  SheetContent: ({ children, onOpenAutoFocus, onCloseAutoFocus }: {
    children?: ReactNode
    onOpenAutoFocus?: (event: unknown) => void
    onCloseAutoFocus?: CloseFocus
  }) => {
    const ctx = useContext(SheetCtx)
    sheet.openAutoFocus = onOpenAutoFocus
    sheet.closeAutoFocus = onCloseAutoFocus
    return ctx.open ? h("div", { "data-sheet-content": "" }, children) : null
  },
  SheetHeader: ({ children }: { children?: ReactNode }) => h("div", null, children),
  SheetFooter: ({ children }: { children?: ReactNode }) => h("div", null, children),
  SheetTitle: ({ children }: { children?: ReactNode }) => h("h2", null, children),
}))

vi.mock("@/components/ui/popover", async () => {
  const React = await import("react")
  const pass = ({ children }: { children?: ReactNode }) => React.createElement(React.Fragment, null, children)
  return { Popover: pass, PopoverAnchor: pass, PopoverTrigger: pass, PopoverContent: pass }
})

vi.mock("@/components/ui/toggle-group", async () => {
  const React = await import("react")
  const pass = ({ children }: { children?: ReactNode }) => React.createElement("div", null, children)
  return { ToggleGroup: pass, ToggleGroupItem: pass }
})

let phone = true
const mediaListeners = new Set<() => void>()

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
  _value?: string
  _checked = false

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
  set disabled(v: boolean) { if (v) this.attrs.set("disabled", ""); else this.attrs.delete("disabled") }
  get value() { return this._value ?? this.attrs.get("value") ?? "" }
  set value(v: string) { this._value = String(v) }
  get checked() { return !!this._checked }
  set checked(v: boolean) { this._checked = !!v }
  get type() { return this.attrs.get("type") ?? (this.tagName === "INPUT" ? "text" : "") }
  set type(v: string) { this.setAttribute("type", v) }
  get className() { return this.getAttribute("class") ?? "" }
  set className(v: string) { this.setAttribute("class", v) }
  /** An element is not focusable while CSS hides it or an ancestor, as in a browser. */
  hiddenByLayout(): boolean {
    if (this.attrs.has("hidden")) return true
    const classes = (this.getAttribute("class") ?? "").split(/\s+/)
    if (!phone && classes.includes("md:hidden")) return true
    if (phone && classes.includes("max-md:hidden")) return true
    return this.parentNode?.hiddenByLayout() ?? false
  }
  getClientRects() { return this.hiddenByLayout() ? [] : [{ width: 8, height: 8 }] }
  focus() {
    if (this.hiddenByLayout()) return
    Object.assign(globalThis.document, { activeElement: this })
  }
  matches() { return false }
  closest(selector: string): HostNode | null {
    if (selector !== '[role="dialog"]') return null
    if (this.getAttribute("role") === "dialog") return this
    return this.parentNode?.closest(selector) ?? null
  }
  querySelector(selector: string): HostNode | null {
    if (selector === "button") return this.all().slice(1).find((n) => n.tagName === "BUTTON") ?? null
    if (selector === "input:checked, input:not(:disabled)") return this.all().find((n) => n.tagName === "INPUT" && !n.disabled) ?? null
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
    const active = (globalThis.document as unknown as { activeElement?: HostNode }).activeElement
    if (active && node.all().includes(active)) {
      Object.assign(globalThis.document, { activeElement: (globalThis.document as unknown as { body: HostNode }).body })
    }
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
    const ev = { type, detail, target: this, currentTarget: this, defaultPrevented: false, preventDefault() { this.defaultPrevented = true }, stopPropagation() {} }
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
  all(): HostNode[] { return [this, ...this.children.flatMap((c) => c.all())] }
}

const active = () => (globalThis.document as unknown as { activeElement: HostNode }).activeElement
const bodyNode = () => (globalThis.document as unknown as { body: HostNode }).body

async function resize(isPhone: boolean) {
  phone = isPhone
  await act(async () => {
    for (const listener of [...mediaListeners]) listener()
  })
}

const media = {
  get matches() { return phone },
  addEventListener: (_type: string, fn: () => void) => { mediaListeners.add(fn) },
  removeEventListener: (_type: string, fn: () => void) => { mediaListeners.delete(fn) },
}

async function mountFilters(fields: readonly FilterField[], extra: Partial<React.ComponentProps<typeof ListFilters>> = {}) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("localStorage", { getItem: () => "en", setItem() {}, removeItem() {} })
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
    location: new URL("https://portal.invalid/usage"),
    navigator: { languages: ["en-US"] },
    HTMLIFrameElement: class {},
    HTMLSelectElement: HostNode,
    getComputedStyle: () => ({ animationName: "none" }),
    matchMedia: () => media,
    setTimeout,
    clearTimeout,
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

  const { createRoot } = await import("react-dom/client")
  const root = createRoot(container as unknown as HTMLElement)
  const render = async (next: readonly FilterField[], props: Partial<React.ComponentProps<typeof ListFilters>> = extra) => {
    await act(async () => {
      root.render(h(I18nProvider, null, h(ListFilters, { fields: next, change: vi.fn(), clear: vi.fn(), ...props })))
    })
  }
  await render(fields)
  return {
    container,
    render,
    unmount: async () => { await act(async () => root.unmount()) },
  }
}

const sheetContent = (container: HostNode) => container.all().find((n) => n.getAttribute("data-sheet-content") !== null)
const filterTrigger = (container: HostNode) => container.all().find((n) => n.getAttribute("data-filter-sheet") !== null)
const chipButton = (container: HostNode, id: string) => container.all().find((n) => n.getAttribute("data-filter") === id)

/** Emulates Radix Dialog: after the sheet closes, focus returns to the trigger unless the callback prevents it. */
function finishClose(container: HostNode) {
  const trigger = filterTrigger(container)
  const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true } }
  sheet.closeAutoFocus?.(event)
  const prevented = event.defaultPrevented
  if (!prevented) {
    event.preventDefault()
    trigger?.focus()
  }
  return { prevented }
}

const failed: FilterField = { id: "failed", label: "Unsuccessful", kind: "flag", on: "Unsuccessful", value: "1" }

afterEach(() => {
  phone = true
  mediaListeners.clear()
  sheet.closeAutoFocus = undefined
  sheet.openAutoFocus = undefined
  sheet.onOpenChange = undefined
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe("the phone filter sheet", () => {
  it("moves the focus to a visible filter chip when the window grows to desktop while the sheet is open", async () => {
    const ui = await mountFilters([failed])
    const trigger = filterTrigger(ui.container)!
    await trigger.click()
    expect(sheetContent(ui.container)).toBeDefined()
    // Opening still leaves focus handling to the sheet itself.
    expect(sheet.openAutoFocus).toBeUndefined()
    const field = sheetContent(ui.container)!.all().find((n) => n.tagName === "SELECT")!
    field.focus()
    expect(active() === field).toBe(true)

    await resize(false)
    expect(sheetContent(ui.container)).toBeUndefined()
    expect(active() === bodyNode()).toBe(true)

    const event = finishClose(ui.container)
    const chip = chipButton(ui.container, "failed")!
    expect(event.prevented).toBe(true)
    expect(active() === chip).toBe(true)
    expect(active() !== trigger).toBe(true)
    expect(active() !== bodyNode()).toBe(true)
    await ui.unmount()
  })

  it("still returns the focus to the visible sheet trigger when a phone sheet closes normally", async () => {
    const ui = await mountFilters([failed])
    const trigger = filterTrigger(ui.container)!
    await trigger.click()
    expect(sheetContent(ui.container)).toBeDefined()
    const field = sheetContent(ui.container)!.all().find((n) => n.tagName === "SELECT")!
    field.focus()
    await act(async () => { sheet.onOpenChange?.(false) })
    expect(sheetContent(ui.container)).toBeUndefined()
    expect(active() === bodyNode()).toBe(true)

    const event = finishClose(ui.container)
    expect(event.prevented).toBe(false)
    expect(active() === trigger).toBe(true)
    await ui.unmount()
  })

  it("moves the focus to the chips when the trigger is hidden by CSS as the sheet closes", async () => {
    const ui = await mountFilters([failed])
    await filterTrigger(ui.container)!.click()
    const field = sheetContent(ui.container)!.all().find((n) => n.tagName === "SELECT")!
    field.focus()
    const trigger = filterTrigger(ui.container)!
    trigger.setAttribute("hidden", "")
    await act(async () => { sheet.onOpenChange?.(false) })
    expect(sheetContent(ui.container)).toBeUndefined()
    expect(active() === bodyNode()).toBe(true)

    const event = finishClose(ui.container)
    expect(event.prevented).toBe(true)
    expect(active() === chipButton(ui.container, "failed")).toBe(true)
    await ui.unmount()
  })

  it("moves the focus to the bar when the last filter unmounts the trigger while the sheet is open", async () => {
    const period = h("button", { type: "button", "data-period": "" }, "7 days")
    const ui = await mountFilters([failed], { period })
    await filterTrigger(ui.container)!.click()
    const field = sheetContent(ui.container)!.all().find((n) => n.tagName === "SELECT")!
    field.focus()
    await ui.render([], { period })
    expect(sheetContent(ui.container)).toBeUndefined()
    expect(filterTrigger(ui.container)).toBeUndefined()
    expect(active() === bodyNode()).toBe(true)

    const event = finishClose(ui.container)
    expect(event.prevented).toBe(true)
    expect(active() === ui.container.all().find((n) => n.getAttribute("data-period") !== null)).toBe(true)
    await ui.unmount()
  })
})
