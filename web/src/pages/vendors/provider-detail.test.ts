import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { CatalogPicker } from "./catalog"
import { SORTS, partitionCatalog, sortModels } from "./catalog-list"
import { AccountDetail } from "./detail"
import { ProviderPicker } from "./options"

function render(children: ReactElement) {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

it("names the provider in the page header and offers one clear path to add models with multi-group selection", () => {
  const html = render(h(AccountDetail, {
    fullPage: true, back: { href: "/vendors", label: "All providers", onClick: vi.fn() },
    account: { id: "a", name: "Lab A", base_url: "https://lab.invalid", revision: 1, auto_sync: false, default_groups: ["eng"],
      deployments: [{ id: "r", name: "R", enabled: true, priority: 1, revision: 1, protocol: "openai-chat",
        public_model: "alias", upstream_model: "one" }] },
    directory: { presets: [], protocols: [], groups: [{ name: "eng", admin: false }, { name: "ops", admin: false }], proxy_profiles: [], channel_status: { r: { state: "ready" } },
      health_verdict: { state: "healthy", from: "2026-12-23T08:00:00Z", to: "2026-12-24T08:00:00Z", provider_requests: 40, provider_failures: 1, failure_rate: 0.025, providers: [
        { connection: "a", name: "Lab A", state: "working", models: 1, failing: 0, requests: 40, failures: 1, failure_rate: 0.025, p50_latency_ms: null, p95_latency_ms: null }] } },
    edit: vi.fn(), refresh: vi.fn(), complete: vi.fn(), changed: vi.fn(), saved: vi.fn(),
  }))
  expect(html.match(/Add from directory/g)).toHaveLength(1)
  expect(html).toContain('data-testid="vendor-add-models"')
  // Another public name is a detail of adding, below the directory.
  expect(html.indexOf('href="/models?connection=a"')).toBeGreaterThan(html.indexOf('data-testid="vendor-manual-details"'))
  expect(html.match(/href="\/models\?connection=a"/g)).toHaveLength(1)
  expect(html).not.toContain('opacity-0 transition-opacity group-hover:opacity-70')
  const header = html.match(/<header.*?<\/header>/)?.[0]
  expect(header).toContain('href="/vendors"')
  expect(header).toMatch(/<h1[^>]*>Lab A<\/h1>/)
  expect(header).toContain("Working")
  expect(header).toContain("1 of 40 requests failed in the last 24 hours (2.5%)")
  // The status stays on one line on a phone, where the failure link wraps its text instead of its row.
  expect(header).toContain('<span class="flex min-w-0 items-center gap-x-3">')
  expect(header).toContain('href="/traces?status=provider_failure&amp;type=model&amp;account=a&amp;from=2026-12-23T08%3A00%3A00Z&amp;to=2026-12-24T08%3A00%3A00Z"')
  expect(header).toContain("Edit provider")
})

it("renders the multi-group picker when adding models on the provider catalog tab", () => {
  const html = render(h(AccountDetail, {
    fullPage: true, back: { href: "/vendors", label: "All providers", onClick: vi.fn() },
    account: { id: "a", name: "Lab A", base_url: "https://lab.invalid", revision: 1, auto_sync: false, default_groups: ["eng"], deployments: [] },
    directory: { presets: [], protocols: [], groups: [{ name: "eng", admin: false }, { name: "ops", admin: false }], proxy_profiles: [], channel_status: {} },
    edit: vi.fn(), refresh: vi.fn(), complete: vi.fn(), changed: vi.fn(), saved: vi.fn(),
  }))
  expect(html).toContain('data-testid="vendor-scope"')
  expect(html).toContain('data-group-remove="eng"')
})

it("offers official and compatible APIs before the provider presets", () => {
  const presets = [{ id: "lab", name: "Lab", group: "vendor", model_catalog: true, deployments: [] }]
  const picker = (current: string) => render(h(ProviderPicker, { presets, current, change: vi.fn() }))
  expect(picker("lab")).toMatch(/Official API.*Compatible API.*name="preset"/)
  expect(picker("")).not.toContain('name="preset"')
})

const models = [
  { id: "gpt-old", retired: true, release_date: "2030", input_per_mtok: 0.01 },
  { id: "gpt-regular", release_date: "2029", input_per_mtok: 2 },
  { id: "qwen4-max", release_date: "2028", input_per_mtok: 1, output_per_mtok: 2, context: 1000 },
]

it.each(SORTS)("keeps retired rows out of active groups when sorting by %s", sort => {
  const { featured, regular, retired } = partitionCatalog(sortModels(models, sort), sort, new Map([["qwen4-max", "flagship"]]))
  expect(retired.map(m => m.id)).toEqual(["gpt-old"])
  expect([...featured, ...regular].map(m => m.id)).toEqual(sort === "newest" ? ["gpt-regular", "qwen4-max"] : ["qwen4-max", "gpt-regular"])
})

it("shows an added non-catalog model above recommendations and keeps every retired row at the end in a closed, counted group", () => {
  const html = render(h(CatalogPicker, {
    snapshot: [...models, { id: "other", status: "retired" }, { id: "last", status: "deprecated" }],
    configured: new Set(["other"]), selected: ["typed"], base: "", change: vi.fn(), prices: new Map(), setPrices: vi.fn(),
  }))
  const ids = [...html.matchAll(/data-model-id="([^"]+)"/g)].map(match => match[1])
  expect(ids.slice(0, 3)).toEqual(["typed", "qwen4-max", "gpt-regular"])
  const titles = [...html.matchAll(/<section aria-label="([^"]*)"/g)].map(match => match[1])
  expect(titles.slice(0, 2)).toEqual(["Not in the catalog", "Recommended"])
  expect(ids.slice(3).sort()).toEqual(["gpt-old", "last", "other"])
  const group = html.slice(html.lastIndexOf("<details"), html.lastIndexOf("</details>"))
  expect(group).not.toMatch(/^<details[^>]* open/)
  expect(group).toMatch(/<summary[^>]*>.*Retired.*>3<\/span><\/summary>/)
  expect(group.match(/data-model-id=/g)).toHaveLength(3)
})
