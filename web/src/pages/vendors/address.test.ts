import { afterEach, expect, it, vi } from "vitest"
import { protocolAddress } from "./account"
import { save, savePrice, setPaused } from "./actions"
import type { Account, Route } from "./contract"

const native = "https://generativelanguage.googleapis.com/v1beta"
const chat = native + "/openai"
const draft = {
  base_url: native, name: "Test", provider: "gemini", weight: 1, default_groups: [],
  credential_env: "", icon: "", proxy: "system", auto_sync: false,
}
const route: Route = {
  id: "a", name: "A", protocol: "openai-chat", public_model: "A", upstream_model: "Alpha",
  enabled: true, revision: 7, priority: 0,
}
const account: Account = { ...draft, id: "test", revision: 2, deployments: [route] }

function recorder() {
  vi.stubGlobal("window", { location: { origin: "https://gateway.invalid" } })
  const writes: Account[] = []
  vi.stubGlobal("fetch", async (_url: string, init: RequestInit) => {
    const body = JSON.parse(String(init.body))
    writes.push(body)
    return Response.json({ ...body, revision: body.revision + 1 })
  })
  return writes
}

afterEach(() => vi.unstubAllGlobals())

it("switches only the official paths on an explicit custom protocol change", () => {
  expect(protocolAddress(chat + "/", "gemini")).toBe(native)
  expect(protocolAddress(native, "openai-chat")).toBe(chat)
  for (const url of ["https://relay.invalid/v1beta", native + "?key=bad", native + "/custom"])
    expect(protocolAddress(url, "openai-chat")).toBe(url)
})

it("checks every effective path before writing even when a route is disabled", () => {
  const writes = recorder()
  const upper = "HTTPS://GENERATIVELANGUAGE.GOOGLEAPIS.COM:443/v1beta/"
  expect(() => save(account, { ...draft, base_url: upper }, "")).toThrow()
  const bad = { ...route, enabled: false, base_path: "/v1beta" }
  expect(() => save({ ...account, deployments: [bad] }, { ...draft, base_url: chat }, "")).toThrow()
  const wrong = { ...route, id: "b", protocol: "gemini", base_path: "/v1beta/openai/" }
  expect(() => save({ ...account, deployments: [{ ...route, base_path: "/v1beta/openai" }, wrong] }, draft, "")).toThrow()
  expect(() => save(undefined, { ...draft, provider: "custom" }, "token")).toThrow()
  expect(() => save(undefined, { ...draft, provider: "custom", base_url: chat }, "token", false,
    { protocol: "gemini", models: ["Alpha"] })).toThrow()
  expect(() => save(undefined, draft, JSON.stringify({ type: "service_account" }))).toThrow()
  expect(writes).toEqual([])
})

it("keeps mixed protocols, custom proxies, preset expansion and emergency pause intact", async () => {
  const writes = recorder()
  const routes = [{ ...route, base_path: "/v1beta/openai" }, { ...route, id: "b", protocol: "gemini" }]
  await save({ ...account, deployments: routes }, draft, "")
  expect(writes[0].deployments).toEqual(routes)
  const proxy = "https://proxy.invalid/v1beta"
  await save({ ...account, provider: "lab", base_url: proxy }, { ...draft, provider: "lab", base_url: proxy }, "")
  expect(writes[1].base_url).toBe(proxy)
  await save(undefined, draft, "token")
  expect(writes[2].deployments).toEqual([])
  await setPaused(account)
  expect(writes[3].deployments[0].enabled).toBe(false)
})

it("omits unchanged route prices on rename and writes intentional edits with the route revision", async () => {
  const writes = recorder()
  const price = { currency: "USD", input_microdollars_per_1m: 270049 }
  const row = { ...route, rate_card: price }
  const saved = { ...account, base_url: chat, deployments: [row] }
  await save(saved, { ...draft, base_url: chat, name: "Renamed" }, "")
  expect(writes[0].deployments).toEqual([route])
  expect(row.rate_card).toEqual(price)
  await savePrice(saved, row, { ...price, output_microdollars_per_1m: 0 })
  expect(writes[1].deployments[0]).toEqual({ ...route, rate_card: { ...price, output_microdollars_per_1m: 0 } })
})
