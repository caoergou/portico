import { afterEach, describe, expect, it, vi } from "vitest"

import { hasPortalKey, setPortalKey } from "@/lib/portal"
import { authenticate, demoAccounts, signInMethods, validInfo } from "./data"

const me = { principal: { user: "test" } }
const signal = new AbortController().signal

function mockGateway() {
  const fetch = vi.fn<typeof window.fetch>()
  vi.stubGlobal("window", { location: { origin: "https://portal.test" } })
  vi.stubGlobal("fetch", fetch)
  return fetch
}

afterEach(() => {
  setPortalKey("")
  vi.unstubAllGlobals()
})

describe("portal sign-in", () => {
  it("offers only advertised methods and shows demo credentials only on a mock gateway", () => {
    const mock = { mock: true, demo_keys: ["demo"] }
    expect(signInMethods({ methods: [], ...mock })).toEqual({ key: false, oidc: false, password: false, demoKeys: [] })
    expect(signInMethods({ methods: ["password"], ...mock }).password).toBe(true)
    expect(signInMethods({ methods: ["oidc", "future"], ...mock }).key).toBe(false)
    expect(signInMethods({ methods: ["gateway_key"], ...mock }).demoKeys).toEqual(["demo"])
    expect(signInMethods({ methods: ["gateway_key"], demo_keys: ["demo"] }).demoKeys).toEqual([])
    expect(validInfo({ methods: [] })).toBe(true)
    expect(validInfo({} as never)).toBe(false)
    expect(demoAccounts({
      methods: ["oidc", "gateway_key"],
      mock: true,
      demo_keys: ["pk-alice-demo", "pk-bob-demo"],
      demo_accounts: [
        { key: "pk-alice-demo", user: "alice", name: "Alice Admin", admin: true },
        { key: "pk-bob-demo", user: "bob", name: "Bob Builder", admin: false },
        { key: "", user: "dave", name: "Dave Newhire", admin: false },
      ],
    })).toEqual([
      { id: "user:alice", key: "pk-alice-demo", user: "alice", name: "Alice Admin", admin: true, hasRole: true },
      { id: "user:bob", key: "pk-bob-demo", user: "bob", name: "Bob Builder", admin: false, hasRole: true },
      { id: "user:dave", key: "", user: "dave", name: "Dave Newhire", admin: false, hasRole: true },
    ])
    expect(demoAccounts({ methods: ["gateway_key"], ...mock })).toEqual([
      { id: "key:demo", key: "demo", name: "demo", admin: false, hasRole: false },
    ])
  })

  it("authenticates a pasted key without cookies or browser storage", async () => {
    const fetch = mockGateway().mockResolvedValue(Response.json(me))
    await expect(authenticate({ key: " test-key " }, signal)).resolves.toEqual(me)
    expect(hasPortalKey()).toBe(true)
    const [url, opts] = fetch.mock.calls[0]
    expect(url).toBe("https://portal.test/portal/api/me")
    expect(opts?.credentials).toBe("omit")
    expect(new Headers(opts?.headers).get("Authorization")).toBe("Bearer test-key")
  })

  it("clears rejected keys and reports a request ID even for malformed profile data", async () => {
    const fetch = mockGateway().mockResolvedValue(Response.json({}, { headers: { "X-Tollarch-Request-Id": "test-id" } }))
    await expect(authenticate({ key: "  " }, signal)).rejects.toMatchObject({ status: 401 })
    expect(fetch).not.toHaveBeenCalled()
    await expect(authenticate({ key: "test-key" }, signal)).rejects.toMatchObject({ requestId: "test-id" })
    expect(hasPortalKey()).toBe(false)
    fetch.mockResolvedValue(new Response("sensitive", { status: 403 }))
    await expect(authenticate({ key: "test-key" }, signal)).rejects.toMatchObject({ status: 403 })
    expect(hasPortalKey()).toBe(false)
  })

  it("posts a password just once and reads the resulting cookie session", async () => {
    const fetch = mockGateway().mockResolvedValueOnce(new Response(null, { status: 204 })).mockResolvedValueOnce(Response.json(me))
    setPortalKey("stale")
    const credentials = { email: "user@example.test", password: "test-password" }
    await expect(authenticate(credentials, signal)).resolves.toEqual(me)
    expect(fetch.mock.calls.map(([url]) => url)).toEqual(["https://portal.test/auth/password/login", "https://portal.test/portal/api/me"])
    const opts = fetch.mock.calls[0][1]
    expect(opts?.method).toBe("POST")
    expect(new Headers(opts?.headers).get("Content-Type")).toBe("application/json")
    expect(opts?.body).toBe(JSON.stringify(credentials))
    for (const [, req] of fetch.mock.calls) {
      expect(req?.credentials).toBe("same-origin")
      expect(new Headers(req?.headers).has("Authorization")).toBe(false)
    }
    expect(fetch.mock.calls[1][1]?.body).toBeUndefined()
  })
})
