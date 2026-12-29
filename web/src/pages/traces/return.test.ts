import { act, createElement, StrictMode, useEffect } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"
import { useTraceReturn } from "../traces"

function mount() {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", new EventTarget())
  const history = { state: { traceScroll: 1399, traceList: "page=2" } as object | null }
  vi.stubGlobal("window", { document, history, HTMLIFrameElement: class {}, setTimeout, clearTimeout })
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  })
  const row = (requestId: string) => ({
    dataset: { requestId }, focus: vi.fn(), scrollIntoView: vi.fn(),
    getBoundingClientRect: () => ({ top: 250, bottom: 270 }),
  })
  const first = row("req-75"), last = row("req+76/1")
  const scrollTo = vi.fn()
  const scroller = { current: {
    scrollTo, querySelectorAll: () => [first, last],
    getBoundingClientRect: () => ({ top: 0, bottom: 700 }),
    querySelector: () => ({ getBoundingClientRect: () => ({ bottom: 80 }) }),
  } as unknown as HTMLDivElement }
  let actions: ReturnType<typeof useTraceReturn>
  function Probe({ id, listed, ready }: { id: string; listed: string; ready: boolean }) {
    const result = useTraceReturn(id, listed, ready, scroller)
    useEffect(() => { actions = result })
    return null
  }
  return {
    scrollTo, first, last, history, remember: () => actions.remember(), restore: () => actions.restore(),
    render: (id: string, ready: boolean, listed = "page=2") => act(async () => {
      root.render(createElement(StrictMode, null, createElement(Probe, { id, listed, ready })))
    }),
  }
}

it("keeps the detail entry's offset when the list resolves during Back", async () => {
  const { render, scrollTo, history, first } = mount()
  await render("req-75", false)
  // The browser has switched entries but React still has the detail address.
  history.state = null
  await render("req-75", true)
  await render("", true)
  expect(scrollTo).toHaveBeenCalledWith({ top: 1399 })
  expect(first.focus).toHaveBeenCalledWith({ preventScroll: true })
  expect(first.scrollIntoView).not.toHaveBeenCalled()
})

it("waits for rows after reload and returns once to the last request viewed", async () => {
  const { render, scrollTo, history, first, last, restore } = mount()
  await render("req-75", false)
  await render("req+76/1", false)
  history.state = null
  await render("", false)
  expect(scrollTo).not.toHaveBeenCalled()
  await render("", true)
  await render("", false)
  await render("", true)
  expect(scrollTo).toHaveBeenCalledTimes(1)
  expect(last.focus).toHaveBeenCalledTimes(1)
  restore()
  expect(last.focus).toHaveBeenCalledTimes(2)
  expect(first.focus).not.toHaveBeenCalled()
})

it("does not restore a different list or carry an offset into a direct link", async () => {
  const { render, scrollTo, history, first } = mount()
  await render("req-75", true)
  history.state = null
  await render("", false, "q=other")
  await render("", true)
  await render("req-75", true)
  await render("", true)
  expect(scrollTo).not.toHaveBeenCalled()
  expect(first.focus).not.toHaveBeenCalled()
})

it.each([
  { control: "search field", closest: () => null },
  { control: "filter dialog", closest: (selector: string) => selector === '[role="dialog"]' ? {} : null },
])("keeps focus in a $control the operator used while waiting", async ({ closest }) => {
  const { render, scrollTo, history, first } = mount()
  await render("req-75", false)
  history.state = null
  await render("", false)
  Object.assign(document, { activeElement: { closest } })
  await render("", true)
  expect(scrollTo).not.toHaveBeenCalled()
  expect(first.focus).not.toHaveBeenCalled()
})

it("returns to the last request even when a refresh kept the original opener mounted", async () => {
  const { render, history, first, last, remember, restore } = mount()
  await render("", false)
  Object.assign(document, { activeElement: { ...first, closest: () => null } })
  remember()
  await render("req-75", false)
  await render("req+76/1", false)
  history.state = null
  await render("", false)
  restore()
  expect(first.focus).toHaveBeenCalledOnce()
  await render("", true)
  expect(last.focus).toHaveBeenCalledWith({ preventScroll: true })
})

it("returns to the live search field when Enter opened an exact request ID", async () => {
  const { render, history, first, remember, restore } = mount()
  const search = { isConnected: true, matches: () => true, focus: vi.fn() }
  await render("", true)
  Object.assign(document, { activeElement: search })
  remember()
  await render("req-75", true)
  history.state = null
  await render("", true)
  restore()
  expect(search.focus).toHaveBeenCalledOnce()
  expect(first.focus).not.toHaveBeenCalled()
})

it.each([20, 710])("reveals the last request when its link at %i is outside the visible list", async top => {
  const { render, history, last } = mount()
  last.getBoundingClientRect = () => ({ top, bottom: top + 20 })
  await render("req-75", true)
  await render("req+76/1", true)
  history.state = null
  await render("", true)
  expect(last.scrollIntoView).toHaveBeenCalledOnce()
  expect(last.focus).toHaveBeenCalledWith({ preventScroll: true })
})
