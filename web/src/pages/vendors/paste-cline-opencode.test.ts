import { describe, expect, it } from "vitest"
import { parseImportDraft, parsePaste } from "./paste-parsers"

describe("smart paste: Cline / Roo Code JSON", () => {
  it("parses a single Cline OpenAI-compatible profile", () => {
    const raw = JSON.stringify({
      apiProvider: "openai",
      openAiBaseUrl: "https://api.example.invalid/v1",
      openAiApiKey: "sk-cline-example-key-1234",
      openAiModelId: "gpt-4o-mini",
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "cline_roo_json",
      keys: ["sk-cline-example-key-1234"],
      base: "https://api.example.invalid/v1",
      protocol: "openai-chat",
      model: "gpt-4o-mini",
    })
  })

  it("infers anthropic protocol and trims /v1 suffix for Cline Anthropic profile", () => {
    const raw = JSON.stringify({
      apiProvider: "anthropic",
      anthropicBaseUrl: "https://claude-proxy.example.invalid/v1",
      anthropicApiKey: "sk-ant-example-key-5678",
      apiModelId: "claude-sonnet-4",
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "cline_roo_json",
      keys: ["sk-ant-example-key-5678"],
      base: "https://claude-proxy.example.invalid",
      protocol: "anthropic",
      model: "claude-sonnet-4",
    })
  })

  it("infers gemini protocol from googleGeminiBaseUrl / geminiApiKey", () => {
    const raw = JSON.stringify({
      geminiApiKey: "gm-example-key-9999",
      googleGeminiBaseUrl: "https://gemini-proxy.example.invalid/v1beta",
      modelId: "gemini-2.5-pro",
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "cline_roo_json",
      keys: ["gm-example-key-9999"],
      base: "https://gemini-proxy.example.invalid/v1beta",
      protocol: "gemini",
      model: "gemini-2.5-pro",
    })
  })

  it("parses Roo Code apiConfigs export when currentApiConfigName selects one profile", () => {
    const raw = JSON.stringify({
      currentApiConfigName: "work",
      apiConfigs: {
        personal: {
          apiProvider: "openrouter",
          openRouterApiKey: "sk-or-personal-key",
          openRouterBaseUrl: "https://openrouter.example.invalid/api/v1",
          openAiModelId: "anthropic/claude-3.7-sonnet",
        },
        work: {
          apiProvider: "openai",
          openAiApiKey: "sk-work-key-1234",
          openAiBaseUrl: "https://work.example.invalid/v1",
          openAiModelId: "deepseek-v3",
        },
      },
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "cline_roo_json",
      keys: ["sk-work-key-1234"],
      base: "https://work.example.invalid/v1",
      protocol: "openai-chat",
      model: "deepseek-v3",
    })
  })

  it("fails closed when Roo Code apiConfigs has conflicting profiles and no currentApiConfigName", () => {
    const raw = JSON.stringify({
      apiConfigs: {
        a: {
          apiProvider: "openai",
          openAiApiKey: "sk-key-a-111111",
          openAiBaseUrl: "https://a.example.invalid/v1",
        },
        b: {
          apiProvider: "openai",
          openAiApiKey: "sk-key-b-222222",
          openAiBaseUrl: "https://b.example.invalid/v1",
        },
      },
    })
    expect(parseImportDraft(raw)).toBeNull()
  })

  it("accepts Roo Code apiConfigs without currentApiConfigName when only one profile exists", () => {
    const raw = JSON.stringify({
      apiConfigs: {
        default: {
          apiProvider: "deepseek",
          deepseekApiKey: "sk-ds-only-123456",
          baseUrl: "https://api.deepseek.example.invalid/v1",
          modelId: "deepseek-reasoner",
        },
      },
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "cline_roo_json",
      keys: ["sk-ds-only-123456"],
      base: "https://api.deepseek.example.invalid/v1",
      protocol: "openai-chat",
      model: "deepseek-reasoner",
    })
  })

  it("rejects non-HTTPS base URLs, apiKeyHelper, conflicting keys, and key-in-URL leaks", () => {
    expect(parsePaste(JSON.stringify({
      apiProvider: "openai",
      openAiBaseUrl: "http://insecure.example.invalid/v1",
      openAiApiKey: "sk-test-123456",
    }))).toBeNull()

    expect(parsePaste(JSON.stringify({
      apiKeyHelper: "cat ~/.secret",
      openAiApiKey: "sk-test-123456",
    }))).toBeNull()

    expect(parsePaste(JSON.stringify({
      openAiApiKey: "sk-key-one-1111",
      anthropicApiKey: "sk-key-two-2222",
    }))).toBeNull()

    expect(parsePaste(JSON.stringify({
      openAiApiKey: "sk-secret-token-999",
      openAiBaseUrl: "https://api.example.invalid/sk-secret-token-999/v1",
    }))).toBeNull()
  })
})

describe("smart paste: OpenCode JSON", () => {
  it("parses opencode.json with @ai-sdk/openai-compatible", () => {
    const raw = JSON.stringify({
      $schema: "https://opencode.ai/config.json",
      provider: {
        tollarch: {
          npm: "@ai-sdk/openai-compatible",
          options: {
            baseURL: "https://gateway.example.invalid/v1",
            apiKey: "sk-opencode-123456",
          },
          models: {
            "qwen3-coder": { name: "Qwen3 Coder" },
          },
        },
      },
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "opencode_json",
      keys: ["sk-opencode-123456"],
      base: "https://gateway.example.invalid/v1",
      protocol: "openai-chat",
      model: "qwen3-coder",
    })
  })

  it("parses opencode.json with @ai-sdk/anthropic and trims /v1 suffix", () => {
    const raw = JSON.stringify({
      provider: {
        anthropic_proxy: {
          npm: "@ai-sdk/anthropic",
          options: {
            baseURL: "https://anthropic.example.invalid/v1",
            apiKey: "sk-ant-opencode-7890",
          },
        },
      },
    })
    expect(parseImportDraft(raw)).toEqual({
      format: "opencode_json",
      keys: ["sk-ant-opencode-7890"],
      base: "https://anthropic.example.invalid",
      protocol: "anthropic",
    })
  })

  it("parses direct single-provider OpenCode block with options or flat baseURL", () => {
    const withOptions = JSON.stringify({
      npm: "@ai-sdk/google",
      options: {
        apiBase: "https://gemini.example.invalid/v1beta",
        apiKey: "gm-opencode-4242",
      },
      model: "gemini-2.5-flash",
    })
    expect(parseImportDraft(withOptions)).toEqual({
      format: "opencode_json",
      keys: ["gm-opencode-4242"],
      base: "https://gemini.example.invalid/v1beta",
      protocol: "gemini",
      model: "gemini-2.5-flash",
    })

    const flat = JSON.stringify({
      baseURL: "https://flat.example.invalid/v1",
      apiKey: "sk-flat-opencode-99",
      model: "llama-3.3-70b",
    })
    expect(parseImportDraft(flat)).toEqual({
      format: "opencode_json",
      keys: ["sk-flat-opencode-99"],
      base: "https://flat.example.invalid/v1",
      protocol: "openai-chat",
      model: "llama-3.3-70b",
    })
  })

  it("rejects OpenCode {env:VAR} placeholders, shell expansions, HTTP URLs, and conflicting providers", () => {
    expect(parseImportDraft(JSON.stringify({
      provider: {
        custom: {
          npm: "@ai-sdk/openai-compatible",
          options: {
            baseURL: "https://gateway.example.invalid/v1",
            apiKey: "{env:OPENAI_API_KEY}",
          },
        },
      },
    }))).toBeNull()

    expect(parseImportDraft(JSON.stringify({
      provider: {
        custom: {
          options: {
            baseURL: "https://gateway.example.invalid/v1",
            apiKey: "$OPENAI_API_KEY",
          },
        },
      },
    }))).toBeNull()

    expect(parseImportDraft(JSON.stringify({
      provider: {
        custom: {
          options: {
            baseURL: "http://gateway.example.invalid/v1",
            apiKey: "sk-opencode-http-fail",
          },
        },
      },
    }))).toBeNull()

    expect(parseImportDraft(JSON.stringify({
      provider: {
        one: { options: { baseURL: "https://one.example.invalid/v1", apiKey: "sk-one-111111" } },
        two: { options: { baseURL: "https://two.example.invalid/v1", apiKey: "sk-two-222222" } },
      },
    }))).toBeNull()
  })
})
