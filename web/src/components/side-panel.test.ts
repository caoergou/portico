import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"
import { App } from "../App"
import { sameAddress, usePanelAddress } from "./side-panel"

vi.mock("@/i18n", async (original) => ({ ...await original<object>(), useI18n: () => ({ t: (key: string) => key, locale: "en" }) }))
vi.mock("@/lib/session", async (original) => ({
  ...await original<object>(),
  loadSession: async () => ({ state: { kind: "signin", next: "/" }, replace: null }),
}))
vi.mock("../pages/signin", () => ({ default: () => null }))

const origin = "https://portal.invalid"
const here = origin + "/settings?tab=proxies&proxy=a"

it("reads parameters in another order as the same address", () => {
  expect(sameAddress(here, origin + "/settings?proxy=a&tab=proxies")).toBe(true)
  for (const other of ["/settings?tab=proxies&proxy=b", "/settings?tab=proxies", "/settings?tab=proxies&proxy=a&proxy=a",
    "/models?tab=proxies&proxy=a", "/settings?tab=proxies&proxy=a#x"]) {
    expect(sameAddress(here, origin + other), other).toBe(false)
  }
  // The order of a repeated parameter still counts.
  expect(sameAddress(origin + "/x?a=1&a=2", origin + "/x?a=2&a=1")).toBe(false)
})

it("asks about unsaved edits only before a step that changes the address", async () => {
  const location = new URL(here)
  const win = Object.assign(new EventTarget(), {
    location, history: { state: { panelField: "proxy" } }, document: {}, HTMLIFrameElement: class {},
  })
  vi.stubGlobal("window", win)
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: new EventTarget() }) as unknown as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  })
  const ask = vi.fn()
  function Probe() {
    usePanelAddress("proxy", { ask })
    return null
  }
  await act(async () => root.render(createElement(Probe)))
  const asks = (to: string) => !win.dispatchEvent(new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to, go: vi.fn() } }))
  expect(asks("/settings?proxy=a&tab=proxies")).toBe(false)
  // Back and Forward have changed the address already.
  location.search = "?proxy=a&tab=proxies"
  expect(win.dispatchEvent(new Event("tollarch:before-popstate", { cancelable: true }))).toBe(true)
  expect(ask).not.toHaveBeenCalled()
  expect(asks("/settings?proxy=b&tab=proxies")).toBe(true)
  expect(ask).toHaveBeenCalledOnce()
})

it("keeps the history entry when the shell is sent to the address it is at", async () => {
  const history = { state: { panelField: "proxy" }, pushState: vi.fn(), replaceState: vi.fn() }
  const listen = vi.fn()
  class Anchor {
    href: URL
    origin = origin
    target = ""
    constructor(to: string) { this.href = new URL(to, origin) }
    get pathname() { return this.href.pathname }
    get search() { return this.href.search }
    get hash() { return this.href.hash }
    closest() { return this }
    hasAttribute() { return false }
  }
  vi.stubGlobal("Element", Anchor)
  vi.stubGlobal("HTMLAnchorElement", Anchor)
  const doc = Object.assign(new EventTarget(), { title: "", addEventListener: listen })
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", Object.assign(new EventTarget(), {
    location: new URL(here), history, document: doc, HTMLIFrameElement: class {},
  }))
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  // The shell draws its placeholder first, so the root needs elements.
  const element = (): object => Object.assign(new EventTarget(), {
    nodeType: 1, nodeName: "DIV", tagName: "DIV", ownerDocument: Object.assign(new EventTarget(), { createElement: element }), style: {},
    setAttribute() {}, appendChild() {}, insertBefore() {}, removeChild() {},
  })
  const root = createRoot(element() as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  })
  await act(async () => root.render(createElement(App)))
  const onClick = listen.mock.calls.findLast(([type]) => type === "click")![1]
  const click = (to: string) => act(async () => {
    onClick({ button: 0, target: new Anchor(to), defaultPrevented: false, preventDefault: vi.fn() })
  })
  await click("/settings?proxy=a&tab=proxies")
  expect(history.pushState).not.toHaveBeenCalled()
  expect(history.replaceState).not.toHaveBeenCalled()
  await click("/settings?proxy=b&tab=proxies")
  expect(history.pushState).toHaveBeenCalledExactlyOnceWith(null, "", "/settings?proxy=b&tab=proxies")
})
