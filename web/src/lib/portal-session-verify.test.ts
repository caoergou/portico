import { act, createElement, useEffect } from "react"
import { createRoot } from "react-dom/client"
import { describe, expect, it, onTestFinished, vi } from "vitest"

import { portalFetch, SessionContext, setPortalKey, usePortal, useSessionReads } from "./portal"

type SessionProfile = {
  principal: {
    user: string
    name?: string
    admin?: boolean
    groups?: string[]
    kind?: string
    key_id?: string
  }
  can_administer?: boolean
}

const baseMe: SessionProfile = {
  principal: { user: "alice", name: "Alice", admin: true, groups: ["admins", "eng"] },
  can_administer: true,
}

type FakeBody = {
  style: { opacity: string; visibility: string }
  inert: boolean
}

type MountOptions = {
  me?: SessionProfile
  initialOpacity?: string
  initialVisibility?: string
  initialInert?: boolean
  portalKey?: string
}

async function mountSession(options: MountOptions = {}) {
  const me = options.me ?? baseMe
  const reject = vi.fn()
  const reload = vi.fn()
  const body: FakeBody = {
    style: {
      opacity: options.initialOpacity ?? "",
      visibility: options.initialVisibility ?? "",
    },
    inert: options.initialInert ?? false,
  }
  const doc = Object.assign(new EventTarget(), {
    body,
    hidden: false,
  })
  const location = Object.assign(new URL("https://portal.invalid/"), { reload })
  const win = Object.assign(new EventTarget(), {
    document: doc,
    location,
    HTMLIFrameElement: class {},
    setTimeout: (...args: Parameters<typeof setTimeout>) => globalThis.setTimeout(...args),
    clearTimeout: (...args: Parameters<typeof clearTimeout>) => globalThis.clearTimeout(...args),
  })

  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", win)

  const send = vi.fn<typeof fetch>().mockImplementation(async () => Response.json({ people: ["alice"] }))
  vi.stubGlobal("fetch", send)

  if (options.portalKey) setPortalKey(options.portalKey)

  const container = Object.assign(new EventTarget(), {
    nodeType: 1,
    tagName: "DIV",
    ownerDocument: doc,
  }) as unknown as HTMLElement
  const root = createRoot(container)
  let mounted = true
  const unmount = async () => {
    if (!mounted) return
    mounted = false
    await act(async () => root.unmount())
  }
  onTestFinished(async () => {
    await unmount()
    setPortalKey("")
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const state = new Map<string, ReturnType<typeof usePortal>>()
  function Probe({ name }: { name: string }) {
    const query = usePortal(name === "me" ? "/portal/api/me" : "/admin/api/people")
    useEffect(() => {
      state.set(name, query)
    })
    return null
  }
  function Shell() {
    const session = useSessionReads(me, reject)
    return createElement(
      SessionContext.Provider,
      { value: session },
      ["me", "people"].map(name => createElement(Probe, { key: name, name })),
    )
  }

  await act(async () => {
    root.render(createElement(Shell))
  })
  send.mockClear()

  return { body, doc, win, send, reject, reload, state, unmount }
}

function requestPaths(send: ReturnType<typeof vi.fn<typeof fetch>>) {
  return send.mock.calls.map(([input]) => new URL(String(input)).pathname)
}

describe("useSessionReads lightweight session verification", () => {
  it("freezes and hides document.body during focus/visibility recheck, hits only /portal/api/session, and restores original styles", async () => {
    const { body, doc, win, send, reject, state } = await mountSession({
      initialOpacity: "0.95",
      initialVisibility: "visible",
      initialInert: false,
    })
    let finish!: (res: Response) => void
    send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))

    // 连续触发 visibilitychange 与 focus 时应合并为单次 /portal/api/session 请求。
    await act(async () => {
      doc.dispatchEvent(new Event("visibilitychange"))
      win.dispatchEvent(new Event("focus"))
    })

    expect(body.style.opacity).toBe("0")
    expect(body.style.visibility).toBe("hidden")
    expect(body.inert).toBe(true)
    expect(requestPaths(send)).toEqual(["/portal/api/session"])
    expect(send.mock.calls[0]?.[1]).toMatchObject({
      method: "GET",
      credentials: "same-origin",
      redirect: "error",
    })

    // 仅返回轻量会话载荷（无 budgets/capabilities），且群组顺序不同仍视为同一身份。
    await act(async () => {
      finish(Response.json({
        principal: { user: "alice", name: "Alice", admin: true, groups: ["eng", "admins"] },
        can_administer: true,
      }))
    })

    expect(body.style.opacity).toBe("0.95")
    expect(body.style.visibility).toBe("visible")
    expect(body.inert).toBe(false)
    expect(reject).not.toHaveBeenCalled()
    expect(state.get("people")?.data).toEqual({ people: ["alice"] })
  })

  it("rejects session on cross-tab account switch and keeps cached content hidden", async () => {
    const { body, win, send, reject, state } = await mountSession()
    send.mockResolvedValueOnce(Response.json(
      { principal: { user: "bob", admin: false, groups: ["eng"] }, can_administer: false },
      { headers: { "X-Tollarch-Request-Id": "req-switch" } },
    ))

    await act(async () => {
      win.dispatchEvent(new Event("focus"))
    })

    expect(requestPaths(send)).toEqual(["/portal/api/session"])
    expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 403, requestId: "req-switch" }))
    expect(body.style.opacity).toBe("0")
    expect(body.style.visibility).toBe("hidden")
    expect(body.inert).toBe(true)
    expect(state.get("people")?.data).toBeUndefined()
  })

  it.each([401, 403] as const)("rejects session exactly once on %i sign-out/denial from /portal/api/session", async status => {
    const { body, win, send, reject, state } = await mountSession()
    send.mockResolvedValueOnce(new Response(null, {
      status,
      headers: { "X-Tollarch-Request-Id": `req-${status}` },
    }))

    await act(async () => {
      win.dispatchEvent(new Event("focus"))
    })

    expect(requestPaths(send)).toEqual(["/portal/api/session"])
    expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status, requestId: `req-${status}` }))
    expect(body.inert).toBe(true)
    expect(state.get("people")?.data).toBeUndefined()
  })

  it("rejects active session on direct portalFetch 403 to /portal/api/session", async () => {
    const { send, reject, state } = await mountSession()
    send.mockResolvedValueOnce(new Response(null, {
      status: 403,
      headers: { "X-Tollarch-Request-Id": "req-direct-403" },
    }))

    await act(async () => {
      await portalFetch("/portal/api/session")
    })

    expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 403, requestId: "req-direct-403" }))
    expect(state.get("people")?.data).toBeUndefined()
  })

  it.each([
    ["admin revoked", { principal: { user: "alice", admin: false, groups: ["admins", "eng"] }, can_administer: true }],
    ["can_administer revoked", { principal: { user: "alice", admin: true, groups: ["admins", "eng"] }, can_administer: false }],
    ["group added", { principal: { user: "alice", admin: true, groups: ["admins", "eng", "ops"] }, can_administer: true }],
    ["group removed", { principal: { user: "alice", admin: true, groups: ["eng"] }, can_administer: true }],
    ["kind changed", { principal: { user: "alice", admin: true, groups: ["admins", "eng"], kind: "service" }, can_administer: true }],
    ["key_id changed", { principal: { user: "alice", admin: true, groups: ["admins", "eng"], key_id: "key-2" }, can_administer: true }],
    ["missing principal", { can_administer: true }],
  ])("rejects session when %s", async (_label, payload) => {
    const { win, send, reject, state } = await mountSession()
    send.mockResolvedValueOnce(Response.json(payload, { headers: { "X-Tollarch-Request-Id": "req-role" } }))

    await act(async () => {
      win.dispatchEvent(new Event("focus"))
    })

    expect(requestPaths(send)).toEqual(["/portal/api/session"])
    expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 403, requestId: "req-role" }))
    expect(state.get("people")?.data).toBeUndefined()
  })

  it("fails closed and aborts the request after the 10s timeout", async () => {
    vi.useFakeTimers()
    const { body, win, send, reject, state } = await mountSession()
    let capturedSignal: AbortSignal | undefined
    let finish!: (res: Response) => void
    send.mockImplementationOnce((_input, init) => {
      capturedSignal = init?.signal ?? undefined
      return new Promise(resolve => { finish = resolve })
    })

    await act(async () => {
      win.dispatchEvent(new Event("focus"))
    })

    expect(requestPaths(send)).toEqual(["/portal/api/session"])
    expect(capturedSignal?.aborted).toBe(false)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(9_999)
    })
    expect(reject).not.toHaveBeenCalled()
    expect(capturedSignal?.aborted).toBe(false)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
    expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 0 }))
    expect(capturedSignal?.aborted).toBe(true)
    expect(body.inert).toBe(true)
    expect(state.get("people")?.data).toBeUndefined()

    // 超时后迟到的成功响应不得解除隐藏或再次触发回调。
    await act(async () => {
      finish(Response.json(baseMe))
    })
    expect(reject).toHaveBeenCalledTimes(1)
    expect(body.inert).toBe(true)
  })

  it("hides and clears cache on pagehide and reloads on BFCache persisted pageshow", async () => {
    const { body, win, reload, state } = await mountSession()

    await act(async () => {
      win.dispatchEvent(new Event("pagehide"))
    })
    expect(body.style.opacity).toBe("0")
    expect(body.style.visibility).toBe("hidden")
    expect(body.inert).toBe(true)
    expect(state.get("people")?.data).toBeUndefined()

    const nonPersisted = Object.assign(new Event("pageshow"), { persisted: false })
    await act(async () => {
      win.dispatchEvent(nonPersisted)
    })
    expect(reload).not.toHaveBeenCalled()

    const persisted = Object.assign(new Event("pageshow"), { persisted: true })
    await act(async () => {
      win.dispatchEvent(persisted)
    })
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it("ignores stale responses aborted by hiding the tab or unmounting", async () => {
    const { body, doc, win, send, reject, unmount } = await mountSession()

    let finishFirst!: (res: Response) => void
    let finishSecond!: (res: Response) => void
    let signalFirst: AbortSignal | undefined
    send
      .mockImplementationOnce((_input, init) => {
        signalFirst = init?.signal ?? undefined
        return new Promise(resolve => { finishFirst = resolve })
      })
      .mockImplementationOnce(() => new Promise(resolve => { finishSecond = resolve }))

    await act(async () => {
      win.dispatchEvent(new Event("focus"))
    })
    // 切到后台标签页时应中止旧的复核请求并保持冻结状态。
    doc.hidden = true
    await act(async () => {
      doc.dispatchEvent(new Event("visibilitychange"))
    })
    expect(signalFirst?.aborted).toBe(true)
    expect(body.inert).toBe(true)

    // 再次切回前台后发起新请求；旧请求迟到的 401/身份不匹配响应必须被忽略。
    doc.hidden = false
    await act(async () => {
      doc.dispatchEvent(new Event("visibilitychange"))
    })
    expect(requestPaths(send)).toEqual(["/portal/api/session", "/portal/api/session"])

    await act(async () => {
      finishFirst(new Response(null, { status: 401, headers: { "X-Tollarch-Request-Id": "stale-401" } }))
    })
    expect(reject).not.toHaveBeenCalled()
    expect(body.inert).toBe(true)

    await act(async () => {
      finishSecond(Response.json(baseMe))
    })
    expect(reject).not.toHaveBeenCalled()
    expect(body.inert).toBe(false)

    // 组件卸载时中止进行中的复核、恢复 body 状态，并忽略卸载后迟到的失败响应。
    let finishThird!: (res: Response) => void
    let signalThird: AbortSignal | undefined
    send.mockImplementationOnce((_input, init) => {
      signalThird = init?.signal ?? undefined
      return new Promise(resolve => { finishThird = resolve })
    })
    await act(async () => {
      win.dispatchEvent(new Event("focus"))
    })
    expect(body.inert).toBe(true)

    await unmount()
    expect(signalThird?.aborted).toBe(true)
    expect(body.style.opacity).toBe("")
    expect(body.style.visibility).toBe("")
    expect(body.inert).toBe(false)

    await act(async () => {
      finishThird(new Response(null, { status: 403 }))
    })
    expect(reject).not.toHaveBeenCalled()
  })

  it("bypasses focus/visibility rechecks in key mode without hiding or fetching", async () => {
    const { body, doc, win, send, reject } = await mountSession({ portalKey: "tla_fixture_key" })

    await act(async () => {
      doc.dispatchEvent(new Event("visibilitychange"))
      win.dispatchEvent(new Event("focus"))
    })

    expect(send).not.toHaveBeenCalled()
    expect(body.style.opacity).toBe("")
    expect(body.style.visibility).toBe("")
    expect(body.inert).toBe(false)
    expect(reject).not.toHaveBeenCalled()
  })
})
