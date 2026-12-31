import { afterEach, expect, it, vi } from "vitest"
import { backupFile, createAdmin, setupMessage } from "./data"

const signal = new AbortController().signal
function gateway() {
  const fetch = vi.fn<typeof window.fetch>()
  vi.stubGlobal("window", { location: { origin: "https://portal.test" } })
  vi.stubGlobal("fetch", fetch)
  return fetch
}

afterEach(() => vi.unstubAllGlobals())

it("submits only setup fields to the current origin and honors the backup flag", async () => {
  const fetch = gateway().mockResolvedValue(Response.json({ backup_available: false }))
  const fields = new FormData()
  fields.set("token", "fixture")
  fields.set("email", "admin@example.test")
  fields.set("password", "test-password")
  fields.set("extra", "unwanted")
  expect(await createAdmin(fields, signal)).toBe(false)
  expect(fetch).toHaveBeenCalledTimes(1)
  const [url, req] = fetch.mock.calls[0]
  expect(url).toBe("https://portal.test/setup")
  expect(req?.method).toBe("POST")
  expect(new Headers(req?.headers).get("Content-Type")).toBe("application/json")
  expect(JSON.parse(String(req?.body))).toEqual({
    publicURL: "https://portal.test", name: "", token: "fixture", email: "admin@example.test", password: "test-password",
  })
})

it.each([
  [403, "invalid_origin", "setup.origin"],
  [403, "invalid_token", "setup.code"],
  [410, "token_expired", "setup.expired"],
  [429, "try_later", "signin.wait"],
  [200, "unexpected", "setup.failed"],
] as const)("retains the ID but no server message for %s / %s", async (status, type, expected) => {
  const fetch = gateway().mockResolvedValue(Response.json({ error: { type, message: "sensitive" } }, {
    status, headers: { "X-Tollarch-Request-Id": "fixture-id" },
  }))
  const err = await createAdmin(new FormData(), signal).catch((e: unknown) => e)
  expect(err).toMatchObject({ status, requestId: "fixture-id" })
  expect(String(err)).not.toContain("sensitive")
  expect(setupMessage(err as Error)).toBe(expected)
  expect(fetch).toHaveBeenCalledTimes(1)
})

it("accepts only a nonempty binary download with an explicit user action", async () => {
  const fetch = gateway().mockResolvedValueOnce(Response.json({ error: "unavailable" }))
    .mockResolvedValueOnce(new Response("fixture", { headers: { "Content-Type": "application/octet-stream" } }))
  await expect(backupFile(signal)).rejects.toMatchObject({ status: 200 })
  expect(fetch).toHaveBeenCalledTimes(1)
  expect((await backupFile(signal)).size).toBe(7)
  expect(fetch.mock.calls[1][0]).toBe("https://portal.test/setup/backup")
  expect(fetch.mock.calls[1][1]?.body).toBe("{}")
})

it.each([
  ["1", 1, "setup.wait"],
  ["2", 2, "setup.wait"],
  ["0", undefined, "signin.wait"],
  ["not-a-number", undefined, "signin.wait"],
] as const)("maps 429 Retry-After %s to %s", async (header, retryAfter, expected) => {
  gateway().mockResolvedValue(Response.json({ error: { type: "try_later", message: "Wait" } }, {
    status: 429, headers: { "X-Tollarch-Request-Id": "fixture-id", "Retry-After": header },
  }))
  const err = await createAdmin(new FormData(), signal).catch((e: unknown) => e)
  expect(err).toMatchObject({ status: 429, requestId: "fixture-id", retryAfter })
  expect(setupMessage(err as Error)).toBe(expected)
})
