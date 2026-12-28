import { act, createElement, StrictMode, useEffect, useRef } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"

import { SessionContext } from "@/lib/portal"
import { useRecent } from "../traces"

const list = "/admin/api/audit?limit=50"
const result = (matched: number) => Response.json({
  rows: [], matched, summary: { calls: matched, failed: 0, unknown: 0, buckets: [] }, choices: { models: [], accounts: [] },
})

function mount(...session: undefined[]) {
  // Exercise real React effects without rendering any DOM children.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", new EventTarget())
  vi.stubGlobal("window", { document, location: new URL("https://portal.invalid"), HTMLIFrameElement: class {}, setTimeout, clearTimeout })
  const send = vi.fn<typeof fetch>(async () => result(1))
  vi.stubGlobal("fetch", send)
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })
  let latest: ReturnType<typeof useRecent>
  function Probe({ path, paused, sessions, implicitRange }: { path: string | null; paused: boolean; sessions: boolean; implicitRange: boolean }) {
    const recent = useRecent(path, paused, useRef(null), sessions, implicitRange)
    useEffect(() => { latest = recent })
    return null
  }
  return {
    send,
    current: () => latest,
    render: (path: string | null, paused = false, sessions = false, implicitRange = false) => act(async () => {
      const probe = createElement(Probe, { path, paused, sessions, implicitRange })
      root.render(createElement(StrictMode, null, session.length ? createElement(SessionContext.Provider, { value: session[0] as never }, probe) : probe))
    }),
    tick: (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) }),
  }
}

it("loads once on entry without waiting and debounces only filter edits", async () => {
  const { render, current, send, tick } = mount()
  await render(list)
  expect(send).toHaveBeenCalledTimes(1)
  await render(list + "&user=a")
  expect(current().data).toBeUndefined()
  await tick(100)
  await render(list + "&user=ab")
  await tick(199)
  expect(send).toHaveBeenCalledTimes(1)
  await tick(1)
  expect(send).toHaveBeenCalledTimes(2)
  expect(send.mock.calls[1][0]).toBe("https://portal.invalid" + list + "&user=ab")
  await render(list)
  await act(async () => current().reload())
  expect(send).toHaveBeenCalledTimes(3)
  await tick(200)
  expect(send).toHaveBeenCalledTimes(3)
})

it("refreshes immediately and ignores an earlier response after cancellation", async () => {
  const { render, current, send, tick } = mount()
  let finish!: (response: Response) => void
  send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  await render(list)
  await tick(200)
  await act(async () => current().reload())
  expect(send.mock.calls[0][1]?.signal?.aborted).toBe(true)
  expect(current().data?.matched).toBe(1)
  await act(async () => finish(result(2)))
  expect(current().data?.matched).toBe(1)
})

it("suspends polling while viewing details and stops on an invalid range", async () => {
  const { render, send, tick } = mount()
  await render(list, true)
  await tick(15000)
  expect(send).toHaveBeenCalledTimes(1)
  await render(list)
  await tick(15000)
  expect(send).toHaveBeenCalledTimes(2)
  await render(null)
  await tick(15000)
  expect(send).toHaveBeenCalledTimes(2)
})

it("loads requests immediately after leaving sessions but debounces a corrected date range", async () => {
  const { render, send, tick } = mount()
  await render(null, false, true)
  await tick(200)
  expect(send).not.toHaveBeenCalled()
  await render(list)
  expect(send).toHaveBeenCalledTimes(1)
  await render(list, false, true)
  expect(send.mock.calls[0][1]?.signal?.aborted).toBe(true)
  await render(list)
  expect(send).toHaveBeenCalledTimes(2)
  await render(null)
  await render(list)
  await tick(199)
  expect(send).toHaveBeenCalledTimes(2)
  await tick(1)
  expect(send).toHaveBeenCalledTimes(3)
})

it("keeps the list in place while turning a page, picking a bar or searching, and drops it for other filters", async () => {
  const { render, current, send, tick } = mount()
  await render(list)
  expect(current()).toMatchObject({ loading: false, updating: false })
  let finish!: (response: Response) => void
  const wait = () => send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))

  for (const change of ["&offset=50", "&since=2026-12-01T00:00:00Z&until=2026-12-01T01:00:00Z"]) {
    const calls = send.mock.calls.length
    wait()
    await render(list + change)
    expect(send).toHaveBeenCalledTimes(calls + 1)
    expect(current()).toMatchObject({ loading: false, updating: true })
    expect(current().data?.matched).toBeGreaterThan(0)
    await act(async () => finish(result(7)))
    expect(current()).toMatchObject({ updating: false, data: { matched: 7 } })
  }

  const calls = send.mock.calls.length
  await render(list + "&q=alex")
  expect(current()).toMatchObject({ loading: false, updating: true, data: { matched: 7 } })
  await tick(199)
  expect(send).toHaveBeenCalledTimes(calls)
  await tick(1)
  expect(send).toHaveBeenCalledTimes(calls + 1)
  expect(current()).toMatchObject({ updating: false, data: { matched: 1 } })

  await render(list + "&q=alex&status=error")
  expect(current()).toMatchObject({ loading: true, updating: false })
  expect(current().data).toBeUndefined()
})

it("keeps the list in place when the default period moves on, and drops it when the reader chooses one", async () => {
  const { render, current, send } = mount()
  const days = (from: string, to: string) => `${list}&from=${from}T00:00:00Z&to=${to}T00:00:00Z`
  await render(days("2026-12-17", "2026-12-24"), false, false, true)
  expect(current().data?.matched).toBe(1)
  let finish!: (response: Response) => void
  send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  // Midnight or another time zone moves the bounds without an edit of the filters.
  await render(days("2026-12-18", "2026-12-25"), false, false, true)
  expect(send).toHaveBeenCalledTimes(2)
  expect(current()).toMatchObject({ loading: false, updating: true, data: { matched: 1 } })
  await act(async () => finish(result(2)))
  expect(current()).toMatchObject({ updating: false, data: { matched: 2 } })
  // The same bounds, now in the address: a picked bar writes them.
  send.mockReturnValueOnce(new Promise(() => {}))
  await render(days("2026-12-18", "2026-12-25"))
  expect(current()).toMatchObject({ loading: false, updating: true, data: { matched: 2 } })
  await render(days("2026-12-01", "2026-12-08"))
  expect(current()).toMatchObject({ loading: true, updating: false })
  expect(current().data).toBeUndefined()
})

it("keeps the list busy on manual refresh and reports failure instead of stale results", async () => {
  const { render, current, send } = mount()
  await render(list)
  let finish!: (response: Response) => void
  send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  await act(async () => current().reload())
  expect(current()).toMatchObject({ loading: false, updating: true, data: { matched: 1 } })
  await act(async () => finish(new Response(null, { status: 503 })))
  expect(current().error).toBeTruthy()
  expect(current().data).toBeUndefined()
  expect(current().updating).toBe(false)
})

it("loads without a result when the session is undefined", async () => {
  const { current, render } = mount(undefined)
  await render(list)
  expect(current().data?.matched).toBe(1)
})
