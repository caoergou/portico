import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { CatalogPicker, ModelFacts } from "./catalog"
import { resetForSort, sortModels, splitCatalogExtras } from "./catalog-list"
import type { Account, Directory, Model, Outcome } from "./contract"
import { AccountDetail, savedRouteFallbackRate } from "./detail"
import { BlockedAddress } from "./actions"
import type { CatalogModel } from "./mainstream"
import { mergeOutcomes, needsRetest, verdict } from "./outcome"
import { OutcomeList } from "./outcomes"
import { Results } from "./results"
import { SelectionBar } from "./selection-bar"

const directory: Directory = { presets: [], protocols: [], groups: [], proxy_profiles: [], channel_status: {} }
function render(children: ReactElement, locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

it("shows the model limits and distinguishes supported, absent and unknown input types", () => {
  const facts = (model: Model) => render(h(ModelFacts, { model }))
  const html = facts({ id: "test", context: 65536, max_output: 8192, tool_call: true, reasoning: true,
    modalities: { input: ["text", "image", "pdf"] }, structured_output: true })
  expect(html).toContain("Context 65,536")
  expect(html).toContain("Maximum output 8,192")
  expect(html).toContain('aria-label="Document input"')
  expect(html).not.toContain("Audio input")
  const unknown = facts({ id: "test", modalities: { input: null }, max_output: null, reasoning: false })
  expect(unknown).toContain('aria-label="Audio input · Unknown"')
  expect(unknown).toContain('aria-label="Document input · Unknown"')
  expect(unknown).toContain("Maximum output —")
  expect(unknown).not.toContain("Reasoning")
})

it("distinguishes a compact model with no listed abilities from missing data for screen readers", () => {
  const facts = (model: Partial<Model>, locale = "en") => render(h(ModelFacts, { model: { id: "test", ...model } }), locale)
  const none = { modalities: { input: ["text"] }, tool_call: false, reasoning: false, structured_output: false }
  expect(facts(none)).toContain('aria-label="None of the listed capabilities are supported"')
  expect(facts(none)).not.toContain("Unknown")
  expect(facts(none, "zh-CN")).toContain('aria-label="不支持所列的任何能力"')
  expect(facts({})).toContain('aria-label="Unknown"')
  expect(facts({}, "zh-CN")).toContain('aria-label="未知"')
  expect(facts({ ...none, reasoning: undefined })).toContain('aria-label="Reasoning · Unknown"')
  expect(facts({ ...none, tool_call: true })).toContain('aria-label="Tool use"')
})

it("names abilities in words, and calls none of them unknown only when that is so", () => {
  const facts = (model: Partial<Model>) => render(h(ModelFacts, { words: true, model: { id: "test", ...model } }))
  const none = { modalities: { input: ["text"] }, tool_call: false, reasoning: false, structured_output: false }
  expect(facts({ ...none, tool_call: true, modalities: { input: ["text", "image"] } })).toContain(">Tool use · Images<")
  expect(facts(none)).not.toContain("Unknown")
  expect(facts({ ...none, reasoning: undefined })).toContain("Unknown")
  expect(facts({ ...none, tool_call: true })).not.toContain('role="img"')
})

const picker = (model: CatalogModel, extra = {}, locale = "en") => render(h(CatalogPicker, {
  base: "", snapshot: [model], selected: [], prices: new Map(), setPrices: vi.fn(), change: vi.fn(), ...extra,
}), locale)

it("clears the earlier group and unticked manual picks when the sort changes", () => {
  expect(resetForSort(new Set(["kept"]), ["kept", "cleared"])).toEqual({ openSelection: undefined, entered: ["kept"] })
  expect(resetForSort(new Set(), ["cleared"])).toEqual({ openSelection: undefined, entered: [] })
  const extras = [{ id: "picked" }, { id: "preset-fallback" }]
  expect(splitCatalogExtras(extras, new Set(["picked"])))
    .toEqual({ added: [{ id: "picked" }], remaining: [{ id: "preset-fallback" }] })
})

it("puts a user-added non-catalog model above recommended rows", () => {
  const model = (id: string): CatalogModel => ({ id, release_date: "2026-01-01", context: 1000, input_per_mtok: 1, output_per_mtok: 2, tool_call: true })
  const html = render(h(CatalogPicker, {
    snapshot: [model("qwen4-max"), model("glm-5")],
    selected: ["custom-model"], base: "", change: vi.fn(), prices: new Map(), setPrices: vi.fn(),
  }))
  const ids = [...html.matchAll(/data-model-id="([^"]+)"/g)].map(match => match[1])
  const titles = (page: string) => [...page.matchAll(/<section aria-label="([^"]*)"/g)].map(match => match[1])
  expect(ids.indexOf("custom-model")).toBeLessThan(ids.indexOf("qwen4-max"))
  expect(titles(html).slice(0, 2)).toEqual(["Not in the catalog", "Recommended"])
  expect(titles(render(h(CatalogPicker, {
    snapshot: [model("qwen4-max")], selected: ["custom-model"], base: "", change: vi.fn(), prices: new Map(), setPrices: vi.fn(),
  }), "zh-CN")).slice(0, 2)).toEqual(["目录之外", "推荐"])
})

it("lets a saved binding win over a draft one", () => {
  const bound: CatalogModel = { id: "ep-bound", release_date: "2026-01-01", input_per_mtok: 0.55, output_per_mtok: 2.19 }
  const html = picker(bound, { selected: ["ep-bound"],
    baseModels: new Map([["ep-bound", "stale-base"]]), savedBaseModels: new Map([["ep-bound", "saved-base"]]), setBaseModels: vi.fn() })
  expect(html).toContain("Base: saved-base")
  expect(html).not.toContain("Base: stale-base")
})

it("lets the editor model list grow with the page on a phone and keeps its own scroll from 640 px", () => {
  const html = picker({ id: "test", release_date: "2026-01-01", input_per_mtok: 1, output_per_mtok: 2 }, { scrollWithPage: true })
  const list = html.match(/<div[^>]*data-testid="vendor-model-list"[^>]*>/)?.[0] ?? ""
  expect(list).toContain('data-state="ready"')
  const classes = (list.match(/class="([^"]*)"/)?.[1] ?? "").split(/\s+/)
  expect(classes).toContain("border-y")
  expect(classes).toContain("sm:max-h-110")
  expect(classes).toContain("sm:overflow-y-auto")
  expect(classes).not.toContain("max-h-110")
  expect(classes).not.toContain("overflow-y-auto")
})

it("keeps the provider detail catalog's own scroll and sticky header on a phone", () => {
  const html = picker({ id: "test", release_date: "2026-01-01", input_per_mtok: 1, output_per_mtok: 2 })
  const list = html.match(/<div[^>]*data-testid="vendor-model-list"[^>]*>/)?.[0] ?? ""
  const classes = (list.match(/class="([^"]*)"/)?.[1] ?? "").split(/\s+/)
  expect(classes).toContain("max-h-110")
  expect(classes).toContain("overflow-y-auto")
  expect(classes).not.toContain("sm:max-h-110")
  const header = html.match(/<div[^>]*class="[^"]*sticky top-0 z-1 flex bg-muted[^"]*"[^>]*>/)?.[0] ?? ""
  expect(header).toContain("sticky top-0 z-1 flex bg-muted")
  expect(header).not.toContain("max-sm:top-(--vendor-page-header)")
})

it("keeps a family header below the sticky page header on a phone instead of under it", () => {
  const html = picker({ id: "test", release_date: "2026-01-01", input_per_mtok: 1, output_per_mtok: 2 }, { scrollWithPage: true })
  const header = html.match(/<div[^>]*class="[^"]*sticky top-0 z-1 flex bg-muted[^"]*"[^>]*>/)?.[0] ?? ""
  expect(header).toContain("max-sm:top-(--vendor-page-header)")
  expect(header).not.toContain("max-sm:static")
})

it("sorts bound models after priced rows when sorting by price", () => {
  const models = [
    { id: "cheap", release_date: "2026-01-01", input_per_mtok: 1, output_per_mtok: 2 },
    { id: "bound", release_date: "2026-01-01", input_per_mtok: 0.1, output_per_mtok: 0.2 },
    { id: "expensive", release_date: "2026-01-01", input_per_mtok: 5, output_per_mtok: 10 },
    { id: "unknown", release_date: "2026-01-01" },
  ]
  expect(sortModels(models, "price").map(m => m.id)[0]).toBe("bound")
  const order = sortModels(models, "price", new Set(["bound"])).map(m => m.id)
  expect(order.slice(0, 2)).toEqual(["cheap", "expensive"])
  expect(order.indexOf("bound")).toBeGreaterThan(order.indexOf("expensive"))
})

it("hides a bound model's own catalog price and suggested rate while keeping an explicit override", () => {
  const bound = { id: "ep-bound", release_date: "2026-08-26", input_per_mtok: 0.55, output_per_mtok: 2.19 }
  const baseModels = new Map([["ep-bound", "base-model"]])
  const html = picker(bound, { selected: ["ep-bound"], baseModels, setBaseModels: vi.fn() })
  expect(html).toContain("Base: base-model")
  expect(html).not.toContain("0.55 / 2.19")
  expect(html).toContain("—")
  const own = picker(bound, { selected: ["ep-bound"], baseModels, setBaseModels: vi.fn(),
    prices: new Map([["ep-bound", { currency: "USD", input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 4_000_000 }]]) })
  expect(own).toContain("3.00 / 4.00")
  expect(own).not.toContain("0.55 / 2.19")
  expect(picker(bound)).toContain("0.55 / 2.19")
  const relay: CatalogModel = { id: "relay-model", name: "Relay", suggested_rate_card: { currency: "USD", input_microdollars_per_1m: 1_500_000, output_microdollars_per_1m: 6_000_000 } }
  expect(picker(relay)).toContain('data-testid="vendor-adopt-suggested-rate"')
  const suggestedBound = picker(relay, { selected: ["relay-model"], baseModels: new Map([["relay-model", "base-model"]]), setBaseModels: vi.fn() })
  expect(suggestedBound).not.toContain('data-testid="vendor-adopt-suggested-rate"')
  expect(suggestedBound).not.toContain("Use detected")
})

it("stops a bound route from falling back to its own model's catalog price", () => {
  const account: Account = {
    id: "a", name: "A", revision: 4, base_url: "https://provider.invalid", default_groups: [], auto_sync: false,
    sync_state: { upstream: [{ id: "orig", input_per_mtok: 99, output_per_mtok: 99, context: 8000 }] },
    deployments: [{ id: "r", name: "R", enabled: true, priority: 1, revision: 1, protocol: "openai-chat",
      public_model: "alias", upstream_model: "orig", base_model: "base-model" }],
  }
  const detail = (route_stats: Directory["route_stats"]) => render(h(AccountDetail, {
    account, directory: { ...directory, channel_status: { r: { state: "ready" } }, route_stats },
    edit: vi.fn(), refresh: vi.fn(), complete: vi.fn(), changed: vi.fn(), saved: vi.fn(),
  }))
  expect(detail({})).not.toContain("99.00")
  expect(detail({ r: { price: { currency: "USD", input: 7, output: 9, source: "base_model", base_model: "base-model" } } }))
    .toContain("$7.00 / $9.00")
  const card = { id: "orig", input_per_mtok: 99, output_per_mtok: 99 }
  expect(savedRouteFallbackRate(card, "base-model", "orig")).toEqual({ currency: "USD" })
  expect(savedRouteFallbackRate(card, undefined, "orig")).toMatchObject({ input_microdollars_per_1m: 99_000_000, output_microdollars_per_1m: 99_000_000 })
  expect(savedRouteFallbackRate(undefined, undefined, "orig")).toEqual({ currency: "USD" })
})

it("shows the release date as precisely as it is known, and the price with its unit", () => {
  const priced = picker({ id: "test", release_date: "2026-08-26", input_per_mtok: 0.55, output_per_mtok: 2.19 })
  expect(priced).toContain(">2026-08-26<")
  expect(priced).toContain("0.55 / 2.19")
  expect(priced).toContain("USD / million tokens")
  const month = picker({ id: "test", release_date: "2026-05", last_updated: "2026-06-01" })
  expect(month).toContain(">2026-05<")
  expect(month).toContain("Unpriced")
  for (const release_date of [undefined, "", "soon", "2026-13", "2026-05-00"]) {
    const unknown = picker({ id: "test", release_date, last_updated: "2026-06-01" })
    expect(unknown).toContain("Release date unknown")
    expect(unknown).not.toContain("2026-")
  }
  expect(picker({ id: "test" }, {}, "zh-CN")).toContain("发布时间未知")
})

it("marks a model the gateway cannot call and keeps it from being ticked", () => {
  const html = picker({ id: "live-voice", gateway_supported: false }, {}, "zh-CN")
  expect(html).toContain("网关暂不支持")
  expect(html).toMatch(/<input[^>]*type="checkbox"[^>]*disabled=""/)
  expect(html).not.toContain("全选当前型号")
  expect(html).not.toContain('data-testid="vendor-price"')
})

it("names a bounded number of picks and counts the rest", () => {
  const ids = Array.from({ length: 60 }, (_, i) => "m" + i)
  const html = render(h(SelectionBar, { selected: ids, names: new Map([["m59", "Model 59"]]), change: vi.fn() }), "zh-CN")
  expect(html.match(/data-chip=/g)).toHaveLength(8)
  expect(html).toContain("Model 59")
  expect(html).toContain("还有 52 个")
  expect(html).toContain("已选 60")
})

it("shows a failed test with the provider's status, or says that there was none", () => {
  const row = (id: string, probe: object): Outcome => ({ public_model: id, upstream_model: id, groups_status: "skipped",
    deployments: [{ protocol: "openai-chat", status: "probe_failed", request_id: "r-" + id, ...probe }] })
  const rows = [
    { public_model: "ok", upstream_model: "ok", groups_status: "applied", deployments: [{ protocol: "openai-chat", status: "enabled", request_id: "r-ok" }] },
    row("bad", { http_status: 400 }), row("lost", {}),
  ]
  const html = render(h(OutcomeList, { rows, directory, desired: [] }), "zh-CN")
  expect(html).toContain("已添加 1 个 · 测试失败 2 个")
  expect(html.indexOf('data-outcome="bad"')).toBeLessThan(html.indexOf('data-outcome="ok"'))
  expect(html).toContain("HTTP 400")
  expect(html).toContain("没有 HTTP 状态码")
  expect(html).toMatch(/\/traces\?id=r-bad">查看报错</)
  expect(html).toMatch(/\/traces\?id=r-ok">查看请求记录</)
  expect(html.match(/data-outcome=/g)).toHaveLength(3)
})

it("keeps every other result when failed models are tested again", () => {
  const probe = (protocol: string, status: string) => ({ protocol, status })
  const rows: Outcome[] = [
    { public_model: "a", upstream_model: "a", groups_status: "applied", deployments: [probe("x", "enabled"), probe("y", "probe_failed")] },
    { public_model: "b", upstream_model: "b", groups_status: "applied", deployments: [probe("x", "enabled")] },
  ]
  expect(rows.map(verdict)).toEqual(["partial", "added"])
  expect(needsRetest(rows)).toEqual(["a"])
  const next = mergeOutcomes(rows, [{ public_model: "a", upstream_model: "a", groups_status: "unchanged", deployments: [probe("y", "reenabled")] }])
  expect(next[0].deployments).toEqual([probe("x", "enabled"), probe("y", "reenabled")])
  expect(next[0].groups_status).toBe("applied")
  expect(next[1]).toBe(rows[1])
  expect(verdict({ ...rows[0], deployments: [probe("x", "future_state")] })).toBe("unknown")
})

function savedRow(catalog: Model | null, live?: Model) {
  const account: Account = {
    id: "a", name: "A", revision: 4, base_url: "https://provider.invalid", default_groups: [], auto_sync: false,
    sync_state: live && { upstream: [live] },
    deployments: [{ id: "r", name: "R", enabled: true, priority: 1, revision: 1, protocol: "openai-chat",
      public_model: "alias", upstream_model: "one" }],
  }
  const html = render(h(AccountDetail, {
    account, directory: { ...directory, channel_status: { r: { state: "ready", catalog_model: catalog } } },
    edit: vi.fn(), refresh: vi.fn(), complete: vi.fn(), changed: vi.fn(), saved: vi.fn(),
  }))
  const start = html.indexOf("<li ")
  return html.slice(start, html.indexOf("</ul>", start))
}

it("prefers positive live limits and exact input modalities, falling back to the route catalog per field", () => {
  const catalog = { id: "one", context: 1000000, max_output: 32768, modalities: { input: ["pdf"] }, tool_call: true }
  const live = { id: "one", context: 131072, max_output: 8192, modalities: { input: ["audio"] }, tool_call: false }
  const row = savedRow(catalog, live)
  expect(row).toContain("Context 131,072")
  expect(row).toContain("Maximum output 8,192")
  expect(row).toContain('aria-label="Audio input"')
  expect(row).not.toMatch(/Document input|Tool use|1,000,000|32,768/)
  expect(savedRow(catalog)).toContain("Context 1,000,000")
  expect(savedRow(catalog, { ...live, max_output: null })).toContain("Maximum output 32,768")
  expect(savedRow(catalog)).toContain('aria-label="Document input"')
  const other = { ...catalog, id: "alias" }
  expect(savedRow(other, other)).not.toMatch(/1,000,000|32,768|aria-label="Document input"/)
  expect(savedRow(null, other)).toContain("Context —")
})

it("counts failed models once and excludes their passing routes from the enabled totals", () => {
  const results: Outcome[] = [
    ["enabled", "enabled"], ["reenabled", "existing", "disabled"], ["probe_failed", "probe_failed"],
    ["enabled", "probe_failed"], ["staged"],
  ].map((states, i) => ({
    public_model: "name" + i, upstream_model: "model" + i, groups_status: "unchanged",
    deployments: states.map((status, j) => ({ status, protocol: "p" + j, request_id: "trace-" + i + "-" + j })),
  }))
  const page = h(Results, { reports: [{ name: "A", results }], directory, done: vi.fn() })
  const html = render(page)
  expect(html).toContain("Enabled models (2) · Enabled routes (3) · Failed models (2)")
  expect(html).toContain("/traces?id=trace-3-0")
  expect(html).toContain("/traces?id=trace-3-1")
  expect(render(page, "zh-CN")).toContain("已启用 2 个模型（3 条线路），失败 2 个模型。")
})

it.each([
  { states: [] }, { states: ["future_state"] }, { states: ["enabled", "future_state"] },
  { states: ["activation_unknown"] },
])("withholds totals when a result is incomplete ($states)", ({ states }) => {
  const results: Outcome[] = [["enabled"], states].map((statuses, index) => ({
    public_model: "name" + index, upstream_model: "model" + index, groups_status: "unchanged",
    deployments: statuses.map((status, i) => ({ status, protocol: "p" + i, request_id: "id-" + index + "-" + i })),
  }))
  const page = h(Results, { reports: [{ name: "A", results }], directory, done: vi.fn() })
  const html = render(page)
  expect(html).not.toMatch(/Enabled models \(|Failed models \(|future_state/)
  expect(html).toContain("Some results are unknown")
  expect(html).toContain("/traces?id=id-0-0")
  expect(html).toContain("name1")
  expect(render(page, "zh-CN")).toContain("部分结果未知")
})

it("shows each figure once: price on the row, requests and speed in the per-model table", () => {
  const account: Account = {
    id: "a", name: "A", revision: 4, base_url: "https://provider.invalid", default_groups: [], auto_sync: false,
    deployments: [
      { id: "r1", name: "R1", enabled: true, priority: 1, revision: 1, protocol: "openai-chat", public_model: "m1", upstream_model: "m1" },
      { id: "r2", name: "R2", enabled: true, priority: 1, revision: 1, protocol: "openai-chat", public_model: "m2", upstream_model: "m2" },
    ],
  }
  const html = render(h(AccountDetail, {
    account,
    stats: { upstream_id: "a", requests: 12, success_rate: 1, succeeded: 12, failed: 0, cost: {}, pending_cost_rows: 0, models: [
      { upstream_model: "m1", speed_samples: 5, ttft_p50_ms: 310, output_tps_p50: 84.2 },
    ] },
    directory: {
      ...directory,
      channel_status: { r1: { state: "ready" }, r2: { state: "ready" } },
      route_stats: {
        r1: { requests: 12, success_rate: 1, succeeded: 12, failed: 0, speed_samples: 5, ttft_p50_ms: 310, output_tps_p50: 84.2, price: null },
        r2: { requests: 0, speed_samples: 0, price: null },
      },
    },
    edit: vi.fn(), refresh: vi.fn(), complete: vi.fn(), changed: vi.fn(), saved: vi.fn(),
  }))
  expect(html).toContain("5 of 20 samples")
  expect(html).not.toContain("310 ms")
  expect(html).not.toMatch(/TTFT|TPS|Attempts|P95/)
  expect(html.match(/data-testid="vendor-model-metrics"/g)).toHaveLength(1)
})

it("collapses outbound intranet blocks into one clear saved-disabled outcome without stacked sync errors", () => {
  const savedAccount: Account = {
    id: "local-vllm", name: "Local vLLM", revision: 1, base_url: "http://127.0.0.1:8000/v1",
    default_groups: [], auto_sync: false, deployments: [],
  }
  const results: Outcome[] = [{
    public_model: "qwen3", upstream_model: "qwen3", groups_status: "skipped",
    deployments: [{ status: "probe_failed", protocol: "openai-chat", request_id: "req-ssrf-1", error: { type: "egress_address_blocked" } } as never],
  }]
  const page = h(Results, {
    reports: [{ name: "Local vLLM", account: savedAccount, results, syncError: new BlockedAddress(502, "req-sync-1") }],
    directory, done: vi.fn(),
  })
  const zh = render(page, "zh-CN")
  expect(zh).toContain("供应商已保存，线路暂保持停用")
  expect(zh).toContain("TOLLARCH_EGRESS_ALLOW_CIDRS")
  expect(zh).not.toContain("刷新失败")
  expect(zh).not.toContain("请求未完成")
  expect(zh).not.toContain("已启用 0 个模型")
})
