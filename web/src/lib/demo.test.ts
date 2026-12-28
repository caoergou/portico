import { expect, it, onTestFinished, vi } from "vitest"
import { portalJSON, portalFetch, responseError } from "./portal"
import { demoTarget } from "./demo"

it("keeps the request and the dates of the member's period", async () => {
  const path = await demoTarget("/usage?range=days30&record=req-42", true, "UTC")
  const url = new URL(path, "https://demo.invalid")
  expect(url.pathname).toBe("/traces")
  expect(url.searchParams.get("id")).toBe("req-42")
  expect(url.searchParams.get("from")).toBeTruthy()
  expect(await demoTarget(path, false, "UTC")).toBe("/usage?record=req-42&range=days30")
  expect(await demoTarget("/usage?view=sessions&range=month", true, "UTC")).toContain("/traces?view=sessions&range=month")
})

it("never transfers an untrusted return path or an admin-only page", async () => {
  for (const path of ["https://foreign.invalid", "//foreign.invalid", "/\\foreign", "/%5Cforeign", "/%2fforeign",
    "/usage%2F%2Fevil", "/traces/../usage", "/usage?record=" + "a".repeat(2049), "/people", "/usage?next=//foreign"]) {
    expect(await demoTarget(path, false, "UTC")).toBe("/")
  }
})

vi.mock("./demo-version", () => ({ demoVersion: "test" }))

it("shows only demo refusals and preserves the code for the form", async () => {
  onTestFinished(() => { vi.unstubAllGlobals() })
  const removeAttribute = vi.fn()
  const dataset = {}
  vi.stubGlobal("window", { location: { origin: "https://demo.invalid" } })
  vi.stubGlobal("document", { getElementById: (id: string) => id === "demo-refusal" ? { removeAttribute, dataset } : null })
  for (const code of ["not_entitled", "public_demo_not_available"]) {
    vi.stubGlobal("fetch", async () => Response.json({ error: { code } }, { status: 403 }))
    await expect(portalJSON("/portal/api/keys", { method: "POST", body: {} })).rejects.toMatchObject({ status: 403, code })
    expect(removeAttribute).toHaveBeenCalledTimes(code === "not_entitled" ? 0 : 1)
  }
  for (const [code, status] of [["public_demo_full", 403], ["public_demo_day_limit", 503], ["public_demo_visitor_limit", 429]] as const) {
    vi.stubGlobal("fetch", async () => Response.json({ error: { code } }, { status }))
    await expect(portalJSON("/portal/api/me")).rejects.toMatchObject({ status, code })
    expect(dataset).toEqual({ reason: code })
    expect(responseError(await portalFetch("/admin/api/audit.csv")).code).toBe(code)
  }
})

it("opens the administrator demo on 30 UTC days even on the first", async () => {
  vi.useFakeTimers()
  onTestFinished(() => { vi.useRealTimers() })
  vi.setSystemTime(new Date("2027-01-01T00:30:00Z"))
  for (const path of ["/", "/connect", "/keys", "/cli", "//foreign.invalid"]) {
    expect(await demoTarget(path, true, "UTC")).toBe("/overview?from=2026-12-03&to=2027-01-01")
  }
  expect(await demoTarget("/", false, "UTC")).toBe("/")
})
