import { describe, expect, it } from "vitest"

import type { Preset } from "./contract"
import { defaultBillingModeForEndpoint, matchingPresetRegion } from "./account"

const presets: Preset[] = [
  {
    id: "deepseek",
    name: "DeepSeek",
    group: "vendor",
    model_catalog: true,
    deployments: [{ model: "deepseek-chat", protocol: "openai-chat", base_url: "https://api.deepseek.com" }],
  },
  {
    id: "qwen",
    name: "Alibaba Cloud Model Studio",
    group: "cloud",
    model_catalog: true,
    regions: [
      {
        name: "Bailian China",
        endpoints: {
          "openai-chat": "https://dashscope.aliyuncs.com/compatible-mode/v1",
          anthropic: "https://dashscope.aliyuncs.com/apps/anthropic",
        },
      },
      {
        name: "Bailian Global",
        endpoints: {
          "openai-chat": "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
          anthropic: "https://dashscope-intl.aliyuncs.com/apps/anthropic",
        },
      },
      {
        name: "Coding Plan China",
        default_billing_mode: "subscription_quota",
        endpoints: {
          "openai-chat": "https://coding.dashscope.aliyuncs.com/v1",
          anthropic: "https://coding.dashscope.aliyuncs.com/apps/anthropic",
        },
      },
      {
        name: "Coding Plan Global",
        default_billing_mode: "subscription_quota",
        endpoints: {
          "openai-chat": "https://coding-intl.dashscope.aliyuncs.com/v1",
          anthropic: "https://coding-intl.dashscope.aliyuncs.com/apps/anthropic",
        },
      },
    ],
    deployments: [
      { model: "qwen-plus", protocol: "openai-chat", base_url: "https://{workspace}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" },
    ],
  },
]

describe("defaultBillingModeForEndpoint (#529)", () => {
  it("resolves subscription_quota for Bailian Coding Plan across OpenAI, Anthropic, and trailing-slash URLs", () => {
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://coding.dashscope.aliyuncs.com/v1")).toBe("subscription_quota")
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://coding.dashscope.aliyuncs.com/v1/")).toBe("subscription_quota")
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://coding.dashscope.aliyuncs.com/apps/anthropic")).toBe("subscription_quota")
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://coding-intl.dashscope.aliyuncs.com/v1")).toBe("subscription_quota")
    // Also resolves even before pid switches when inferring from pasted URL alone
    expect(defaultBillingModeForEndpoint(presets, "", "https://coding.dashscope.aliyuncs.com/v1")).toBe("subscription_quota")
  })

  it("resolves paygo for Bailian public endpoints, workspace MaaS endpoints, and custom endpoints", () => {
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://dashscope.aliyuncs.com/compatible-mode/v1")).toBe("paygo")
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://dashscope.aliyuncs.com/apps/anthropic")).toBe("paygo")
    expect(defaultBillingModeForEndpoint(presets, "qwen", "https://ws-123.cn-beijing.maas.aliyuncs.com/compatible-mode/v1")).toBe("paygo")
    expect(defaultBillingModeForEndpoint(presets, "deepseek", "https://api.deepseek.com")).toBe("paygo")
    expect(defaultBillingModeForEndpoint(presets, "", "https://custom.example.com/v1")).toBe("paygo")
  })

  it("matches the canonical region for protocol-specific endpoints", () => {
    const qwen = presets.find(p => p.id === "qwen")
    expect(matchingPresetRegion(qwen, "https://coding.dashscope.aliyuncs.com/apps/anthropic")?.name).toBe("Coding Plan China")
    expect(matchingPresetRegion(qwen, "https://dashscope.aliyuncs.com/compatible-mode/v1/")?.name).toBe("Bailian China")
  })
})

it("keeps an existing account's settlement when its address suggests another plan", () => {
  const url = "https://coding.dashscope.aliyuncs.com/v1"
  expect(defaultBillingModeForEndpoint(presets, "qwen", url, { billing_mode: "paygo" })).toBe("paygo")
  expect(defaultBillingModeForEndpoint(presets, "qwen", url, {})).toBe("paygo")
  expect(defaultBillingModeForEndpoint(presets, "qwen", url, { billing_mode: "free_pool" })).toBe("free_pool")
  expect(defaultBillingModeForEndpoint(presets, "qwen", url)).toBe("subscription_quota")
})
