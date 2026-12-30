import { act, createElement, useEffect } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"

import { useCliManifest } from "./cli-manifest"
import { portalFetch, portalJSON, SessionContext, setPortalKey, usePortal, useSessionReads } from "./portal"
import { CLI_MANIFEST, PortalReads } from "./portal-reads"

const url = "/admin/api/people"
const me = { principal: { user: "admin" } }

async function mount(manifest?: Response) {
  const reject = vi.fn()
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", Object.assign(new EventTarget(), { body: { style: { visibility: "" } } }))
  vi.stubGlobal("window", Object.assign(new EventTarget(), {
    document, location: new URL("https://portal.invalid"), HTMLIFrameElement: class {}, setTimeout, clearTimeout,
  }))
  const send = vi.fn<typeof fetch>().mockImplementation(async input =>
    manifest && String(input).endsWith(CLI_MANIFEST) ? manifest : Response.json({ people: ["first"] }))
  vi.stubGlobal("fetch", send)
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    setPortalKey("")
    vi.unstubAllGlobals()
  })
  const state = new Map<string, ReturnType<typeof usePortal>>()
  function Probe({ name }: { name: string }) {
    const query = usePortal(name === "me" ? "/portal/api/me" : url, 0, name === "invalid" ? () => false : undefined)
    useEffect(() => { state.set(name, query) })
    return null
  }
  function Manifest() {
    const query = useCliManifest()
    useEffect(() => { state.set("manifest", query) })
    return null
  }
  function Shell() {
    const session = useSessionReads(me, reject)
    return createElement(SessionContext.Provider, { value: session },
      ["me", "page", "badge", "invalid"].map(name => createElement(Probe, { key: name, name })),
      manifest && createElement(Manifest))
  }
  await act(async () => { root.render(createElement(Shell)) })
  return { state, send, reject }
}

it("keeps a CLI manifest 401 local to the optional download and lets the shell retry", async () => {
  const { state, send, reject } = await mount(new Response(null, { status: 401, headers: { "X-Tollarch-Request-Id": "download" } }))
  expect(reject).not.toHaveBeenCalled()
  expect(state.get("me")?.data).toBe(me)
  expect(state.get("page")?.data).toEqual({ people: ["first"] })
  expect(state.get("manifest")?.error).toMatchObject({ status: 401, requestId: "download" })
  const result = { available: false, targets: [] }
  send.mockResolvedValueOnce(Response.json(result))
  await act(async () => { state.get("manifest")!.reload() })
  expect(state.get("manifest")?.data).toEqual(result)
})

it.each([
  ["/portal/api/session", "GET"], [url, "GET"], [CLI_MANIFEST + "?other=1", "GET"], [CLI_MANIFEST, "POST"],
])("still rejects a 401 outside the CLI manifest GET (%s %s)", async (path, method) => {
  const { state, send, reject } = await mount()
  send.mockResolvedValueOnce(new Response(null, { status: 401 }))
  await act(async () => { await portalFetch(path, { method }) })
  expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 401 }))
  for (const result of state.values()) expect(result.data).toBeUndefined()
})

it("shares boot and list reads while each projection checks its own response", async () => {
  const { state, send } = await mount()
  expect(send).toHaveBeenCalledTimes(1)
  expect(state.get("me")?.data).toBe(me)
  expect(state.get("page")?.data).toBe(state.get("badge")?.data)
  expect(state.get("invalid")?.error).toMatchObject({ status: 200 })
  await act(async () => { setPortalKey("test-credential") })
  for (const query of state.values()) {
    expect(query.data).toBeUndefined()
    expect(query.error).toMatchObject({ status: 401 })
  }
})

it("invalidates on writes and clears every active projection after a session rejection", async () => {
  const { state, send } = await mount()
  send.mockImplementation(async input => String(input).endsWith("/me") ? Response.json(me) : Response.json({ people: ["saved"] }))
  await act(async () => { await portalFetch(url, { method: "PUT" }) })
  expect(state.get("page")?.data).toEqual({ people: ["saved"] })
  send.mockResolvedValueOnce(new Response(null, { status: 401, headers: { "X-Tollarch-Request-Id": "expired" } }))
  await act(async () => { state.get("badge")!.reload() })
  for (const query of state.values()) {
    expect(query.data).toBeUndefined()
    expect(query.error).toMatchObject({ status: 401, requestId: "expired" })
  }
})

it("distinguishes a refused action from lost administrative access on a detail read", async () => {
  const { state, send, reject } = await mount()
  const refuse = () => new Response(null, { status: 403, headers: { "X-Tollarch-Request-Id": "denied" } })
  send.mockImplementation(async () => refuse())
  await act(async () => { await portalFetch("/admin/api/provider-models/demo", { method: "POST" }) })
  expect(reject).not.toHaveBeenCalled()
  expect(state.get("page")?.data).toEqual({ people: ["first"] })
  await act(async () => { await portalFetch("/admin/api/limits/groups/research") })
  expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 403, requestId: "denied" }))
  for (const result of state.values()) expect(result.data).toBeUndefined()
})

it.each([
  { principal: { user: "bob" } },
  { principal: { user: "admin", admin: false }, can_administer: false },
  { principal: { user: "admin", groups: ["other"] } },
])("drops data when the active cookie no longer identifies the same actor", async next => {
  const { state, send, reject } = await mount()
  send.mockResolvedValueOnce(Response.json(next))
  await act(async () => { window.dispatchEvent(new Event("focus")) })
  expect(reject).toHaveBeenCalledOnce()
  for (const result of state.values()) expect(result.data).toBeUndefined()
})

it("does not revive a stale list after a session rejection", async () => {
  const { state, send, reject } = await mount()
  let finish!: (response: Response) => void
  send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  await act(async () => { state.get("page")!.reload() })
  expect(state.get("page")?.refreshing).toBe(true)
  send.mockResolvedValueOnce(new Response(null, { status: 401 }))
  await act(async () => { await portalFetch("/admin/api/people/alice") })
  await act(async () => { finish(Response.json({ people: ["late"] })) })
  expect(reject).toHaveBeenCalledOnce()
  for (const result of state.values()) expect(result.data).toBeUndefined()
})

it("leaves a draft and its session mounted when only the console address changed", async () => {
  const { state, send, reject } = await mount()
  const error = { code: "origin_mismatch", type: "origin_mismatch", expected_origin: "https://new.test" }
  send.mockResolvedValueOnce(Response.json({ error }, { status: 403 }))
  await act(async () => {
    await expect(portalJSON("/admin/api/requests/r1", { method: "POST" })).rejects.toMatchObject({ code: error.code })
  })
  expect(reject).not.toHaveBeenCalled()
  expect(state.get("page")?.data).toEqual({ people: ["first"] })
})

it.each(["POST", "DELETE"])("clears rejected admin %s writes without consuming the caller's response", async method => {
  const { state, send, reject } = await mount()
  const body = { error: { type: "not_entitled" } }
  send.mockResolvedValueOnce(Response.json(body, { status: 403 }))
  await act(async () => {
    const response = await portalFetch("/admin/api/requests/r1", { method })
    expect(await response.json()).toEqual(body)
  })
  expect(reject).toHaveBeenCalledOnce()
  for (const result of state.values()) expect(result.data).toBeUndefined()
})

it("reads the changed tools again when the version on the page is gone (#692)", async () => {
  const { send } = await mount()
  send.mockImplementation(async input => Response.json(String(input).endsWith("/me") ? me : { people: [] }))
  const written = vi.spyOn(PortalReads.prototype, "written")
  for (const [path, status, again] of [["/admin/api/drift/docs/search", 409, true], ["/admin/api/drift/docs/search", 404, true],
    ["/admin/api/drift/docs/search", 500, false], ["/admin/api/requests/r1", 409, false]] as const) {
    written.mockClear()
    send.mockResolvedValueOnce(Response.json({}, { status }))
    await act(async () => { await portalFetch(path, { method: "POST" }) })
    expect({ status, calls: written.mock.calls }).toEqual({ status, calls: again ? [[path]] : [] })
  }
  written.mockRestore()
})

it("fails closed when a foreground identity check cannot complete", async () => {
  const { state, send, reject } = await mount()
  send.mockRejectedValueOnce(new Error("offline"))
  await act(async () => { window.dispatchEvent(new Event("focus")) })
  expect(reject).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ status: 0 }))
  for (const result of state.values()) expect(result.data).toBeUndefined()
})

it("verifies a returning tab before revealing cached content and coalesces focus events", async () => {
  const { state, send, reject } = await mount()
  let finish!: (r: Response) => void
  send.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"))
    window.dispatchEvent(new Event("focus"))
  })
  expect(document.body.style.visibility).toBe("hidden")
  expect(document.body.style.opacity).toBe("0")
  expect(document.body.inert).toBe(true)
  expect(send).toHaveBeenCalledTimes(2)
  await act(async () => { finish(Response.json(me)) })
  expect(document.body.style.visibility).toBe("")
  expect(document.body.style.opacity).toBe("")
  expect(document.body.inert).toBe(false)
  expect(state.get("page")?.data).toEqual({ people: ["first"] })
  expect(reject).not.toHaveBeenCalled()
})

it("refreshes an open shell's optional downloads once after revalidating the returning session", async () => {
  const { state, send, reject } = await mount(new Response(null, { status: 401 }))
  const available = { available: true, targets: [{ os: "linux", arch: "amd64", filename: "tollarch", url: "/connect/bin/linux/amd64" }] }
  let now = Date.now()
  const clock = vi.spyOn(Date, "now").mockImplementation(() => now)
  onTestFinished(() => clock.mockRestore())
  for (const current of [available, { available: false, targets: [] }]) {
    now += 60_000
    send.mockClear().mockResolvedValueOnce(Response.json(me)).mockResolvedValueOnce(Response.json(current))
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"))
      window.dispatchEvent(new Event("focus"))
    })
    expect(send.mock.calls.map(([url]) => new URL(String(url)).pathname)).toEqual(["/portal/api/session", CLI_MANIFEST])
    expect(state.get("manifest")?.data).toEqual(current)
    send.mockClear().mockResolvedValueOnce(Response.json(me))
    await act(async () => { window.dispatchEvent(new Event("focus")) })
    expect(send).toHaveBeenCalledTimes(1)
    expect(reject).not.toHaveBeenCalled()
  }
})

it("refreshes public downloads on a returning key session without sending the key", async () => {
  setPortalKey("test-credential")
  const { send, state, reject } = await mount(new Response(null, { status: 401 }))
  const clock = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 65_000)
  onTestFinished(() => clock.mockRestore())
  const current = { available: false, targets: [] }
  send.mockClear().mockResolvedValueOnce(Response.json(current))
  await act(async () => { window.dispatchEvent(new Event("focus")) })
  expect(send).toHaveBeenCalledTimes(1)
  const [target, init] = send.mock.calls[0]
  expect(new URL(String(target)).pathname).toBe(CLI_MANIFEST)
  expect(new Headers(init?.headers).has("Authorization")).toBe(false)
  expect(state.get("manifest")?.data).toEqual(current)
  expect(reject).not.toHaveBeenCalled()
})

it.each(["/connect/tools", "/connect/tools/"])("keeps an active setup on %s through a session check", async path => {
  const { send, reject } = await mount(Response.json({ available: false, targets: [] }))
  window.location.pathname = path
  const clock = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 65_000)
  onTestFinished(() => clock.mockRestore())
  send.mockClear().mockResolvedValueOnce(Response.json(me))
  await act(async () => { window.dispatchEvent(new Event("focus")) })
  expect(send).toHaveBeenCalledTimes(1)
  expect(new URL(String(send.mock.calls[0][0])).pathname).toBe("/portal/api/session")
  expect(reject).not.toHaveBeenCalled()
})
