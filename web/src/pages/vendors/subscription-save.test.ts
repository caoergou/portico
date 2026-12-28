import { afterEach, expect, it, vi } from "vitest"
import { PortalError, portalJSON } from "@/lib/portal"
import { checkSubscriptionSave, saveSubscription } from "./subscription-save"

vi.mock("@/lib/portal", async importOriginal => ({
  ...await importOriginal<typeof import("@/lib/portal")>(), portalJSON: vi.fn(),
}))
const call = vi.mocked(portalJSON)
afterEach(() => call.mockReset())
const account = { id: "studio", revision: 5 }

it.each(["approve", "revoke"] as const)("checks the original %s result after losing the reply", async action => {
  const status = action === "approve" ? "approved" : "revoked"
  call.mockRejectedValueOnce(new PortalError(0, "")).mockResolvedValueOnce({ status, revision: 3 })
  await saveSubscription(account, { action, revision: 2 })
  const [[path, init], [get, options]] = call.mock.calls
  const decision = (init?.body as { subscription_consent: { operation_id: string } }).subscription_consent
  expect(decision).toMatchObject({ action, revision: 2 })
  expect(decision.operation_id).toMatch(/^[0-9a-f]{32}$/)
  expect(get).toBe(path + "/subscription-operations/" + decision.operation_id)
  expect(options?.method ?? "GET").toBe("GET")
  expect(call).toHaveBeenCalledTimes(2)
})

it.each([{ status: "unconfirmed", revision: 0 }, { status: "approved", revision: 2 }, { status: "revoked", revision: 3 }])("never accepts a mismatched result or automatically resends", async result => {
  const refusal = new PortalError(502, "request")
  call.mockRejectedValueOnce(refusal).mockResolvedValueOnce(result)
  await expect(saveSubscription(account, { action: "approve", revision: 2 })).rejects.toBe(refusal)
  expect(call).toHaveBeenCalledTimes(2)
  if (result.status === "unconfirmed") {
    const receipt = { status: "approved", revision: 3 }
    call.mockResolvedValueOnce(result).mockResolvedValueOnce(receipt)
    await expect(checkSubscriptionSave(account.id)).resolves.toEqual(result)
    await expect(checkSubscriptionSave(account.id)).resolves.toEqual(receipt)
    await expect(checkSubscriptionSave(account.id)).resolves.toBeUndefined()
    const [, ...queries] = call.mock.calls
    expect(queries.map(([path]) => path)).toEqual(Array(3).fill(queries[0][0]))
  }
})

it("keeps a version conflict visible without another write", async () => {
  const refusal = new PortalError(409, "request")
  call.mockRejectedValueOnce(refusal)
  await expect(saveSubscription(account, { action: "revoke", revision: 2 })).rejects.toBe(refusal)
  expect(call).toHaveBeenCalledTimes(1)
})

it("recovers the same receipt across a reload when both responses were lost", async () => {
  const storage = new Map<string, string>()
  vi.stubGlobal("sessionStorage", {
    getItem: (key: string) => storage.get(key), setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
  })
  const decision = { action: "approve" as const, revision: 2, preview: "not-for-storage" }
  const offline = new PortalError(0, "")
  call.mockRejectedValueOnce(offline).mockRejectedValueOnce(offline)
  await expect(saveSubscription(account, decision)).rejects.toBe(offline)
  const original = call.mock.calls[1][0]
  expect([...storage.values()].join("")).not.toContain(decision.preview)
  vi.resetModules()
  const next = await import("./subscription-save")
  const second = vi.mocked((await import("@/lib/portal")).portalJSON)
  second.mockClear().mockResolvedValueOnce({ status: "approved", revision: 3 })
  await next.saveSubscription(account, decision)
  expect(second.mock.calls.map(([url]) => url)).toEqual([original])
  expect(storage.size).toBe(0)
  vi.unstubAllGlobals()
})

it("checks the earlier approval before an independent withdrawal", async () => {
  const other = { id: "second", revision: 7 }
  const offline = new PortalError(0, "")
  call.mockRejectedValueOnce(offline).mockRejectedValueOnce(offline)
  await expect(saveSubscription(other, { action: "approve", revision: 5 })).rejects.toBe(offline)
  call.mockResolvedValueOnce({ status: "approved", revision: 6 }).mockResolvedValueOnce({})
  await saveSubscription(other, { action: "revoke", revision: 6 })
  expect(call.mock.calls.map(([, init]) => init?.method ?? "GET")).toEqual(["PUT", "GET", "GET", "PUT"])
  expect(call.mock.calls[2][0]).toBe(call.mock.calls[1][0])
})

it("does not replace an in-flight operation when a review URL is reopened", async () => {
  const original = "a".repeat(32)
  const write = vi.fn()
  vi.stubGlobal("sessionStorage", { getItem: () => original, removeItem: write, setItem: write })
  try {
    call.mockResolvedValueOnce({ status: "unconfirmed", revision: 0 })
    await expect(saveSubscription({ id: "reopened", revision: 5 }, { action: "approve", revision: 2 })).rejects.toBeInstanceOf(Error)
    expect(write).not.toHaveBeenCalled()
    expect(call.mock.calls.map(([path]) => path)).toEqual(["/admin/api/connections/reopened/subscription-operations/" + original])
  } finally { vi.unstubAllGlobals() }
})
