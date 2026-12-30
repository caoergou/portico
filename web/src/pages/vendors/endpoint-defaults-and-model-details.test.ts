import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { I18nProvider, translate } from "@/i18n"
import { FactsAdvanced, ModelIntelligence, ModelLine } from "../models/facts"
import { SlotsPanel } from "../models/slots"
import type { Directory as ModelsDirectory, Model as PublishedModel } from "../models/data"
import {
  defaultPresetPattern, isSubscriptionRegion, parseBillingPolicy,
  sanitizePastedBaseURL, suggestedRate,
} from "./account"
import { CatalogPicker } from "./catalog"
import type { Preset } from "./contract"
import { classifyModelType, isDatedSnapshot, localizeRegionLabel } from "./mainstream"

const render = (children: ReactElement, locale = "zh-CN") => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}

afterEach(() => vi.unstubAllGlobals())

describe("Wave 3 Zero-Config Console UX & Live Model Intelligence", () => {
  it("defaults presets with public regions to Regions[0] and detects subscription Coding Plan regions", () => {
    const qwen: Preset = {
      id: "qwen",
      name: "Alibaba Cloud Model Studio",
      group: "cloud",
      model_catalog: true,
      regions: [
        { name: "Bailian China", endpoints: { "openai-chat": "https://dashscope.aliyuncs.com/compatible-mode/v1" } },
        { name: "Coding Plan China", endpoints: { "openai-chat": "https://coding.dashscope.aliyuncs.com/v1" } },
      ],
      deployments: [
        { model: "qwen-plus", protocol: "openai-chat", base_url: "https://{workspace}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" },
      ],
    }
    expect(defaultPresetPattern(qwen)).toBe("https://dashscope.aliyuncs.com/compatible-mode/v1")
    expect(isSubscriptionRegion(qwen, "https://dashscope.aliyuncs.com/compatible-mode/v1")).toBe(false)
    expect(isSubscriptionRegion(qwen, "https://coding.dashscope.aliyuncs.com/v1")).toBe(true)
    expect(localizeRegionLabel("Bailian China", "zh-CN")).toBe("百炼公有云（中国内地）")
    expect(localizeRegionLabel("Coding Plan China", "zh-CN")).toBe("百炼 Coding 套餐（中国内地）")
    expect(localizeRegionLabel("MaAS Workspace Beijing", "en")).toBe("Bailian Workspace (Beijing)")
  })

  it("trims known endpoint operation suffixes on pasted base URLs without touching clean origins", () => {
    expect(sanitizePastedBaseURL("https://api.openai.com/v1/chat/completions")).toEqual({
      url: "https://api.openai.com/v1",
      trimmed: true,
    })
    expect(sanitizePastedBaseURL("https://api.anthropic.com/v1/messages/")).toEqual({
      url: "https://api.anthropic.com/v1",
      trimmed: true,
    })
    expect(sanitizePastedBaseURL("https://relay.example.com/v1/decisions")).toEqual({
      url: "https://relay.example.com/v1",
      trimmed: true,
    })
    expect(sanitizePastedBaseURL("https://dashscope.aliyuncs.com/compatible-mode/v1")).toEqual({
      url: "https://dashscope.aliyuncs.com/compatible-mode/v1",
      trimmed: false,
    })
  })

  it("parses B7 account billing policy cleanly and omits untouched paygo defaults", () => {
    const untouched = new FormData()
    untouched.set("billing_mode", "paygo")
    untouched.set("cost_factor", "")
    untouched.set("preferred_currency", "")
    expect(parseBillingPolicy(untouched)).toEqual({})

    const discountCNY = new FormData()
    discountCNY.set("billing_mode", "paygo")
    discountCNY.set("cost_factor", "0.8")
    discountCNY.set("preferred_currency", "cny")
    expect(parseBillingPolicy(discountCNY)).toEqual({
      cost_factor_bps: 8000,
      preferred_currency: "CNY",
    })

    const codingPlan = new FormData()
    codingPlan.set("billing_mode", "subscription_quota")
    expect(parseBillingPolicy(codingPlan)).toEqual({
      billing_mode: "subscription_quota",
    })

    const invalid = new FormData()
    invalid.set("billing_mode", "paygo")
    invalid.set("cost_factor", "105.5")
    expect(() => parseBillingPolicy(invalid)).toThrow()
  })

  it("classifies declarative model types, preserves is_latest_snapshot, and surfaces detected relay rates in CatalogPicker", () => {
    expect(classifyModelType({ id: "custom-judge-v1", model_type: "decision" })).toBe("decision")
    expect(classifyModelType({ id: "bge-reranker-v2-m3" })).toBe("rerank")
    expect(classifyModelType({ id: "text-embedding-3-large" })).toBe("embedding")

    const latestSnap = { id: "deepseek-v4.1-flash-20261214", is_latest_snapshot: true }
    const olderSnap = { id: "deepseek-v4.1-flash-20260901", is_latest_snapshot: false }
    const idSet = new Set([latestSnap.id, olderSnap.id])
    expect(isDatedSnapshot(latestSnap, idSet)).toBe(false)
    expect(isDatedSnapshot(olderSnap, idSet)).toBe(true)

    const relayCard = {
      id: "pro/deepseek-v4.1",
      name: "DeepSeek V4.1",
      description_zh: "高性价比深度思考与代码主力模型。",
      is_latest_snapshot: true,
      suggested_rate_card: {
        currency: "CNY",
        input_microdollars_per_1m: 1_500_000,
        output_microdollars_per_1m: 6_000_000,
        source: "newapi_pricing",
      },
    }
    expect(suggestedRate(relayCard)).toEqual({
      currency: "CNY",
      input_microdollars_per_1m: 1_500_000,
      output_microdollars_per_1m: 6_000_000,
    })

    const html = render(
      h(CatalogPicker, {
        base: "https://relay.example.com/v1",
        snapshot: [
          relayCard,
          { id: "bge-m3", name: "BGE M3", model_type: "embedding" },
        ],
        selected: [],
        change: vi.fn(),
        prices: new Map(),
        setPrices: vi.fn(),
      }),
      "zh-CN",
    )
    expect(html).toContain("高性价比深度思考与代码主力模型。")
    expect(html).toContain("采用探测价（1.50 / 6.00 CNY）")
    expect(html).toContain('data-testid="vendor-model-types"')
  })

  it("renders model intelligence highlights, off-peak schedules, wire hygiene, and retired slot successor upgrade", () => {
    const dir: ModelsDirectory = {
      channels: [],
      channel_status: {},
      model_summaries: {},
      model_clients: { "deepseek-reasoner": { model: "deepseek-reasoner", protocols: ["openai-chat"], claude_code: false } },
      route_stats: {},
      protocols: [{ id: "openai-chat", name: "Chat Completions" }],
      groups: [],
      stats_30d: { available: false, requests: null, success_rate: null, failovers: null, cost: {}, pending_cost_rows: null },
    }
    const pubModel: PublishedModel = {
      key: "deepseek-reasoner",
      routes: [],
      owners: 1,
      search: "deepseek-reasoner",
      kind: "standard",
      providerModels: ["deepseek-reasoner"],
      s: {
        public_model: "deepseek-reasoner",
        status: "ready",
        retired: true,
        sunset_date: "2027-03-01",
        successor_model: "deepseek-v4-pro",
        description_zh: "DeepSeek 旗舰深度思考模型，针对复杂代码推理优化。",
        compared_to: "deepseek-r1",
        whats_new_zh: ["百万上下文", "原生工具调用"],
        off_peak: {
          peak: [{ days: ["mon"], start_minute_utc: 60, end_minute_utc: 240 }],
          input_bps: 5000,
          output_bps: 5000,
          label_zh: "高峰价时段：周一 09:00–12:00（北京时间），其余时间 5 折",
        },
        wire_constraints: {
          disabled_params: ["temperature", "top_p"],
          disable_sampling_when_reasoning: true,
        },
        providers: ["deepseek"],
        mixed_upstreams: false,
        ready_route_count: 1,
        route_count: 1,
        member_groups: [],
        all_members: false,
        price: { currency: "USD", source: "catalog", input: 0.55, output: 2.19 },
        context: 1_000_000,
        max_output: 384_000,
        capabilities_known: true,
        requests_30d: 0,
        success_rate_30d: null,
        failovers_30d: null,
        cost_30d: {},
        pending_cost_rows_30d: null,
      },
    }
    const successorModel: PublishedModel = {
      ...pubModel,
      key: "deepseek-v4-pro",
      s: { ...pubModel.s, public_model: "deepseek-v4-pro", retired: false, successor_model: undefined },
    }

    const factsHTML = render(h("div", null, h(ModelLine, { model: pubModel }), h(ModelIntelligence, { s: pubModel.s })), "zh-CN")
    expect(factsHTML).toContain("DeepSeek 旗舰深度思考模型")
    expect(factsHTML).toContain("相比 deepseek-r1")
    expect(factsHTML).toContain("百万上下文 · 原生工具调用")
    expect(factsHTML).toContain("建议升级至 deepseek-v4-pro")
    expect(factsHTML).toContain("高峰价时段：周一 09:00–12:00（北京时间），其余时间 5 折")

    const advHTML = render(h(FactsAdvanced, { model: pubModel, d: dir }), "zh-CN")
    expect(advHTML).toContain("出站参数自动适配")
    expect(advHTML).toContain("temperature, top_p")

    const slotsHTML = render(
      h(SlotsPanel, {
        models: [pubModel, successorModel],
        slots: [{ name: "tollarch/reasoning", primary_model: "deepseek-reasoner", fallback_models: [], revision: 1 }],
        loading: false,
        error: undefined,
        reload: vi.fn(),
      }),
      "zh-CN",
    )
    expect(slotsHTML).toContain("目标模型已下架 · 推荐升级至 deepseek-v4-pro")
    expect(slotsHTML).toContain("一键切换至 deepseek-v4-pro")

    expect(translate("zh-CN", "adjust.unsupported_setting")).toBe("已去掉不支持的设置")
    expect(translate("zh-CN", "adjust.sampling_thinking")).toBe("已去掉采样设置")
  })
})
