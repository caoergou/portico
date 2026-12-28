import { readFileSync } from "node:fs"
import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { IconPicker } from "./artwork"
import { CatalogPicker } from "./catalog"
import { modelFamilies, releaseDate, sortModels } from "./catalog-list"
import type { Preset } from "./contract"
import { type CatalogModel, hasLimits, hasPrice, isChatCapableModel, isDatedSnapshot, localizeRegionLabel, matchesProviderIdOrName, matchesProviderQuery, providerDisplayName, recommendModels } from "./mainstream"
import { EndpointFields, ProviderPicker } from "./options"

const render = (children: ReactElement, locale = "en") => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

const qwenPreset: Preset = {
  id: "qwen", name: "Alibaba Cloud Model Studio", group: "cloud", model_catalog: true,
  deployments: [
    { model: "qwen-plus", protocol: "openai-chat", base_url: "https://{workspace}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" },
    { model: "qwen-plus", protocol: "openai-chat", base_url: "https://{workspace}.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1" },
  ],
}
const samplePresets: Preset[] = [
  ["deepseek", "DeepSeek", "vendor"], ["openai", "OpenAI", "vendor"], ["anthropic", "Anthropic", "vendor"],
  ["gemini", "Google Gemini", "vendor"], ["openrouter", "OpenRouter", "aggregator"], ["volcengine", "Volcengine Ark", "cloud"],
  ["zhipuai", "Zhipu AI", "vendor"], ["siliconflow-cn", "SiliconFlow", "aggregator"], ["qianfan", "Baidu Qianfan", "cloud"],
  ["tencent-tokenhub", "Tencent Cloud TokenHub", "cloud"], ["moonshotai-cn", "Kimi", "vendor"], ["minimax-cn", "MiniMax", "vendor"],
].map(([id, name, group]) => ({ id, name, group, model_catalog: true, deployments: [] }))
samplePresets.splice(4, 0, qwenPreset)

describe("provider/region localization and mainstream catalog curation", () => {
  it("localizes Chinese provider and region names in zh-CN while rendering clean human-readable English labels in en", () => {
    for (const [id, enName, zhName] of [
      ["qwen", "Alibaba Cloud Model Studio", "阿里云百炼"], ["alibaba", "Alibaba Cloud Model Studio", "阿里云百炼"],
      ["alibaba-cn", "Alibaba Cloud Model Studio", "阿里云百炼"], ["volcengine", "Volcengine Ark", "火山方舟"],
      ["zhipuai", "Zhipu AI", "智谱 AI"], ["siliconflow-cn", "SiliconFlow", "硅基流动"],
      ["qianfan", "Baidu Qianfan", "百度智能云千帆"], ["tencent-tokenhub", "Tencent Cloud TokenHub", "腾讯云 TokenHub"],
      ["moonshotai-cn", "Kimi", "月之暗面 Kimi"], ["minimax-cn", "MiniMax", "MiniMax 稀宇"],
      ["openai", "OpenAI", "OpenAI"], ["deepseek", "DeepSeek", "DeepSeek"],
    ] as const) expect(providerDisplayName(id, enName, "zh-CN")).toBe(zhName)
    for (const p of samplePresets) expect(providerDisplayName(p.id, p.name, "en")).toBe(p.name)

    const zhPicker = render(h(ProviderPicker, { presets: samplePresets, current: "qwen", change: vi.fn() }), "zh-CN")
    expect(zhPicker).toContain("阿里云百炼")
    expect(zhPicker).toContain("火山方舟")
    expect(zhPicker).not.toContain("Alibaba Cloud Model Studio")
    expect(render(h(ProviderPicker, { presets: samplePresets, current: "qwen", change: vi.fn() }), "en")).toContain("Alibaba Cloud Model Studio")

    const zhBrands = render(h(IconPicker, { presets: samplePresets, provider: "qwen", icon: "brand:qwen", choose: vi.fn(), busy: vi.fn() }), "zh-CN")
    expect(zhBrands).toContain('title="阿里云百炼"')
    expect(zhBrands).toContain('title="火山方舟"')

    // The closed dropdown names the current region.
    for (const [i, zh, en, raw] of [
      [0, "华北 2（北京）", "China (Beijing)", "cn-beijing.maas.aliyuncs.com"], [1, "新加坡", "Singapore", "ap-southeast-1.maas.aliyuncs.com"],
    ] as const) {
      const region = (locale: string) => render(h(EndpointFields, { preset: qwenPreset, pattern: qwenPreset.deployments[i].base_url, workspace: "", project: "", choose: vi.fn() }), locale)
      expect(region("zh-CN")).toContain(zh)
      expect(region("en")).toContain(en)
      expect(region("zh-CN") + region("en")).not.toContain(`>${raw}<`)
    }
    for (const [raw, zh] of [
      ["China", "中国内地"], ["Global", "全球"], ["Standard", "标准端点"], ["Coding Plan", "Coding 套餐"],
      ["Guangzhou", "华南 1（广州）"], ["Singapore", "新加坡"], ["Guangzhou Token Plan", "广州 Token 套餐"], ["Singapore Token Plan", "新加坡 Token 套餐"],
    ] as const) {
      expect(localizeRegionLabel(raw, "zh-CN")).toBe(zh)
      expect(localizeRegionLabel(raw, "en")).toBe(raw)
    }
  })

  it("matches bilingual provider queries and brand/model-family aliases across preset and raw ID helpers", () => {
    const byId = new Map(samplePresets.map((p) => [p.id, p]))
    for (const [id, queries] of [
      ["qwen", ["百炼", "通义", "千问", "阿里", "dashscope", "bailian", "Model Studio"]],
      ["volcengine", ["火山", "豆包", "doubao", "ark", "Volcengine"]],
      ["zhipuai", ["智谱", "清言", "glm", "bigmodel"]], ["siliconflow-cn", ["硅基", "siliconflow"]],
      ["qianfan", ["百度", "千帆", "文心", "ernie"]], ["tencent-tokenhub", ["腾讯", "混元", "hunyuan", "tokenhub"]],
      ["moonshotai-cn", ["月之暗面", "moonshot", "kimi"]], ["minimax-cn", ["稀宇", "minimax"]],
      ["deepseek", ["深度求索", "deepseek"]],
    ] as const) for (const q of queries) expect(matchesProviderQuery(byId.get(id)!, q, "zh-CN"), `${id} <- ${q}`).toBe(true)
    expect(matchesProviderIdOrName("alibaba-cn", "alibaba-cn", "百炼", "zh-CN")).toBe(true)
    expect(matchesProviderIdOrName("alibaba", "alibaba", "通义", "zh-CN")).toBe(true)
    expect(matchesProviderQuery(byId.get("openai")!, "百炼", "zh-CN")).toBe(false)
  })

  it("classifies non-chat modalities/slugs and redundant dated snapshots accurately", () => {
    expect(isChatCapableModel({ id: "Qwen3.7-Max", modalities: { input: ["text", "image"], output: ["text"] } })).toBe(true)
    expect(isChatCapableModel({ id: "model-without-modality" })).toBe(true)
    for (const m of [
      { id: "gemini-2.5-flash-preview-tts", modalities: { input: ["text"], output: ["audio"] } },
      { id: "Z-Image-Turbo" }, { id: "tongyi-embedding-vision-flash-2026-03-06", name: "通义多模态向量-Flash-2026-03-06" },
      { id: "vision-vec", name: "视觉向量-flash" }, { id: "gte-rerank-v2" }, { id: "cosyvoice-v2" },
      { id: "paraformer-v2" }, { id: "qwen3-asr-flash" }, { id: "bge-large-zh-v1.5" }, { id: "flux-schnell" },
    ]) expect(isChatCapableModel(m), m.id).toBe(false)

    const ids = new Set(["qwen3.7-plus", "qwen3.7-plus-2026-10-15", "gpt-4o", "gpt-4o-2024-08-06", "claude-opus-4-5", "claude-opus-4-5-20251101", "deepseek-v4-pro", "deepseek-v4-pro-0813", "doubao-seed-2-1-pro-260628", "doubao-seed-2-1-pro-260915", "deepseek-ai/deepseek-v4.1-flash-1017"])
    for (const s of ["qwen3.7-plus-2026-10-15", "gpt-4o-2024-08-06", "claude-opus-4-5-20251101", "deepseek-v4-pro-0813", "doubao-seed-2-1-pro-260628"]) expect(isDatedSnapshot({ id: s }, ids), s).toBe(true)
    for (const s of ["doubao-seed-2-1-pro-260915", "deepseek-ai/DeepSeek-V4.1-Flash-1017", "qwen3.7-plus"]) expect(isDatedSnapshot({ id: s }, ids), s).toBe(false)
  })

  it("shows a 400-model catalog in one list and bounds select-all", () => {
    const rows = (n: number): CatalogModel[] => Array.from({ length: n }, (_, i) => ({ id: `qwen3.7-v${i}`, family: "qwen", tool_call: true }))
    const picker = (snapshot: CatalogModel[]) => render(h(CatalogPicker, { preset: qwenPreset, base: "", snapshot, selected: [], prices: new Map(), setPrices: vi.fn(), change: vi.fn() }), "zh-CN")
    const all = picker(rows(400))
    expect(all.match(/data-model-id=/g)).toHaveLength(400)
    expect(all).not.toMatch(/<nav|选择本页/)
    expect(picker(rows(35))).toContain("全选当前型号（35）")
    const overCap = picker(rows(240))
    expect(overCap).toContain("全选当前型号（240）")
    expect(overCap).toContain("请缩小筛选至 200 个以内")
  }, 20000)
})

// Real directory rows of three built-in providers, reduced to the fields the page reads.
const catalogs = JSON.parse(readFileSync(new URL("./testdata/catalogs.json", import.meta.url), "utf8")) as Record<string, CatalogModel[]>
const bare = (id: string): Preset => ({ id, name: id, group: "vendor", model_catalog: true, deployments: [] })
const realtime: CatalogModel = { id: "qwen3.8-omni-flash-realtime", name: "Qwen3.8 Omni Flash Realtime", gateway_supported: false }
const alibaba = [...catalogs["alibaba-cn"], realtime]
const cases: [string, CatalogModel[], Preset][] = [
  ["Alibaba Cloud", alibaba, qwenPreset], ["OpenAI", catalogs.openai, bare("openai")], ["an aggregator", catalogs.openrouter, bare("openrouter")],
]
const add = (models: CatalogModel[], ids: string[]) => models.map(m => ids.includes(m.id) ? { ...m, status: "configured" } : m)

describe("recommended models", () => {
  it("never promotes a runner-up when the best models are already added", () => {
    const before = recommendModels(alibaba, qwenPreset)
    expect(before.get("qwen4-max")).toBe("flagship")
    expect(before.get("qwen3.8-flash")).toBe("fast")
    const after = recommendModels(add(alibaba, ["qwen4-max", "qwen3.8-flash", "qwen3.8-omni-flash"]), qwenPreset)
    expect([...after]).toEqual([...before])
    expect(after.has("qwen3.8-omni-flash-realtime")).toBe(false)
    expect(after.has("qwen3.7-flash")).toBe(false)
  })

  it.each(cases)("stays the same whichever of its models are added (%s)", (_, models, preset) => {
    const before = [...recommendModels(models, preset)]
    expect(before.length).toBeGreaterThan(2)
    for (const [id] of before) expect([...recommendModels(add(models, [id]), preset)]).toEqual(before)
    expect([...recommendModels(add(models, before.map(([id]) => id)), preset)]).toEqual(before)
  })

  it.each(cases)("only names callable models with a known price and limits (%s)", (_, models, preset) => {
    for (const id of recommendModels(models, preset).keys()) {
      const m = models.find(row => row.id === id)!
      expect([hasPrice(m), hasLimits(m), m.gateway_supported], id).toEqual([true, true, true])
    }
    const bareRows = models.map(m => ({ ...m, input_per_mtok: undefined }))
    expect(recommendModels(bareRows, preset).size).toBe(0)
    expect(recommendModels(models.map(m => ({ ...m, context: 0, max_output: 0 })), preset).size).toBe(0)
  })

  it("calls a model low cost only when it is, and reasoning only when it is dedicated to it", () => {
    const row = (id: string, price: number, extra = {}): CatalogModel => ({ id, context: 1000, input_per_mtok: price, output_per_mtok: price, ...extra })
    expect([...recommendModels([row("qwen4-max", 3), row("qwen4-plus", 1), row("qwen4-flash", 2)], qwenPreset).keys()]).toEqual(["qwen4-max", "qwen4-plus"])
    const roles = recommendModels([row("qwen4-max", 3), row("qwen4-plus", 1, { reasoning: true }), row("qwen3-plus", 1, { reasoning: true }), row("qwq-plus", 2)], qwenPreset)
    expect([...roles]).toEqual([["qwen4-max", "flagship"], ["qwen4-plus", "workhorse"], ["qwq-plus", "reasoning"]])
  })

  it("recommends the newest version of a model, dated or not", () => {
    const row = (id: string, release_date?: string): CatalogModel => ({ id, context: 1000, input_per_mtok: 3, output_per_mtok: 9, release_date })
    const pick = (...rows: CatalogModel[]) => [...recommendModels(rows, bare("deepseek")).keys()]
    const base = row("deepseek-v4.1-flash", "2026-09-10")
    expect(pick(base, row("deepseek-v4.1-flash-1017", "2026-10-17"), row("deepseek-v4.1-flash-1214", "2026-12-14"))).toEqual(["deepseek-v4.1-flash-1214"])
    expect(pick(base, row("deepseek-v4.1-flash-0910", "2026-09-10"))).toEqual(["deepseek-v4.1-flash"])
    expect(pick(row("deepseek-v4.1-flash"), row("deepseek-v4.1-flash-0801"))).toEqual(["deepseek-v4.1-flash"])
    // Real rows: the undated name stayed on the September version.
    const ids = [...recommendModels(catalogs["alibaba-cn"], bare("custom")).keys()]
    expect(ids).toContain("deepseek-v4.1-flash-1214")
    expect(ids).not.toContain("deepseek-v4.1-flash")
  })

  it("lets the main model stand for a family, not a smaller one released later", () => {
    const alibaba = [...recommendModels(catalogs["alibaba-cn"], bare("custom")).keys()]
    expect(alibaba).toContain("qwen4-max")
    expect(alibaba).not.toContain("qwen4-35b-a3b")
    const router = [...recommendModels(catalogs.openrouter, bare("openrouter")).keys()]
    expect(router).toContain("anthropic/claude-opus-5.5")
    expect(router).toContain("deepseek/deepseek-v4.1-flash-1214")
  })

  it("recommends the provider's own listing over a resold copy of the same model", () => {
    const row = (id: string): CatalogModel => ({ id, context: 1000, input_per_mtok: 3, output_per_mtok: 9, ubiquity: id.includes("/") ? 9 : 1 })
    expect([...recommendModels([row("reseller/qwen4-max"), row("qwen4-max")], qwenPreset).keys()]).toEqual(["qwen4-max"])
    expect([...recommendModels([row("reseller/qwen4-max")], qwenPreset).keys()]).toEqual(["reseller/qwen4-max"])
  })

  it("shows the reason on the row, also when the model is already added", () => {
    const html = render(h(CatalogPicker, { preset: qwenPreset, base: "", snapshot: alibaba, configured: new Set(["qwen4-max"]),
      selected: [], prices: new Map(), setPrices: vi.fn(), change: vi.fn() }), "zh-CN")
    const row = (id: string) => html.slice(html.indexOf(`data-model-id="${id}"`)).split("data-model-id=")[1]
    expect(row("qwen4-max")).toContain("已添加")
    expect(row("qwen4-max")).toContain("推荐 · 旗舰")
    expect(row("qwen3.8-flash")).toContain("推荐 · 低价")
    expect(row(realtime.id)).toContain("网关暂不支持")
  })
})

describe("catalog order", () => {
  it("puts the provider's own families first and keeps every model in one group", () => {
    const families = modelFamilies(alibaba, qwenPreset)
    expect(families.slice(0, 3).map(f => f.label)).toEqual(["Qwen", "DeepSeek", "GLM"])
    expect(families.at(-1)!.key).toBe("")
    expect(families.flatMap(f => [...f.ids]).sort()).toEqual(alibaba.map(m => m.id).sort())
  })

  it.each(cases)("lists a model with neither price nor limits after every described one (%s)", (_, models, preset) => {
    const sorted = sortModels([{ ...models[0], id: "x-" + models[0].id, release_date: "2099-01-01", input_per_mtok: undefined,
      output_per_mtok: undefined, context: 0, max_output: 0 }, ...models], "family")
    for (const { ids } of modelFamilies(sorted, preset)) {
      const rows = sorted.filter(m => ids.has(m.id))
      const first = rows.findIndex(m => !hasPrice(m) && !hasLimits(m))
      if (first >= 0) expect(rows.slice(first).every(m => !hasPrice(m) && !hasLimits(m))).toBe(true)
    }
  })

  it("orders by date and by price with unknown values last, whatever is added", () => {
    const dates = sortModels(alibaba, "newest").map(releaseDate)
    expect(dates.at(-1)).toBe("")
    expect(dates).toEqual([...dates].sort().reverse())
    const prices = sortModels(alibaba, "price").map(m => m.input_per_mtok ?? Infinity)
    expect(prices.at(-1)).toBe(Infinity)
    expect(prices).toEqual([...prices].sort((a, b) => a - b))
    for (const sort of ["family", "newest", "price"] as const)
      expect(sortModels(add(alibaba, ["qwen-flash", "glm-5.4"]), sort).map(m => m.id)).toEqual(sortModels(alibaba, sort).map(m => m.id))
  })
})
