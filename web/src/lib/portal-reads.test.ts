import { afterEach, describe, expect, it, vi } from "vitest"
import { PortalReads, sharedRead, type Payload } from "./portal-reads"

const list = "/admin/api/connections"
const item = (id: string) => ({ value: { id }, id })
const ready = () => vi.fn<(_: string, signal: AbortSignal) => Promise<Payload>>().mockResolvedValue(item("ok"))
afterEach(() => vi.useRealTimers())

describe("one shell, one set of shared reads", () => {
  it("shares the exact CLI manifest across navigation and setup", () => {
    expect(sharedRead("/connect/bin/manifest.json")).toBe(true)
    expect(sharedRead("/connect/bin/manifest.json?other=1")).toBe(false)
    expect(sharedRead("/connect/bin/linux/amd64")).toBe(false)
  })

  it("never shares credential issuance, histories, arbitrary parameters or per-person records", () => {
    for (const path of ["/portal/api/keys", "/portal/api/connect-codes", "/admin/api/people/alice", "/admin/api/slots/private",
      "/portal/api/usage", "/admin/api/audit", "/admin/api/connections?user=abc", "/admin/api/overview?token=abc"]) {
      expect(sharedRead(path), path).toBe(false)
    }
    expect(sharedRead(list)).toBe(true)
    expect(sharedRead("/admin/api/overview?from=2026-01-01&to=2026-01-03")).toBe(true)
  })
  it("shares the boot identity and pending GET even when one consumer leaves", async () => {
    const read = ready()
    const cache = new PortalReads(read, { principal: { user: "alice" } })
    cache.subscribe("/portal/api/me", vi.fn())
    const release = cache.subscribe(list, vi.fn())
    const changed = vi.fn()
    cache.subscribe(list, changed)
    release()
    await vi.waitFor(() => expect(cache.snapshot(list)?.data).toEqual(item("ok")))
    expect(read).toHaveBeenCalledTimes(1)
    expect(read.mock.calls[0][1].aborted).toBe(false)
    expect(changed).toHaveBeenCalled()
    expect(new PortalReads(read, {}).snapshot(list)).toBeUndefined()
  })
  it("shows a recent answer on return but drops it on refresh failure", async () => {
    vi.useFakeTimers()
    const read = ready()
    const cache = new PortalReads(read, {})
    cache.subscribe(list, vi.fn())
    await vi.advanceTimersByTimeAsync(0)
    cache.subscribe(list, vi.fn())
    expect(read).toHaveBeenCalledTimes(1)
    read.mockRejectedValueOnce(new Error("permission revoked"))
    vi.advanceTimersByTime(10_000)
    cache.subscribe(list, vi.fn())
    expect(cache.snapshot(list)?.data?.id).toBe("ok")
    await vi.advanceTimersByTimeAsync(0)
    expect(cache.snapshot(list)?.data).toBeUndefined()
    expect(cache.snapshot(list)?.error?.message).toBe("permission revoked")
  })
  it("does not restore pre-write or signed-out data when late fetches ignore abort", async () => {
    let resolve!: (data: Payload) => void
    const old = new Promise<Payload>(done => { resolve = done })
    const read = ready().mockReturnValueOnce(old)
    const cache = new PortalReads(read, {})
    cache.subscribe(list, vi.fn())
    cache.invalidate("/admin/api/")
    cache.reload(list)
    expect(read).toHaveBeenCalledTimes(2)
    expect(read.mock.calls[0][1].aborted).toBe(true)
    await vi.waitFor(() => expect(cache.snapshot(list)?.data?.id).toBe("ok"))
    cache.clear()
    resolve(item("old"))
    await old
    expect(cache.snapshot(list)).toBeUndefined()
    expect(cache.snapshot("/portal/api/me")).toBeUndefined()
  })
  it("reuses the range-independent monthly budget, without relabelling a date range", async () => {
    const page = "/admin/api/overview?from=2026-01-01&to=2026-01-03"
    const read = ready().mockResolvedValue({ value: { budget: { near_budget: [] }, calls: 32 }, id: "r" })
    const cache = new PortalReads(read, {})
    cache.subscribe(page, vi.fn())
    await vi.waitFor(() => expect(cache.snapshot(page)?.data?.id).toBe("r"))
    expect(cache.snapshot("/admin/api/overview")?.data).toEqual(cache.snapshot(page)?.data)
    cache.subscribe("/admin/api/overview", vi.fn())
    expect(read).toHaveBeenCalledTimes(2)
    expect(read.mock.calls[1][0]).toContain("/stats/flows?")
  })
})

it("reads the overview status again after a write and keeps the cards until the answer", async () => {
  const path = "/admin/api/overview/status"
  expect(sharedRead(path)).toBe(true)
  const read = ready()
  const cache = new PortalReads(read, {})
  cache.subscribe(path, vi.fn())
  await vi.waitFor(() => expect(cache.snapshot(path)?.data?.id).toBe("ok"))
  for (const [again, id] of [[() => cache.invalidate("/admin/api/"), "written"], [() => cache.reload(path), "decided"]] as const) {
    read.mockResolvedValueOnce(item(id))
    again()
    expect(cache.snapshot(path)?.data).toBeDefined()
    expect(cache.snapshot(path)?.refreshing).toBe(true)
    await vi.waitFor(() => expect(cache.snapshot(path)?.data?.id).toBe(id))
  }
  expect(read).toHaveBeenCalledTimes(3)
})

it("refreshes the boot profile explicitly, not on every delayed tab change", async () => {
  vi.useFakeTimers()
  const read = ready()
  const cache = new PortalReads(read, { principal: { user: "alice" } })
  const me = "/portal/api/me"
  vi.advanceTimersByTime(65_000)
  cache.subscribe(me, vi.fn())
  expect(read).not.toHaveBeenCalled()
  cache.invalidate(me)
  await vi.advanceTimersByTimeAsync(0)
  expect(read).toHaveBeenCalledTimes(1)
  expect(cache.snapshot(me)?.data?.id).toBe("ok")
})

it("publishes both range reads together and keeps writes from tearing down a live form", async () => {
  vi.useFakeTimers()
  const noOp = vi.fn()
  const span = "?from=2026-01-01&to=2026-01-03"
  const summary = "/admin/api/overview" + span
  const flows = "/admin/api/stats/flows" + span
  const read = ready()
  const cache = new PortalReads(read, {})
  const leave = cache.subscribe(summary, noOp)
  const stop = cache.subscribe(flows, noOp)
  cache.subscribe(list, noOp)
  await vi.advanceTimersByTimeAsync(0)
  leave()
  stop()
  await vi.advanceTimersByTimeAsync(6_000)
  let finish!: (data: Payload) => void
  read.mockResolvedValueOnce(item("summary")).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  cache.subscribe(summary, noOp)
  cache.subscribe(flows, noOp)
  await vi.advanceTimersByTimeAsync(0)
  expect(cache.snapshot(summary)?.data?.id).toBe("ok")
  expect(cache.snapshot(flows)?.refreshing).toBe(true)
  finish(item("flows"))
  await vi.advanceTimersByTimeAsync(0)
  expect(cache.snapshot(summary)?.data?.id).toBe("summary")
  expect(cache.snapshot(flows)?.data?.id).toBe("flows")
  cache.invalidate("/admin/api/")
  expect(cache.snapshot(list)?.data?.id).toBe("ok")
  expect(cache.snapshot(list)?.refreshing).toBe(true)
  await vi.advanceTimersByTimeAsync(0)
  expect(cache.snapshot(list)?.refreshing).toBeFalsy()
})

it("defers directory refresh until the account workflow finishes and does not reuse a dirty entry", async () => {
  const read = ready()
  const cache = new PortalReads(read, {})
  const close = cache.subscribe(list, vi.fn())
  await vi.waitFor(() => expect(cache.snapshot(list)?.data?.id).toBe("ok"))
  read.mockRejectedValueOnce(new Error("directory unavailable"))
  cache.invalidate("/admin/api/", true)
  expect(read).toHaveBeenCalledTimes(1)
  expect(cache.snapshot(list)?.data?.id).toBe("ok")
  close()
  expect(cache.snapshot(list)).toBeUndefined()
  cache.subscribe(list, vi.fn())
  await vi.waitFor(() => expect(cache.snapshot(list)?.error?.message).toBe("directory unavailable"))
  expect(read).toHaveBeenCalledTimes(2)
})

it("reports a failed shared read as refreshing while it is read again", async () => {
  const read = ready().mockRejectedValueOnce(new Error("offline"))
  const cache = new PortalReads(read, {})
  cache.subscribe(list, vi.fn())
  await vi.waitFor(() => expect(cache.snapshot(list)?.error?.message).toBe("offline"))
  let finish!: (data: Payload) => void
  read.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  cache.reload(list)
  expect(cache.snapshot(list)?.refreshing).toBe(true)
  finish(item("back"))
  await vi.waitFor(() => expect(cache.snapshot(list)?.data?.id).toBe("back"))
  expect(cache.snapshot(list)?.refreshing).toBeFalsy()
})
