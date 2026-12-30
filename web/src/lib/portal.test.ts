import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { hasPortalKey, portalFetch, portalJSON, setPortalKey } from "./portal"

const send = vi.fn<typeof fetch>()
beforeEach(() => {
  vi.stubGlobal("window", { location: { origin: "https://portal.test" } })
  vi.stubGlobal("fetch", send)
  send.mockReset().mockResolvedValue(new Response(null, { status: 204 }))
})
afterEach(() => {
  setPortalKey("")
  vi.unstubAllGlobals()
})

describe("portal transport", () => {
  it("uses a document-only credential just for same-origin portal APIs", async () => {
    setPortalKey("fixture-only")
    for (const path of ["/admin/api/models", "/portal/api/me"]) {
      await portalFetch(path)
      const options = send.mock.lastCall![1]!
      expect(options.credentials).toBe("omit")
      expect(options.redirect).toBe("error")
      expect(new Headers(options.headers).get("Authorization")).toBe("Bearer fixture-only")
    }
    for (const path of ["/auth/info", "/auth/login", "/portal/api/../../setup", "/a/..//other.test"]) {
      await portalFetch(path)
      const [url, options] = send.mock.lastCall!
      expect(new URL(String(url)).origin).toBe("https://portal.test")
      expect(new Headers(options?.headers).has("Authorization")).toBe(false)
    }
    setPortalKey("")
    expect(hasPortalKey()).toBe(false)
    await portalFetch("/portal/api/me")
    expect(send.mock.lastCall![1]?.credentials).toBe("same-origin")
    expect(new Headers(send.mock.lastCall![1]?.headers).has("Authorization")).toBe(false)
  })
  it("refuses external destinations before sending a request", async () => {
    for (const url of ["//other.test", "/\\other.test", "https://other.test/", "api", "javascript:x"]) {
      await expect(portalFetch(url)).rejects.toMatchObject({ status: 0 })
    }
    expect(send).not.toHaveBeenCalled()
  })
  it("sends JSON for deletes and accepts an empty 204", async () => {
    await portalJSON("/portal/api/keys/one", { method: "DELETE", body: { revision: 5 } })
    const options = send.mock.lastCall![1]!
    expect(new Headers(options.headers).get("Content-Type")).toBe("application/json")
    expect(options.body).toBe('{"revision":5}')
    expect(send).toHaveBeenCalledTimes(1)
  })
  it("preserves the response ID on status, parser and shape failures without leaking the body", async () => {
    for (const [status, body] of [[409, "private"], [200, "private"], [200, '{"x":"private"}']] as const) {
      send.mockResolvedValueOnce(new Response(body, { status, headers: { "X-Tollarch-Request-Id": "fixture" } }))
      await expect(portalJSON("/admin/api/test", { validate: () => false })).rejects.toMatchObject({
        status, requestId: "fixture", message: expect.not.stringContaining("private"),
      })
    }
    expect(send).toHaveBeenCalledTimes(3)
  })
})
