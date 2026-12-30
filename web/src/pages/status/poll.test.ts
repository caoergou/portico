import { act, createElement, useLayoutEffect } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"
import { SessionContext, useSessionReads } from "@/lib/portal"
import { PortalReads } from "@/lib/portal-reads"
import { heldEvents, useStatusEvents } from "./poll"

const snapshot = {
  as_of: "2026-12-12T12:00:00Z", truncated: false, alerts: [],
  events: [{ time: "2026-12-12T11:00:00Z", request_id: "first", model: "demo", kind: "failure", status: "error",
    pending: true, unbilled: false, cost: {}, attempts: [] }],
}
const empty = { ...snapshot, events: [] }
const headers = { "X-Tollarch-Request-Id": "failed" }
const tick = (ms = 30_000) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

class TestElement {
  nodeName = "DIV"
  role: string | null = null
  open = false
  inert = false
  children: TestElement[] = []
  constructor(values: Partial<TestElement> = {}) { Object.assign(this, values) }
  get childElementCount() { return this.children.length }
  /** The notice of a failure that the list does not have yet. */
  awaits = false
  matches(selector: string) {
    return (this.awaits && selector.includes("[data-awaits-list]")) || selector.includes(`[role="${this.role}"]`) ||
      (this.nodeName === "DIALOG" && this.open && selector.includes("dialog[open]"))
  }
  querySelector(selector: string): TestElement | undefined {
    for (const child of this.children) {
      const match = child.matches(selector) ? child : child.querySelector(selector)
      if (match) return match
    }
  }
  querySelectorAll(selector: string): TestElement[] {
    return this.children.flatMap(child => [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)])
  }
  replace(...addedNodes: (TestElement | { nodeType: 3 })[]) {
    const removedNodes = this.children
    this.children = addedNodes.filter(node => node instanceof TestElement)
    return { type: "childList", target: this, addedNodes, removedNodes }
  }
  attr(attributeName: "role" | "open" | "inert" | "data-awaits-list", value: string | boolean | null) {
    const key = attributeName === "data-awaits-list" ? "awaits" : attributeName
    const old = this[key]
    Object.assign(this, { [key]: value })
    const oldValue = typeof old === "string" ? old : old ? "" : null
    return { type: "attributes", target: this, attributeName, oldValue }
  }
}

type Change = ReturnType<TestElement["replace" | "attr"]>

async function mount(hidden = false, initialDenial?: number, children: TestElement[] = []) {
  vi.useFakeTimers()
  const body = new TestElement({ nodeName: "BODY", children })
  const sheet = new TestElement({ role: "dialog" })
  const query = vi.fn((selector: string) => body.querySelector(selector))
  const querySelectorAll = (selector: string) => body.querySelectorAll(selector)
  const doc = Object.assign(new EventTarget(), { hidden, body, querySelector: query, querySelectorAll })
  const disconnect = vi.fn()
  let observe!: (records: Change[]) => void
  let oldValues = false
  vi.stubGlobal("Element", TestElement)
  vi.stubGlobal("MutationObserver", class {
    constructor(callback: (records: Change[]) => void) { observe = callback }
    observe(target: TestElement, options: MutationObserverInit) {
      expect(target).toBe(body)
      expect(options).toMatchObject({
        childList: true, subtree: true, attributeFilter: expect.arrayContaining(["role", "open", "inert"]),
      })
      oldValues = !!options.attributeOldValue
    }
    disconnect = disconnect
  })
  const mutate = (...records: Change[]) => act(async () => {
    observe(oldValues ? records : records.map(r => ({ ...r, oldValue: null })))
  })
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", Object.assign(new EventTarget(), {
    document, location: new URL("https://portal.invalid"), HTMLIFrameElement: class {}, setTimeout, clearTimeout,
  }))
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  const send = vi.fn<typeof fetch>().mockImplementation(async () => Response.json(snapshot))
  vi.stubGlobal("fetch", send)
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })
  let result: ReturnType<typeof useStatusEvents>
  function Probe({ attempt }: { attempt: number }) {
    const answer = useStatusEvents(attempt)
    useLayoutEffect(() => { result = answer })
    return null
  }
  const render = (attempt: number, value: PortalReads | null = null) => act(async () => {
    root.render(createElement(SessionContext.Provider, { value }, createElement(Probe, { attempt })))
  })
  const reject = vi.fn()
  function Shell() {
    const value = useSessionReads({ principal: { user: "admin" } }, reject)
    return createElement(SessionContext.Provider, { value }, createElement(Probe, { attempt: 0 }))
  }
  if (initialDenial) {
    send.mockResolvedValueOnce(new Response(null, { status: initialDenial, headers }))
    await act(async () => { root.render(createElement(Shell)) })
  } else await render(0)
  return {
    send, render, reject, result: () => result, mutate, query, disconnect,
    unmount: () => act(async () => { root.render(null) }),
    hide: (value: boolean) => act(async () => { doc.hidden = value; doc.dispatchEvent(new Event("visibilitychange")) }),
    inert: (value: boolean) => mutate(body.attr("inert", value)),
    open: (value: boolean) => mutate(value ? body.replace(sheet) : body.replace()),
    delay() {
      let finish!: (response: Response) => void
      send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
      return (response: Response) => act(async () => { finish(response) })
    },
  }
}

it.each([401, 403])("notifies a newly mounted shell when its first events read returns HTTP %d", async status => {
  const { send, reject } = await mount(false, status)
  expect(send).toHaveBeenCalledOnce()
  expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status, requestId: "failed" }))
})

it("allows retry after an initial read stalls even if the transport ignores abort", async () => {
  const { send, result, delay, hide, render } = await mount(true)
  const finish = delay()
  await hide(false)
  await tick(15_000)
  expect(send.mock.calls[0][1]?.signal?.aborted).toBe(true)
  expect(result()).toMatchObject({ attempt: 0, state: "error", requestId: "", snapshot: undefined })
  await render(1)
  await finish(Response.json(empty))
  expect(result()).toMatchObject({ attempt: 1, state: "ready", snapshot })
  expect(send).toHaveBeenCalledTimes(2)
})

it("expires an unanswered manual refresh without allowing it or the superseded poll to overwrite recovery", async () => {
  const { send, result, delay, render } = await mount()
  const auto = delay()
  await tick()
  const manual = delay()
  await render(1)
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  await tick(15_000)
  expect(send.mock.calls[2][1]?.signal?.aborted).toBe(true)
  expect(result()).toMatchObject({ attempt: 1, state: "error", snapshot })
  send.mockResolvedValueOnce(Response.json(empty))
  await tick()
  await manual(Response.json(snapshot))
  await auto(new Response(null, { status: 403 }))
  expect(result()).toMatchObject({ attempt: 1, state: "ready", snapshot: empty })
  expect(send).toHaveBeenCalledTimes(4)
})

it("recovers polling after a stalled background read and clears deadlines when leaving", async () => {
  const { send, result, delay } = await mount()
  const finish = delay()
  await tick()
  await tick(120_000)
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  expect(result()).toMatchObject({ state: "error", snapshot })
  await tick()
  await finish(Response.json(empty))
  expect(result()).toMatchObject({ state: "ready", snapshot })
  delay()
  await tick()
  window.dispatchEvent(new Event("pagehide"))
  expect(send.mock.calls[3][1]?.signal?.aborted).toBe(true)
  expect(vi.getTimerCount()).toBe(0)
})

it("polls only events 30 seconds after settlement, with no overlap or loading gap", async () => {
  const { send, result, delay } = await mount()
  expect(send.mock.calls[0][0]).toBe("https://portal.invalid/admin/api/stats/events")
  const finish = delay()
  await tick(29_999)
  expect(send).toHaveBeenCalledOnce()
  await tick(1)
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(2)
  expect(result()?.snapshot).toEqual(snapshot)
  await finish(Response.json(empty))
  expect(result()?.snapshot).toEqual(empty)
  await tick()
  expect(send).toHaveBeenCalledTimes(3)
})

it("ignores 100 batches of unrelated list updates without searching the document or changing the poll", async () => {
  const row = () => new TestElement({ nodeName: "LI", children: [new TestElement()] })
  const list = new TestElement({ children: [row()] })
  const details = new TestElement({ nodeName: "DETAILS" })
  const message = new TestElement()
  const { send, mutate, query } = await mount(false, undefined, [list, details, message])
  await tick(15_000)
  query.mockClear()
  for (let i = 0; i < 100; i++) {
    const even = i % 2 === 0
    await mutate(
      list.replace(row()), list.attr("inert", even), details.attr("open", even),
      message.replace({ nodeType: 3 }), message.attr("role", even ? "alert" : "status"),
    )
  }
  expect(send).toHaveBeenCalledOnce()
  expect(query.mock.calls.length).toBe(0)
  await tick(15_000)
  expect(send).toHaveBeenCalledTimes(2)
})

it("resumes the first read immediately after a wrapped sheet closes and waits for the last dialog on later polls", async () => {
  const sheet = new TestElement({ children: [new TestElement({ role: "dialog" })] })
  const host = new TestElement({ children: [sheet] })
  const alert = new TestElement({ role: "alert" })
  const { send, delay, mutate, query } = await mount(false, undefined, [host, alert])
  await tick(60_000)
  expect(send).not.toHaveBeenCalled()
  await mutate(host.replace())
  expect(send).toHaveBeenCalledOnce()
  delay()
  await tick()
  await mutate(host.replace(sheet))
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  query.mockClear()
  await mutate(alert.attr("role", "alertdialog"), host.replace())
  expect(query).toHaveBeenCalledOnce()
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(2)
  await mutate(alert.attr("role", "alert"))
  await tick(29_999)
  expect(send).toHaveBeenCalledTimes(2)
  await tick(1)
  expect(send).toHaveBeenCalledTimes(3)
})

it.each(["dialog", "alertdialog", "native"])("cancels and resumes on %s attribute changes in place", async kind => {
  const native = kind === "native"
  const dialog = new TestElement({ nodeName: native ? "DIALOG" : "DIV" })
  const { send, delay, mutate } = await mount(false, undefined, [dialog])
  const open = (value: boolean) => mutate(native ? dialog.attr("open", value) : dialog.attr("role", value ? kind : null))
  delay()
  await tick()
  await open(true)
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(2)
  await open(false)
  await tick()
  expect(send).toHaveBeenCalledTimes(3)
})

it("cancels during body verification and disconnects on unmount", async () => {
  const { send, delay, inert, unmount, disconnect } = await mount()
  delay()
  await tick()
  await inert(true)
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  await tick(60_000)
  expect(send).toHaveBeenCalledTimes(2)
  await inert(false)
  delay()
  await tick()
  await unmount()
  expect(send.mock.calls[2][1]?.signal?.aborted).toBe(true)
  expect(disconnect).toHaveBeenCalledOnce()
  expect(vi.getTimerCount()).toBe(0)
})

it("waits for a visible, verified tab, then cancels across dialog and visibility changes", async () => {
  const { send, hide, open, inert, delay, result } = await mount(true)
  await inert(true)
  await hide(false)
  await tick(60_000)
  expect(send).not.toHaveBeenCalled()
  await inert(false)
  for (const pause of [open, hide]) {
    send.mockClear()
    const finish = delay()
    await tick()
    const signal = send.mock.calls[0][1]?.signal
    await pause(true)
    expect(signal?.aborted).toBe(true)
    await tick(90_000)
    expect(send).toHaveBeenCalledOnce()
    await pause(false)
    await finish(Response.json(empty))
    expect(result()?.snapshot).toEqual(snapshot)
    await tick()
    expect(send).toHaveBeenCalledTimes(2)
  }
})

it("lets manual refresh supersede an automatic read, and ignores receipts after leaving", async () => {
  const { send, delay, result, render } = await mount()
  const late = delay()
  await tick()
  send.mockResolvedValueOnce(Response.json(empty))
  await render(1)
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  await late(Response.json(snapshot))
  expect(result()?.snapshot).toEqual(empty)
  const last = delay()
  await tick()
  window.dispatchEvent(new Event("pagehide"))
  expect(send.mock.calls[3][1]?.signal?.aborted).toBe(true)
  await last(Response.json(snapshot))
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(4)
  expect(result()?.snapshot).toEqual(empty)
})

it("retries an initial offline error without displaying an empty state or the transport message", async () => {
  const { send, hide, result, render } = await mount(true)
  send.mockRejectedValueOnce(new Error("private details"))
  await hide(false)
  expect(result()).toEqual({ session: null, attempt: 0, state: "error", requestId: "", snapshot: undefined })
  await render(1)
  expect(result()).toMatchObject({ state: "ready", snapshot })
  expect(send).toHaveBeenCalledTimes(2)
})

it("retains a known snapshot on transient or malformed replies, clears the error on retry and never shares across sessions", async () => {
  const { send, result, render, delay } = await mount()
  for (const invalid of [new Response(null, { status: 503, headers }), Response.json({ ...snapshot, alerts: null }, { headers }),
    Response.json({ ...snapshot, health_verdict: { state: "healthy" } }, { headers })]) {
    send.mockResolvedValueOnce(invalid)
    await tick()
    expect(result()).toMatchObject({ snapshot, requestId: "failed" })
  }
  await render(1)
  expect(result()).toMatchObject({ state: "ready", snapshot })
  expect(result()).not.toHaveProperty("requestId")
  const finish = delay()
  await render(1, new PortalReads(vi.fn(), {}))
  expect(result()).toBeUndefined()
  await finish(Response.json(empty))
  expect(result()?.snapshot).toEqual(empty)
})

it.each([401, 403])("clears stale status on HTTP %d and stops polling", async status => {
  const { send, result, open } = await mount()
  send.mockResolvedValueOnce(new Response(null, { status, headers }))
  await tick()
  expect(result()?.snapshot).toBeUndefined()
  expect(result()).toMatchObject({ state: "error", requestId: "failed" })
  await open(false)
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(2)
})

it("keeps reading behind a panel that waits for its failure, and holds still again behind any other", async () => {
  const { send, mutate, open } = await mount()
  const body = document.body as unknown as TestElement
  const waiting = new TestElement({ role: "dialog", children: [new TestElement({ awaits: true })] })
  await mutate(body.replace(waiting))
  await tick()
  expect(send).toHaveBeenCalledTimes(2)
  await tick()
  expect(send).toHaveBeenCalledTimes(3)
  await open(false)
  await open(true)
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(3)
})

it("holds still while any stacked dialog is not waiting for its failure", async () => {
  const { send, delay, mutate } = await mount()
  const body = document.body as unknown as TestElement
  const waiting = new TestElement({ role: "dialog", children: [new TestElement({ awaits: true })] })
  const commands = new TestElement({ role: "dialog" })
  await mutate(body.replace(waiting))
  delay()
  await tick()
  await mutate(body.replace(waiting, commands))
  expect(send.mock.calls[1][1]?.signal?.aborted).toBe(true)
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(2)
  await mutate(body.replace(waiting))
  await tick()
  expect(send).toHaveBeenCalledTimes(3)
})

it.each(["node", "attribute"])("reads again when an open panel moves to a missing failure by a %s change", async kind => {
  const content = new TestElement()
  const sheet = new TestElement({ role: "dialog", children: [content] })
  const { send, mutate, result } = await mount()
  const body = document.body as unknown as TestElement
  const show = (missing: boolean) => mutate(kind === "attribute"
    ? content.attr("data-awaits-list", missing)
    : sheet.replace(new TestElement({ children: [new TestElement({ awaits: missing })] })))
  await mutate(body.replace(sheet))
  const found = result()!.snapshot!.events
  expect(heldEvents(undefined, found, "first")).toBe(found)
  await tick(90_000)
  expect(send).toHaveBeenCalledOnce()
  // The list of the failure before is let go, so the panel waits for the new one.
  expect(heldEvents(found, found, "next")).toBeUndefined()
  await show(true)
  send.mockResolvedValueOnce(Response.json({ ...snapshot, events: [{ ...snapshot.events[0], request_id: "next" }] }))
  await tick()
  expect(send).toHaveBeenCalledTimes(2)
  const later = result()!.snapshot!.events
  expect(heldEvents(undefined, later, "next")).toBe(later)
  await show(false)
  await tick(90_000)
  expect(send).toHaveBeenCalledTimes(2)
})

it("holds the list of a found failure, and takes the first list that has a linked one", () => {
  const [first] = snapshot.events as Parameters<typeof heldEvents>[1]
  const before = [first]
  const later = [{ ...first, request_id: "linked" }, first]
  expect(heldEvents(undefined, before, "")).toBeUndefined()
  expect(heldEvents(undefined, before, "linked")).toBeUndefined()
  expect(heldEvents(undefined, later, "linked")).toBe(later)
  expect(heldEvents(before, later, "first")).toBe(before)
  expect(heldEvents(before, later, "linked")).toBe(later)
  expect(heldEvents(later, before, "linked")).toBe(later)
  expect(heldEvents(later, before, "")).toBeUndefined()
})
