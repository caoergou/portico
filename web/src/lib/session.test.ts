import { afterEach, describe, expect, it, vi } from "vitest"
import { hasPortalKey, setPortalKey } from "./portal"
import { canAdminister, consumeSignInReturn, landing, loadMe, loadSession, rememberSignInReturn, safeReturn, signedOutHereOnly, signInURL, signOut } from "./session"

afterEach(() => {
  setPortalKey("")
  vi.unstubAllGlobals()
})

describe("portal session", () => {
  it("uses the server decision even for administrator-owned keys", () => {
    const principal = { user: "demo", admin: true }
    expect(canAdminister({ principal })).toBe(false)
    expect(canAdminister({ principal, can_administer: false })).toBe(false)
    expect(canAdminister({ principal, can_administer: true })).toBe(true)
  })

  it("accepts only registered safe return paths", () => {
    expect(safeReturn("/models?model=org%2Ftest")).toBe("/models?model=org%2Ftest")
    expect(safeReturn("/connect?token=example")).toBe("/connect")
    for (const path of ["/invite/reset#x", "/auth/logout", "/%2f%2fevil", "//evil", "///", "/signin", "/setup", "/../../../traces", "/traces#x"]) {
      expect(safeReturn(path)).toBe("/")
    }
  })

  it("returns to a command-line sign-in with its code and nothing else", () => {
    expect(safeReturn("/cli/login?code=K7QF-29XM")).toBe("/cli/login?code=K7QF-29XM")
    expect(safeReturn("/cli/login/?code=K7QF-29XM&next=//evil.example")).toBe("/cli/login?code=K7QF-29XM")
    expect(safeReturn("/cli/login?code=//evil.example")).toBe("/cli/login")
    expect(safeReturn("/cli?code=K7QF-29XM")).toBe("/cli")
    for (const path of ["//evil.example/cli/login?code=K7QF-29XM", "/cli/login#x", "/cli/login/../../auth/logout", "/cli/loginx"]) {
      expect(safeReturn(path)).toBe("/")
    }
  })

  it("consumes and revalidates the OIDC destination once", () => {
    const storage = new Map<string, string>()
    vi.stubGlobal("sessionStorage", {
      getItem: storage.get.bind(storage), setItem: storage.set.bind(storage), removeItem: storage.delete.bind(storage),
    })
    rememberSignInReturn("/traces?id=req_a")
    expect(consumeSignInReturn()).toBe("/traces?id=req_a")
    expect(consumeSignInReturn()).toBe("/")
    rememberSignInReturn("/usage")
    storage.set([...storage.keys()][0], "//example.invalid")
    expect(consumeSignInReturn()).toBe("/")
  })

  it("clears both sessions on sign-out even when another tab set the cookie", async () => {
    vi.stubGlobal("window", { location: { origin: "https://portal.invalid" } })
    const send = vi.fn().mockResolvedValueOnce(new Response(null, { status: 503 }))
    vi.stubGlobal("fetch", send)
    await expect(signOut()).rejects.toMatchObject({ status: 503 })
    setPortalKey("fixture")
    send.mockResolvedValueOnce(new Response(null, { status: 503 }))
    await expect(signOut()).rejects.toMatchObject({ status: 503 })
    expect(hasPortalKey()).toBe(true)
    // The gateway removed the cookie, but did not get further.
    send.mockResolvedValueOnce(Response.json({ error: { code: "session_not_ended" } }, { status: 503 }))
    expect(await signOut()).toBe(false)
    expect(hasPortalKey()).toBe(false)
    expect(signedOutHereOnly(new URL(signInURL("/", false), "https://portal.invalid").search)).toBe(true)
    expect(signedOutHereOnly(new URL(signInURL("/"), "https://portal.invalid").search)).toBe(false)
    setPortalKey("fixture")
    send.mockResolvedValueOnce(new Response(null, { status: 204 }))
    expect(await signOut()).toBe(true)
    expect(send).toHaveBeenCalledTimes(4)
    for (const [url, init] of send.mock.calls) {
      expect(url).toBe("https://portal.invalid/auth/logout")
      expect(init).toMatchObject({ method: "POST", credentials: "same-origin", redirect: "error" })
      expect(init.headers.has("Authorization")).toBe(false)
    }
    expect(hasPortalKey()).toBe(false)
    send.mockResolvedValueOnce(Response.json({}, { headers: { "X-Tollarch-Request-Id": "fixture" } }))
    await expect(loadMe()).rejects.toMatchObject({ requestId: "fixture" })
    send.mockResolvedValueOnce(new Response(null, { status: 401 }))
    expect(await loadMe()).toBeNull()
  })
})

describe("session checks before sign-in", () => {
  const me = { principal: { user: "alice", admin: true }, can_administer: true }

  function gateway(path: string) {
    vi.stubGlobal("window", { location: new URL(path, "https://portal.invalid") })
    const storage = new Map<string, string>()
    vi.stubGlobal("sessionStorage", {
      getItem: storage.get.bind(storage), setItem: storage.set.bind(storage), removeItem: storage.delete.bind(storage),
    })
    const send = vi.fn<typeof fetch>()
    vi.stubGlobal("fetch", send)
    return send
  }

  it.each([
    ["/signin", "/"],
    ["/signin?next=/usage%3Fmodel%3Da", "/usage?model=a"],
    ["/signin?next=//outside.invalid", "/"],
    ["/signin?next=/signin", "/"],
  ])("resumes the cookie session at %s without presenting another sign-in", async (path, replace) => {
    const send = gateway(path).mockResolvedValueOnce(Response.json(me))
    rememberSignInReturn("/vendors")
    const { signal } = new AbortController()
    await expect(loadSession(signal)).resolves.toEqual({ state: { kind: "ready", me }, replace })
    expect(send).toHaveBeenCalledTimes(1)
    expect(send).toHaveBeenCalledWith("https://portal.invalid/portal/api/me", expect.objectContaining({ credentials: "same-origin", signal }))
    expect(consumeSignInReturn()).toBe("/")
  })

  describe("where a member starts", () => {
    const member = { principal: { user: "bob" }, can_administer: false }
    const answers = (keys: unknown, recent: unknown) => gateway("/").mockImplementation(async url =>
      String(url).endsWith("/portal/api/me") ? Response.json(member)
        : String(url).includes("/keys") ? (keys instanceof Response ? keys : Response.json({ keys }))
          : Response.json({ recent }))

    it("opens Client setup for a member without a key and without a request", async () => {
      const send = answers([], [])
      await expect(loadSession(new AbortController().signal)).resolves.toMatchObject({ replace: "/connect/tools" })
      expect(send.mock.calls.map(([url]) => String(url))).toEqual(["/portal/api/me", "/portal/api/keys", "/portal/api/usage?n=1"].map(p => "https://portal.invalid" + p))
      // The same after the sign-in form, whose destination is "/".
      await expect(landing(member, "/", new AbortController().signal)).resolves.toBe("/connect/tools")
    })

    it.each([
      ["a key", [{ id: "a" }], []],
      ["a request", [], [{ status: "ok" }]],
      ["an answer that failed", new Response(null, { status: 503 }), []],
      ["an answer that nobody can read", "none", []],
    ])("keeps the usual start with %s", async (_, keys, recent) => {
      answers(keys, recent)
      await expect(loadSession(new AbortController().signal)).resolves.toMatchObject({ replace: null })
    })

    it("asks nothing for an administrator, a page that was asked for or a sign-in with a key", async () => {
      const send = answers([], [])
      const { signal } = new AbortController()
      await expect(landing(me, "/", signal)).resolves.toBe("/")
      await expect(landing(member, "/usage", signal)).resolves.toBe("/usage")
      setPortalKey("fixture")
      await expect(landing(member, "/", signal)).resolves.toBe("/")
      expect(send).not.toHaveBeenCalled()
    })

    it("does not wait for a gateway that hangs", async () => {
      vi.spyOn(AbortSignal, "timeout").mockReturnValue(AbortSignal.abort(new DOMException("late", "TimeoutError")))
      gateway("/").mockImplementation(async (_url, init) => { init?.signal?.throwIfAborted(); return Response.json({}) })
      await expect(landing(member, "/", new AbortController().signal)).resolves.toBe("/")
      vi.restoreAllMocks()
    })
  })

  it("only shows a form after a 401 and retains a safe destination without looping", async () => {
    const send = gateway("/signin?next=/keys").mockResolvedValueOnce(new Response(null, { status: 503 }))
    const { signal } = new AbortController()
    await expect(loadSession(signal)).rejects.toMatchObject({ status: 503 })
    send.mockResolvedValueOnce(new Response(null, { status: 401 }))
    await expect(loadSession(signal)).resolves.toEqual({ state: { kind: "signin", next: "/keys" }, replace: null })
  })

  it("discards a late session check without consuming the OIDC return", async () => {
    const send = gateway("/")
    rememberSignInReturn("/usage")
    send.mockResolvedValueOnce(Response.json(me))
    const ctrl = new AbortController()
    const pending = loadSession(ctrl.signal)
    ctrl.abort()
    await expect(pending).rejects.toMatchObject({ name: "AbortError" })
    send.mockResolvedValueOnce(Response.json(me))
    await expect(loadSession(new AbortController().signal)).resolves.toEqual({ state: { kind: "ready", me }, replace: "/usage" })
    expect(consumeSignInReturn()).toBe("/")
  })
})
