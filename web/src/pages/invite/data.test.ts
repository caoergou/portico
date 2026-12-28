import { afterEach, expect, it, vi } from "vitest"
import { inspectLink, redeemLink } from "./data"

afterEach(() => vi.unstubAllGlobals())

it.each(["invite", "reset"] as const)("checks and consumes a private %s link once", async (kind) => {
  const secret = "link-marker"
  const token = { current: secret }
  const signal = new AbortController().signal
  const info = { email: "test@example.test", group: "<untrusted>" }
  const fetch = vi.fn<typeof window.fetch>()
    .mockResolvedValueOnce(Response.json(info))
    .mockResolvedValueOnce(new Response("redacted", { status: 429 }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }))
  vi.stubGlobal("window", { location: { origin: "https://portal.test" } })
  vi.stubGlobal("fetch", fetch)
  await expect(inspectLink(token, kind, signal)).resolves.toEqual(info)
  expect(fetch.mock.calls[0][1]?.body).toBe(JSON.stringify({ token: secret, kind }))
  await expect(redeemLink(token, kind, "password", signal)).rejects.toMatchObject({ status: 429 })
  expect(fetch).toHaveBeenCalledTimes(2)
  expect(token.current).toBe(secret)
  await redeemLink(token, kind, "password", signal)
  expect(token.current).toBe("")
  await expect(inspectLink(token, kind, signal)).rejects.toMatchObject({ status: 404 })
  await expect(redeemLink(token, kind, "different", signal)).rejects.toMatchObject({ status: 404 })
  expect(fetch).toHaveBeenCalledTimes(3)
  for (const [url, options] of fetch.mock.calls) {
    expect(url).not.toContain(secret)
    expect(options?.method).toBe("POST")
    expect(new Headers(options?.headers).get("Content-Type")).toBe("application/json")
  }
  expect(fetch.mock.calls[2][0]).toBe("https://portal.test/auth/" + (kind === "invite" ? "invite/accept" : "password/reset"))
})
