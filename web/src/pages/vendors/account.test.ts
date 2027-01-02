import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { I18nProvider } from "@/i18n"
import { microInput } from "../models/validation"
import { describe, expect, it } from "vitest"
import { accountRates, accountWrite, credentialAllowed, credentialKind, canPick, catalogRate, editRate, formatRatePair, priceBeforeSaving, resolvedRate, catalogQuery, endpoint, expandEndpoint, knownCredential, matchingPreset, modelRef, normalizeModel, parsePaste, rates, suggested, suggestedRate, validKey } from "./account"
import { AccountDetail } from "./detail"
import { AccountOptions } from "./options"
import { PriceEditor } from "./price"
import { type Account, type Directory, type Preset, type Route } from "./contract"

const draft = {
  name: "North", provider: "lab", base_url: "https://lab.invalid/v1", proxy: "named", credential_env: "",
  auto_sync: false, default_groups: ["Research"], icon: "brand:qwen", weight: 1,
}
const route: Route = { id: "a", revision: 4, name: "Test", protocol: "anthropic", public_model: "Alpha", upstream_model: "beta", priority: 5, enabled: true, base_path: "/messages-api" }
const saved: Account = {
  ...draft, id: "lab", has_secret: true, revision: 17, masked_hint: "masked",
  deployments: [route, { ...route, id: "b", enabled: false, revision: 2 }], sync_state: { upstream: [] },
}

describe("account and model settings", () => {
  it("preserves every saved route, default grant, proxy and revision and never clears a secret on rename", () => {
    expect(accountWrite(saved, { ...draft, name: "New" }, "  ", false)).toEqual({
      ...draft, id: "lab", revision: 17, name: "New", deployments: saved.deployments,
    })
    expect(accountWrite(saved, draft, "", true)).toMatchObject({ reseal: true })
    expect(() => accountWrite(saved, draft, "replacement", true)).toThrow()
    expect(accountWrite(saved, draft, "replacement", false)).toMatchObject({ rotate_key: true, api_key: "replacement" })
  })

  it("refuses an origin change without a fresh key", () => {
    const changed = { ...draft, base_url: "https://different.invalid" }
    expect(() => accountWrite(saved, changed, "", false)).toThrow()
    expect(accountWrite(saved, changed, "replacement", false)).toHaveProperty("api_key")
    for (const invalid of ["javascript:alert(0)", "https://a.invalid/?secret=1", "http://user:a@a.invalid", "https://{workspace}.invalid", "https://a.invalid/#x"])
      expect(endpoint(invalid)).toBeUndefined()
  })

  it("uses account-free staging for new public names and an explicit env credential when chosen", () => {
    const created = accountWrite(undefined, { ...draft, credential_env: "TOLLARCH_CHANNEL_KEY_TEST" }, "", false)
    expect(created).toMatchObject({ revision: 0, deployments: [], credential_env: "TOLLARCH_CHANNEL_KEY_TEST" })
    expect(created.id).toMatch(/^[a-z0-9]+$/)
    expect(created).not.toHaveProperty("api_key")
  })

  it("keeps zero and fixed-point rates, refusing precision loss", () => {
    const form = new FormData()
    form.set("input_microdollars_per_1m", "0")
    form.set("output_microdollars_per_1m", "1.000001")
    const card = rates(form)
    expect(card).toEqual({ currency: "USD", input_microdollars_per_1m: 0, output_microdollars_per_1m: 1000001 })
    expect(rates(form, card)).toBeUndefined()
    form.set("input_microdollars_per_1m", "0.0000001")
    expect(() => rates(form)).toThrow()
  })

  it("records custom provider default rates in the selected billing currency and ignores currency when prices are blank", () => {
    const blank = new FormData()
    blank.set("rate_currency", "CNY")
    expect(rates(blank)).toBeUndefined()

    const cnyForm = new FormData()
    cnyForm.set("rate_currency", "cny")
    cnyForm.set("input_microdollars_per_1m", "2")
    cnyForm.set("output_microdollars_per_1m", "8")
    cnyForm.set("cache_read_microdollars_per_1m", "0.2")
    const cnyCard = rates(cnyForm)
    expect(cnyCard).toEqual({
      currency: "CNY",
      input_microdollars_per_1m: 2_000_000,
      output_microdollars_per_1m: 8_000_000,
      cache_read_microdollars_per_1m: 200_000,
    })
    expect(rates(cnyForm, cnyCard)).toBeUndefined()

    const reCurrency = new FormData()
    reCurrency.set("rate_currency", "HKD")
    reCurrency.set("input_microdollars_per_1m", "2")
    reCurrency.set("output_microdollars_per_1m", "8")
    reCurrency.set("cache_read_microdollars_per_1m", "0.2")
    expect(rates(reCurrency, cnyCard)).toMatchObject({ currency: "HKD", input_microdollars_per_1m: 2_000_000 })
  })

  it("edits model rates in fixed-point USD and retains zero cache reads and cache writes without provenance", () => {
    const rate = catalogRate({ id: "example", input_per_mtok: 1.25, output_per_mtok: 4,
      catalog_rate_card: { source: "catalog", currency: "USD", cache_read_microdollars_per_1m: 0, cache_write_microdollars_per_1m: 875000 } })
    expect(editRate(rate, "0", "1.987654")).toEqual({
      currency: "USD", input_microdollars_per_1m: 0, output_microdollars_per_1m: 1987654,
      cache_read_microdollars_per_1m: 0, cache_write_microdollars_per_1m: 875000,
    })
    expect(catalogRate({ id: "example", cache_read_per_mtok: 0.2 }).cache_read_microdollars_per_1m).toBe(200000)
    expect(() => editRate(rate, "", "1")).toThrow()
    expect(() => editRate(rate, "0.0000001", "2")).toThrow()
  })

  it("edits and clears optional cache read and cache write prices in PriceEditor", () => {
    const base = {
      currency: "USD",
      input_microdollars_per_1m: 3_000_000,
      output_microdollars_per_1m: 15_000_000,
      cache_read_microdollars_per_1m: 300_000,
      cache_write_microdollars_per_1m: 3_750_000,
    }
    expect(editRate(base, "3", "15", "USD", "0.25", "2.5")).toEqual({
      currency: "USD",
      input_microdollars_per_1m: 3_000_000,
      output_microdollars_per_1m: 15_000_000,
      cache_read_microdollars_per_1m: 250_000,
      cache_write_microdollars_per_1m: 2_500_000,
    })
    expect(editRate(base, "3", "15", "USD", "", "0")).toEqual({
      currency: "USD",
      input_microdollars_per_1m: 3_000_000,
      output_microdollars_per_1m: 15_000_000,
      cache_write_microdollars_per_1m: 0,
    })
    expect(editRate(base, "21.6", "108", "CNY", "2.16", "")).toEqual({
      currency: "CNY",
      input_microdollars_per_1m: 21_600_000,
      output_microdollars_per_1m: 108_000_000,
      cache_read_microdollars_per_1m: 2_160_000,
    })
    expect(() => editRate(base, "3", "15", "USD", "0.0000001", "")).toThrow()
  })

  it("names the price that a model gets before it is saved", () => {
    const providerDefault = { currency: "USD", input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 15_000_000 }
    const officialHaiku = { currency: "USD", input_microdollars_per_1m: 800_000, output_microdollars_per_1m: 4_000_000 }
    const listed = { id: "m", catalog_rate_card: { ...officialHaiku, source: "provider" } }
    expect(priceBeforeSaving(listed, { rate_card: providerDefault, cost_factor_bps: 5000 })).toEqual({ source: "rate_card", currency: "USD", input: 3, output: 15 })
    expect(priceBeforeSaving(listed)).toEqual({ source: "provider", currency: "USD", input: 0.8, output: 4 })
    expect(priceBeforeSaving(listed, { cost_factor_bps: 5000 })).toEqual({ source: "provider", currency: "USD", input: 0.4, output: 2, cost_factor_bps: 5000 })
    expect(priceBeforeSaving(listed, { billing_mode: "subscription_quota" })).toMatchObject({ source: "plan", input: 0, output: 0 })
    expect(priceBeforeSaving({ id: "m", input_per_mtok: 1 })).toBeUndefined()
    expect(priceBeforeSaving({ id: "m", input_per_mtok: 1, output_per_mtok: 2 })).toEqual({ source: "catalog", currency: "USD", input: 1, output: 2 })
    expect(formatRatePair(String, providerDefault)).toBe("$3.00 / $15.00")
    expect(formatRatePair(String, { currency: "CNY", input_microdollars_per_1m: 2_000_000, output_microdollars_per_1m: 8_000_000 })).toBe("2.00 / 8.00 CNY")
  })

  it("enters custom provider prices in the display currency, cache inputs in PriceEditor, and specs in AccountDetail", () => {
    const directory: Directory = {
      presets: [],
      protocols: [{ id: "openai-chat", name: "Chat" }],
      groups: [],
      proxy_profiles: ["direct"],
      channel_status: {
        a: { state: "ready", catalog_model: { id: "beta", context: 200_000, max_output: 8192 } },
      },
    }
    const optionsHtml = renderToStaticMarkup(h(I18nProvider, null, h(AccountOptions, {
      directory,
      entitlements: { groups: [], default_groups: [] },
      base: "https://custom.invalid/v1",
      address: () => {},
      proxy: "direct",
      setProxy: () => {},
      protocol: "openai-chat",
      setProtocol: () => {},
      setUploading: () => {},
      env: "",
      setEnv: () => {},
      name: "Custom",
      setName: () => {},
      moreOpen: true,
    })))
    // Prices are entered in the display currency; there is no per-card currency picker.
    expect(optionsHtml).toContain('<input type="hidden" name="rate_currency" value="USD"/>')

    const editorHtml = renderToStaticMarkup(h(I18nProvider, null, h(PriceEditor, {
      close: () => {},
      rate: {
        currency: "USD",
        input_microdollars_per_1m: 400_000,
        output_microdollars_per_1m: 1_600_000,
        cache_read_microdollars_per_1m: 100_000,
        cache_write_microdollars_per_1m: 500_000,
      },
      save: () => {},
    })))
    expect(editorHtml).toContain('name="cacheRead"')
    expect(editorHtml).toContain('name="cacheWrite"')
    expect(editorHtml).not.toContain("data-price-currency")
    expect(editorHtml).toContain("USD per million tokens")

    const detailHtml = renderToStaticMarkup(h(I18nProvider, null, h(AccountDetail, {
      account: saved,
      directory,
      edit: () => {},
      refresh: () => {},
      complete: () => {},
      changed: () => {},
      saved: () => {},
    })))
    expect(detailHtml).toContain("Context 200,000")
    expect(detailHtml).toContain("Maximum output 8,192")
  })

  it("only shares references confirmed by model summaries", () => {
    const data = { channel_status: {}, model_summaries: { Alpha: { providers: ["lab"] } } } as unknown as Directory
    expect(modelRef(saved, route, data)).toBe("lab/Alpha")
    expect(modelRef(saved, { ...route, enabled: false }, data)).toBeUndefined()
    expect(modelRef(saved, route, { ...data, model_summaries: {} })).toBeUndefined()
  })
})

describe("private paste parsing", () => {
  it.each([
    ["v1/chat/completions", "Authorization: Bearer", "openai-chat", "/v1"],
    ["v1/responses", "api-key:", "openai-responses", "/v1"],
    ["v1/messages", "x-api-key:", "anthropic", ""],
    ["v1beta/models/gem:generateContent", "x-goog-api-key:", "gemini", "/v1beta"],
  ])("reads %s without executing the rest of a command", (path, auth, protocol, suffix) => {
    const input = "curl 'https://test.invalid/" + path + "' \\\n -H '" + auth + " TEST_VALUE' -d '{\"model\":\"gem\"}'"
    expect(parsePaste(input)).toEqual({ base: "https://test.invalid" + suffix, keys: ["TEST_VALUE"], protocol, model: "gem" })
  })

  it("removes query credentials and rejects ambiguous commands or shell variables", () => {
    const url = "https://lab.invalid/v1beta/models/gem:generateContent?key=TEST_VALUE"
    expect(parsePaste("curl " + url)).toMatchObject({ base: "https://lab.invalid/v1beta", keys: ["TEST_VALUE"] })
    expect(parsePaste("curl " + url + " https://other.invalid/")).toBeNull()
    expect(parsePaste("curl https://test.invalid -H 'x-api-key: $MY_KEY'")).toBeNull()
    expect(parsePaste("curl 'https://USER@lab.invalid/v1/?key=TEST_VALUE'")).toBeNull()
  })

  it("matches only registered paths and chooses each region's own credential", () => {
    const provider = { ...draft, id: "lab", name: "Lab", group: "vendor", model_catalog: true,
      deployments: [{ model: "a", protocol: "openai-chat", base_url: "https://lab.invalid/v1", credential_env: "MAIN" }],
      regions: [{ name: "EU", endpoints: { chat: "https://eu.invalid/v1" }, credential_env: "EUR" }],
    }
    expect(matchingPreset([provider], "https://eu.invalid/v1/")).toBe(provider)
    expect(matchingPreset([provider], "https://lab.invalid/v1beta/openai")).toBeUndefined()
    expect(matchingPreset([provider], "https://lab.invalid.other/v1")).toBeUndefined()
    expect(knownCredential(provider, "https://lab.invalid/v1")).toBe("MAIN")
    expect(knownCredential(provider, "https://eu.invalid/v1")).toBe("EUR")
    expect(knownCredential(provider, "https://eu.invalid/v3")).toBeUndefined()
  })

  it("confines pasted, wrapped and manually entered service credentials to the matching Vertex project", () => {
    const vertex = { service_account_addresses: ["https://aiplatform.googleapis.com/v1/projects/{project}/locations/global/endpoints/openapi", "https://{location}-aiplatform.googleapis.com/v1/projects/{project}/locations/{location}/endpoints/openapi"], model_prefix: "google/" }
    const key = JSON.stringify({ type: "service_account", private_key: "mock-only" })
    const real = "https://us-east4-aiplatform.googleapis.com/v1/projects/demo/locations/us-east4/endpoints/openapi"
    const global = "https://aiplatform.googleapis.com/v1/projects/demo/locations/global/endpoints/openapi"
    expect(parsePaste(JSON.stringify({ api_key: key }))).toEqual({ kind: "service_account", keys: [key] })
    expect(credentialKind(key)).toBe("service_account")
    for (const base of [real, global]) {
      expect(credentialAllowed(key, vertex, base)).toBe(true)
      expect(credentialAllowed(key, {}, base)).toBe(false)
      expect(credentialAllowed(key, undefined, base)).toBe(false)
    }
    for (const base_url of [draft.base_url, global.replace("https:", "http:"), real.replace(".com", ".com.attacker.invalid"),
      real.replace("demo", "{project}"), real.replace("demo", ".."), real.replace("us-east4", "us-west2"), global + "?key=mock"]) {
      expect(credentialAllowed(key, vertex, base_url)).toBe(false)
      expect(() => accountWrite(undefined, { ...draft, provider: "google-vertex", base_url }, key, false, undefined, vertex)).toThrow()
    }
    for (const typed of [key, JSON.stringify({ api_key: key }), key.slice(0, -1), "-----BEGIN PRIVATE KEY-----"])
      expect(() => accountWrite(undefined, draft, typed, false)).toThrow()
  })

  it("confines AWS IAM JSON and compact AKIA/ASIA credentials to official Bedrock regional endpoints", () => {
    const bedrock = { iam_addresses: ["https://bedrock-runtime.{region}.amazonaws.com/openai/v1"] }
    const akia = "AKIA" + "E".repeat(16)
    const asia = "ASIA" + "F".repeat(16)
    const iamJson = JSON.stringify({ AccessKeyId: asia, SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", SessionToken: "tok==" }, null, 2)
    const compactAkia = akia + ":wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
    const compactAsia = asia + ":wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY:tok=="
    const validBase = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"
    const parsed = parsePaste(iamJson)
    expect(parsed?.kind).toBe("aws_iam")
    expect(credentialKind(parsed!.keys[0])).toBe("aws_iam")
    expect(credentialKind(compactAkia)).toBe("aws_iam")
    expect(credentialKind(compactAsia)).toBe("aws_iam")
    expect(credentialKind(asia + ":missing-session-token")).toBe("invalid")
    expect(credentialKind("ABSKQmVkcm9ja0FQSUtleQ==")).toBe("token")
    for (const k of [parsed!.keys[0], compactAkia, compactAsia]) {
      expect(credentialAllowed(k, bedrock, validBase)).toBe(true)
      expect(credentialAllowed(k, {}, validBase)).toBe(false)
      expect(credentialAllowed(k, bedrock, "https://bedrock-runtime.us-east-1.amazonaws.com.evil.invalid/openai/v1")).toBe(false)
      expect(credentialAllowed(k, bedrock, "https://api.openai.com/v1")).toBe(false)
    }
  })

  it("parses multiline AWS INI and shell export blocks and allows structured whitespace in validKey", () => {
    const bedrock = { iam_addresses: ["https://bedrock-runtime.{region}.amazonaws.com/openai/v1"] }
    const akia = "AKIA" + "E".repeat(16)
    const asia = "ASIA" + "F".repeat(16)
    const secret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
    const validBase = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"

    const iniBlock = `[default]\n# copied from ~/.aws/credentials\naws_access_key_id = ${akia}\naws_secret_access_key = ${secret}`
    const exportBlock = `export AWS_ACCESS_KEY_ID="${asia}"\r\nexport AWS_SECRET_ACCESS_KEY='${secret}'\r\nexport AWS_SESSION_TOKEN="tok=="`
    const semicolonLine = `export AWS_ACCESS_KEY_ID=${akia}; export AWS_SECRET_ACCESS_KEY=${secret}`

    for (const block of [iniBlock, exportBlock, semicolonLine]) {
      expect(credentialKind(block)).toBe("aws_iam")
      expect(validKey(block)).toBe(true)
      expect(credentialAllowed(block, bedrock, validBase)).toBe(true)
      const parsed = parsePaste(block)
      expect(parsed?.kind).toBe("aws_iam")
      expect(parsed?.keys).toHaveLength(1)
      expect(credentialKind(parsed!.keys[0])).toBe("aws_iam")
    }
    expect(parsePaste(iniBlock)!.keys[0]).toBe(JSON.stringify({ access_key_id: akia, secret_access_key: secret }))
    expect(parsePaste(exportBlock)!.keys[0]).toBe(JSON.stringify({ access_key_id: asia, secret_access_key: secret, session_token: "tok==" }))

    const missingSession = `export AWS_ACCESS_KEY_ID=${asia}\nexport AWS_SECRET_ACCESS_KEY=${secret}`
    const missingSecret = `[default]\naws_access_key_id=${akia}`
    for (const bad of [missingSession, missingSecret]) {
      expect(credentialKind(bad)).toBe("invalid")
      expect(parsePaste(bad)).toBeNull()
    }

    const multilineIAMJson = JSON.stringify({ access_key_id: akia, secret_access_key: secret }, null, 2)
    const multilineVertexJson = JSON.stringify({ type: "service_account", private_key: "mock-only" }, null, 2)
    expect(validKey(multilineIAMJson)).toBe(true)
    expect(validKey(multilineVertexJson)).toBe(true)
    expect(validKey("sk-abc\ndef")).toBe(false)
    expect(validKey(iniBlock + "\u0000")).toBe(false)
  })

  it("keeps one JSON credential intact and separates distinct keys on new lines", () => {
    const service = { type: "service_account", private_key: "mock\nonly" }
    expect(parsePaste(JSON.stringify(service, null, 2))).toEqual({ kind: "service_account", keys: [JSON.stringify(service)] })
    expect(parsePaste("first\r\nsecond\nfirst")).toEqual({ keys: ["first", "second"] })
  })
})

describe("price currency", () => {
  it("keeps the saved currency on an edit and starts a new card when the currency changes", () => {
    const saved = { currency: "USD", input_microdollars_per_1m: 1_000_000, output_microdollars_per_1m: 2_000_000, cache_read_microdollars_per_1m: 100_000 }
    expect(editRate(saved, "3", "4")).toMatchObject({ currency: "USD", input_microdollars_per_1m: 3_000_000, cache_read_microdollars_per_1m: 100_000 })
    expect(editRate(saved, "3", "4", "USD")).toMatchObject({ currency: "USD", cache_read_microdollars_per_1m: 100_000 })
    expect(editRate(saved, "21.6", "108", "CNY")).toEqual({ currency: "CNY", input_microdollars_per_1m: 21_600_000, output_microdollars_per_1m: 108_000_000 })
  })
})

describe("bounded directory selection", () => {
  it("derives featured IDs from the selected preset, with no duplicates across protocols", () => {
    const preset = { deployments: [{ model: "x" }, { model: "x" }, { model: "y" }] } as Preset
    expect(suggested(preset)).toEqual(["x", "y"])
    expect(expandEndpoint("https://{workspace}.invalid/{project}", "abc", "demo")).toBe("https://abc.invalid/demo")
    const query = (base: string) => Object.fromEntries(catalogQuery("qwen", base, " plus "))
    expect(query("https://a.cn-beijing.maas.aliyuncs.com/compatible-mode/v1")).toEqual({ provider: "qwen", base_url: "https://a.cn-beijing.maas.aliyuncs.com", q: "plus" })
    expect(query("https://{workspace}.cn-beijing.maas.aliyuncs.com").base_url).toBe("https://{workspace}.cn-beijing.maas.aliyuncs.com")
    for (const unsafe of ["https://user:secret@a.example/v1", "https://a.example?key=secret", "http://a.example", "sk-secret", ""]) expect(query(unsafe).base_url).toBe("")
    expect(normalizeModel({ id: "gem" }, { model_prefix: "google/" }).id).toBe("google/gem")
  })

  it("excludes added, retired, unsupported and unknown models from picking", () => {
    for (const status of ["retired", "configured", "unknown"]) expect(canPick({ id: "x", status })).toBe(false)
    expect(canPick({ id: "x", status: "new" })).toBe(true)
    expect(canPick({ id: "x", gateway_supported: true })).toBe(true)
    expect(canPick({ id: "x", gateway_supported: false })).toBe(false)
  })
})

describe("inline pricing", () => {
  it("matches catalog rounding at the minimum positive microdollar", () => {
    expect(catalogRate({ id: "tiny", input_per_mtok: 1e-7, output_per_mtok: 0, cache_read_per_mtok: -1e-8 }))
      .toEqual({ currency: "USD", input_microdollars_per_1m: 1, output_microdollars_per_1m: 0 })
  })

  it("preserves account cache rates ahead of catalog data on a new route", () => {
    const catalog = new Map([["x", { currency: "USD", input_microdollars_per_1m: 1, output_microdollars_per_1m: 2,
      cache_read_microdollars_per_1m: 400, cache_write_microdollars_per_1m: 500 }]])
    const result = accountRates(catalog, { currency: "USD", cache_read_microdollars_per_1m: 0 })
    expect(result.get("x")).toEqual({ currency: "USD", input_microdollars_per_1m: 1,
      output_microdollars_per_1m: 2, cache_read_microdollars_per_1m: 0 })
    expect(catalog.get("x")?.cache_write_microdollars_per_1m).toBe(500)
  })

  it("allows matching non-USD currency between custom provider defaults and inline model prices", () => {
    const cnyPrices = new Map([["x", { currency: "CNY", input_microdollars_per_1m: 2_000_000, output_microdollars_per_1m: 8_000_000 }]])
    const result = accountRates(cnyPrices, { currency: "CNY", cache_read_microdollars_per_1m: 200_000 })
    expect(result.get("x")).toEqual({
      currency: "CNY",
      input_microdollars_per_1m: 2_000_000,
      output_microdollars_per_1m: 8_000_000,
      cache_read_microdollars_per_1m: 200_000,
    })
  })

  it("uses resolved prices including free and missing cache rates", () => {
    const current = { currency: "USD", input: 2, output: 3, cache_read: .25, cache_write: .5 }
    expect(editRate(resolvedRate(current), "3", "4")).toEqual({
      currency: "USD", input_microdollars_per_1m: 3000000, output_microdollars_per_1m: 4000000,
      cache_read_microdollars_per_1m: 250000, cache_write_microdollars_per_1m: 500000,
    })
    const card = resolvedRate({ ...current, cache_read: 0, cache_write: null })
    expect(card.cache_read_microdollars_per_1m).toBe(0)
    expect(card.cache_write_microdollars_per_1m).toBeUndefined()
  })

  it("keeps catalog tiers and cache lifetime rules through suggestions, edits and account defaults", () => {
    const tiers = [{ above_tokens: 200_000, input_microdollars_per_1m: 6_000_000,
      output_microdollars_per_1m: 30_000_000, cache_read_microdollars_per_1m: 600_000 }]
    const rate = { currency: "USD", input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 15_000_000,
      cache_read_microdollars_per_1m: 300_000, cache_write_microdollars_per_1m: 3_750_000,
      explicit_cache_read_microdollars_per_1m: 450_000, cache_write_1h_microdollars_per_1m: 7_500_000,
      explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000, tiers }
    expect(suggestedRate({ id: "m", suggested_rate_card: { source: "catalog", ...rate } })).toEqual(rate)
    expect(suggestedRate({ id: "bad", suggested_rate_card: { ...rate, tiers: [{ above_tokens: 0, input_microdollars_per_1m: 1, output_microdollars_per_1m: 2 }] } })).toBeUndefined()
    expect(suggestedRate({ id: "bad", suggested_rate_card: { ...rate, cache_write_1h_bps: -1 } })).toBeUndefined()
    expect(editRate(rate, "4", "20")).toMatchObject({ input_microdollars_per_1m: 4_000_000, output_microdollars_per_1m: 20_000_000,
      cache_write_1h_bps: 20_000, explicit_cache_read_bps: 1_000, tiers })
    expect(editRate(rate, "4", "20", "CNY")).toEqual({ currency: "CNY", input_microdollars_per_1m: 4_000_000,
      output_microdollars_per_1m: 20_000_000, explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000 })
    const effective = accountRates(new Map([["m", rate]]), { currency: "USD", cache_read_microdollars_per_1m: 0 }).get("m")
    expect(effective).toEqual({ currency: "USD", input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 15_000_000,
      cache_read_microdollars_per_1m: 0, explicit_cache_read_microdollars_per_1m: 450_000,
      cache_write_1h_microdollars_per_1m: 7_500_000, explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000, tiers })
  })
})

it("checks the same currency and safe integer boundaries as the model editor", () => {
  expect(editRate({ currency: " usd ", cache_read_microdollars_per_1m: 0 }, "1", "2"))
    .toMatchObject({ currency: "USD", cache_read_microdollars_per_1m: 0 })
  expect(() => editRate({ currency: "USD", cache_write_microdollars_per_1m: 2 ** 53 }, "1", "2")).toThrow()
  expect(editRate({ currency: "CNY" }, "1", "2")).toMatchObject({ currency: "CNY", input_microdollars_per_1m: 1000000 })
  expect(() => editRate({ currency: "EURO" }, "1", "2")).toThrow()
  expect(accountRates(new Map([["x", { currency: "USD", input_microdollars_per_1m: 1000000, output_microdollars_per_1m: 2000000 }]]), { currency: "CNY", cache_read_microdollars_per_1m: 50000 }).get("x")).toEqual({ currency: "USD", input_microdollars_per_1m: 1000000, output_microdollars_per_1m: 2000000 })
  expect(() => accountRates(new Map([["x", { currency: "EURO" }]]), { currency: "CNY" })).toThrow()
})

it("round trips safe rates and leaves unrelated cards on the server", () => {
  const current = { currency: "usd", input_microdollars_per_1m: 9007199254740989 }
  const invalid = { currency: "USD", cache_read_microdollars_per_1m: 2 ** 53 }
  expect(microInput(current.input_microdollars_per_1m)).toBe("9007199254.740989")
  const price = editRate(current, microInput(current.input_microdollars_per_1m), "4")
  expect(price.input_microdollars_per_1m).toBe(9007199254740989)
  const [a, b] = saved.deployments
  const previous = { ...saved, deployments: [{ ...a, rate_card: current }, { ...b, rate_card: invalid }] }
  expect(accountWrite(previous, draft, "", false).deployments).toEqual(saved.deployments)
  const edited = [{ ...a, rate_card: price }, { ...previous.deployments[1], enabled: true }]
  expect(accountWrite(previous, draft, "", false, edited).deployments)
    .toEqual([{ ...a, rate_card: price }, { ...b, enabled: true }])
  expect(rates(new FormData(), invalid)).toBeUndefined()
  expect(() => accountRates(new Map([["a", price]]), invalid)).toThrow()
})
