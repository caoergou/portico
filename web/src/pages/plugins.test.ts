import { describe, expect, it } from "vitest"
import { selectedPreset, inventory, pluginFilter, pluginMatches, validCatalog } from "./plugin-catalog"

const usage = {
  id: "studio.usage", package: "studio", entry_id: "usage", name: "Studio", kind: "provider", subtype: "subscription",
  contract: 1, vendor: "vendor", product: "team", regions: ["global"], aliases: ["日报"], publisher: "Example",
  reviewed: "2026-12-01", version: "2.0.0", terms: "https://example.org/legal", digest: "a".repeat(64),
  origin: "b".repeat(64), capabilities: { "usage.read": { driver: "local-report-v1", source: "export" } },
} as const
const catalog = {
  revision: 1, unavailable: false, installed: {}, bindings: {}, managed: [{ id: "model", name: "Model", kind: "model" as const }],
  catalog: { configured: true, rejected: 0, offers: [{ ...usage, regions: [...usage.regions], aliases: [...usage.aliases] }] },
}

describe("plugin discovery", () => {
  it("keeps the plugin catalog independent and filters the subscription subtype under providers", () => {
    expect(validCatalog(catalog)).toBe(true)
    expect(pluginFilter("?kind=subscription")).toEqual({ kind: "", subtype: "" })
    const filter = pluginFilter("?kind=provider&subtype=subscription")
    expect(filter).toEqual({ kind: "provider", subtype: "subscription" })
    const [row, model] = inventory(catalog)
    for (const term of ["日报", "订阅", "供应商", "vENdor", "team", "global", "example"]) {
      expect(pluginMatches(row, filter, term, "供应商", "订阅")).toBe(true)
    }
    expect(pluginMatches(model, filter, "", "模型", "")).toBe(false)
    expect(pluginMatches(row, pluginFilter(""), "模型", "供应商", "订阅")).toBe(false)
  })

  it("accepts an HTTPS scheme in any case without blocking other catalog entries", () => {
    const withTerms = (terms: string) => ({ ...catalog, catalog: { ...catalog.catalog, offers: [
      ...catalog.catalog.offers, { ...catalog.catalog.offers[0], id: "studio.daily", entry_id: "daily", terms },
    ] } })
    const mixed = withTerms("HtTpS://example.org/terms")
    expect(validCatalog(mixed)).toBe(true)
    expect(inventory(mixed).map(row => row.id)).toEqual(["studio.usage", "studio.daily", "model"])
    expect(validCatalog(withTerms("http://example.org/terms"))).toBe(false)
    expect(validCatalog(withTerms("https:example.org/terms"))).toBe(false)
  })

  it("retains type when missing and refuses another signer for the same version", () => {
    const installed = { [usage.id]: { ...usage, enabled: true, origin: "c".repeat(64) } }
    const [row] = inventory({ ...catalog, installed })
    expect(row.offer).toBeUndefined()
    expect(row).toMatchObject({ kind: "provider", subtype: "subscription", installed: { enabled: true } })
    const [missing] = inventory({ ...catalog, installed, catalog: { ...catalog.catalog, offers: [] } })
    expect(missing.subtype).toBe("subscription")
  })
})

describe("reviewed host presets", () => {
  const offer = {
    ...catalog.catalog.offers[0], id: "studio.plan", entry_id: "plan", vendor: "tencent-tokenhub",
    capabilities: { inference: { driver: "host-preset", preset: "tencent-token-plan" } } as const,
    host_preset: { plan: "tencent-tokenhub/Guangzhou Token Plan", protocol: "openai-chat", endpoint: "https://tokenhub.tencentmaas.com/plan/v3" },
  }
  const book = { ...catalog, catalog: { ...catalog.catalog, offers: [offer] } }
  it("recognizes an individual preset and refuses missing targets and mixed capabilities", () => {
    expect(validCatalog(book)).toBe(true)
    for (const invalid of [
      { ...offer, host_preset: undefined },
      { ...offer, host_preset: { ...offer.host_preset, endpoint: "http://example.org/" } },
      { ...offer, capabilities: { ...offer.capabilities, ...usage.capabilities } },
    ]) expect(validCatalog({ ...book, catalog: { ...book.catalog, offers: [invalid] } })).toBe(false)
  })

  it("offers a separate version review only within one signed identity and permission", () => {
    const current = { ...offer, permission: "inference" as const, activation: 1, enabled: true, digest: "f".repeat(64), declaration: offer }
    const change = (values: object) => inventory({
      ...book, installed: { [offer.id]: { ...current, ...values } },
    })[0]
    expect(change({})).toHaveProperty("replacement", offer)
    expect(change({})).not.toHaveProperty("offer", offer)
    for (const different of [{ origin: "3".repeat(64) }, { permission: "usage.read" }, { publisher: "Another signer" }]) {
      expect(change(different)).not.toHaveProperty("replacement", offer)
    }
  })
})

it("resolves only a current provider link for the exact host plan", () => {
  const o = {
    ...catalog.catalog.offers[0], id: "studio.plan", entry_id: "plan",
    capabilities: { inference: { driver: "host-preset", preset: "approved" } } as const,
    host_preset: { plan: "vendor/Team", protocol: "openai-chat", endpoint: "https://example.org/plan" },
  }
  const current = { ...o, permission: "inference" as const, activation: 4, enabled: true, declaration: o }
  const data = { ...catalog, installed: { [o.id]: current }, catalog: { ...catalog.catalog, offers: [o] },
    dependencies: { [o.id]: { preview: "f".repeat(64), connections: [] } } }
  const plan = { id: o.host_preset.plan, base: o.host_preset.endpoint }
  const link = "?plugin=studio.plan&activation=4"
  expect(selectedPreset(data, link, plan)?.name).toBe("Studio")
  expect(selectedPreset(data, link, { ...plan, base: "https://example.org/v1" })).toBeUndefined()
  expect(selectedPreset(data, link, { ...plan, id: "other/Team" })).toBeUndefined()
  expect(selectedPreset(data, link.replace("4", "2"), plan)).toBeUndefined()
  expect(selectedPreset(data, link + "&plugin=another.id", plan)).toBeUndefined()
  expect(selectedPreset({ ...data, installed: { [o.id]: { ...current, enabled: false } } }, link, plan)).toBeUndefined()
})
