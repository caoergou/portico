import { readFileSync } from "node:fs"
import { join } from "node:path"
import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import ReferencePage from "../reference"
import { ReferenceContent } from "../reference/blocks"
import { ClientIcon, clients, compatible, type SetupClient } from "../reference/clients"
import type { Model } from "../reference/examples"
import { OsIcon, operatingSystems } from "../reference/os-icons"
import { OsToggle } from "./os-toggle"
import ToolsPage, { ClientSetup } from "../tools"
import type { IssuedKeys } from "./issued-keys"
import { Verification } from "./installer"
import { Setup } from "./manual"
import {
  buildsFor, chooseClient, computerKeyName, configPath, defaultSetupPath, manual, verificationEvidence,
  preferencesFrom, resolveClaudeTiers, settings, setupCommand, setupQuery, success, validBuilds, validUsage, verifiedModel, type Build,
} from "./presets"

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

const base = "https://fixture.test"
const issued: IssuedKeys = { keyFor: () => undefined, unsaved: false, pending: false, error: undefined, asked: undefined, issue: () => {}, markUsed: () => {}, forget: () => {} }
const models: Model[] = [
  { id: "messages", protocols: ["anthropic"], claude: false },
  { id: "team/native", protocols: ["anthropic", "gemini"], claude: true },
  { id: "code", protocols: ["openai-responses"], claude: false },
  { id: "chat", protocols: ["openai-chat"], claude: false },
]
// The file names the gateway serves, read from its whitelist.
const gatewaySource = readFileSync(join(__dirname, "../../../../internal/gateway/connect_bin.go"), "utf8")
const served: Build[] = [...gatewaySource.matchAll(/\{OS: "(\w+)", Arch: "(\w+)", Filename: "([^"]+)"\}/g)]
  .map(([, os, arch, filename]) => ({ os, arch, filename, url: `/connect/bin/${os}/${arch}` }))
const build = served.find((b) => b.os === "linux" && b.arch === "amd64")!
const config = (c: SetupClient) => settings(c, models, {}, "unix", base)!.config
const usage = { capability: "model:team/native", status: "ok", client: "claude-code" }

describe("client presets", () => {
  it("recognizes the key of a computer by the name that the gateway gives it", () => {
    const source = readFileSync(join(__dirname, "../../../../internal/access/cli_logins.go"), "utf8")
    expect(computerKeyName("laptop")).toBe("laptop" + source.match(/const cliKeySuffix = "([^"]+)"/)![1])
    const now = Date.parse("2026-12-18T09:00:00Z")
    const row = { time: "2026-12-18T08:59:50Z", request_id: "a", status: "ok", capability: "model:any", client: "opencode", key: "laptop-tollarch", key_id: "new" }
    const seen = (change: object) => verificationEvidence([{ ...row, ...change }], undefined, "", [], new Set(), now, "new", computerKeyName("laptop")).match
    expect(seen({})?.request_id).toBe("a")
    for (const change of [{ key_id: "previous" }, { key_id: undefined }, { key: "desktop-tollarch" }, { key: undefined }, { status: "error" }, { capability: "search:web" }]) expect(seen(change)).toBeUndefined()
    // Without a client and without a name nothing is confirmed.
    expect(verificationEvidence([row], undefined, "", [], new Set(), now).match).toBeUndefined()
  })

  it("keeps ten minutes only for the approved computer and five for a selected client", () => {
    const now = Date.parse("2026-12-18T09:00:00Z")
    const minute = 60_000
    const row = { ...usage, key_id: "new", key: "laptop-tollarch", request_id: "request" }
    const check = (age: number, manual = false) => verificationEvidence(
      [{ ...row, time: new Date(now - age).toISOString() }], manual ? "claude" : undefined, "team/native",
      models, new Set(), now, "new", manual ? undefined : row.key,
    ).match
    expect(check(10 * minute)?.request_id).toBe(row.request_id)
    expect(check(10 * minute + 1)).toBeUndefined()
    expect(check(-minute - 1)).toBeUndefined()
    expect(check(5 * minute, true)?.request_id).toBe(row.request_id)
    expect(check(5 * minute + 1, true)).toBeUndefined()
  })

  it("accepts any Anthropic Messages model for Claude Code while preferring native models first", () => {
    expect(compatible("claude", models[0])).toBe(true)
    expect(compatible("claude", { ...models[3], claude: true })).toBe(false)
    expect(compatible("codex", models[3])).toBe(false)
    expect(config("codex").model).toBe("code")
    expect(config("claude").model).toBe("team/native")
    expect(settings("claude", [models[0]], {}, "unix", base)?.config.model).toBe("messages")
    expect(config("cursor").model).toBe("chat")
    expect(config("gemini-cli").protocol).toBe("gemini")
  })

  it("labels Gemini CLI snippets as shell or PowerShell rather than cURL and renders distinct client vector icons", () => {
    const unixHtml = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(Setup, {
        config: config("gemini-cli"),
        models,
        prefs: { path: "manual" },
        update: () => undefined,
        seen: () => undefined,
        issued,
      }),
    }))
    expect(unixHtml).toContain("Shell (Bash / zsh)")
    expect(unixHtml).not.toContain(">cURL<")

    const winHtml = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(Setup, {
        config: { ...config("gemini-cli"), platform: "windows" },
        models,
        prefs: { path: "manual" },
        update: () => undefined,
        seen: () => undefined,
        issued,
      }),
    }))
    expect(winHtml).toContain("PowerShell")

    const svgs = clients
      .filter((c) => c !== "claude" && c !== "codex")
      .map((c) => renderToStaticMarkup(createElement(ClientIcon, { client: c })))
    expect(new Set(svgs).size).toBe(5)

    const refHtml = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(ReferenceContent, { base, models }),
    }))
    for (const label of ["cURL", "Python", "PowerShell"]) expect(refHtml).toContain(label)
  })

  it("prefers a requested client, compatible model or successful history", () => {
    const pick = (params: string) => chooseClient(models, new URLSearchParams(params), [usage])
    expect(pick("client=cursor")).toBe("cursor")
    expect(pick("model=code")).toBe("codex")
    expect(pick("client=constructor")).toBe("claude")
    expect(pick("client=curl")).toBe("claude")
    expect(settings("gemini-cli", models, { model: "team/native" }, "windows", base)?.config)
      .toMatchObject({ model: "team/native", protocol: "gemini", platform: "windows" })
    expect(settings("codex", models.slice(0, 2), {}, "unix", base)).toBeNull()
  })

  it("recognizes only successful model calls with an explicit client identity", () => {
    expect(success(usage, "claude")).toBe(true)
    expect(success(usage, "codex")).toBe(false)
    expect(success({ ...usage, status: "denied" }, "claude")).toBe(false)
    expect(success({ ...usage, capability: "mcp:test" }, "claude")).toBe(false)
    const old = { status: "ok", capability: "model:x" }
    for (const client of [undefined, "other", "none", "curl", "anthropic-sdk", "openai-sdk", "browser"]) {
      for (const target of clients) expect(success({ ...old, client }, target)).toBe(false)
    }
    expect(validUsage({ recent: [old] })).toBe(true)
  })

  it("only verifies a newly issued key with a successful request from that key", () => {
    const now = Date.parse("2026-12-18T09:00:00Z")
    const recent = { ...usage, time: "2026-12-18T08:59:45Z", request_id: "legacy" }
    const other = { ...recent, key_id: "other", request_id: "other-request" }
    const issued = { ...recent, key_id: "issued", request_id: "first-request" }
    const check = (rows: Parameters<typeof verificationEvidence>[0], keyId?: string) =>
      verificationEvidence(rows, "claude", "team/native", models, new Set(), now, keyId)
    const unrelated = [other, recent, { ...issued, status: "denied" }, { ...issued, status: "pending" }]
    expect(check(unrelated, "issued").match).toBeUndefined()
    expect(check(unrelated, "issued").activity).toBeUndefined()
    expect(check([...unrelated, issued], "issued").match?.request_id).toBe("first-request")
    expect(check([recent]).match?.request_id).toBe("legacy")
    expect(validUsage({ recent: [issued, recent] })).toBe(true)
    expect(validUsage({ recent: [{ ...issued, key_id: 42 } as unknown as typeof issued] })).toBe(false)
  })

  it("links to usage for the issued key, including clients that require a manual check", () => {
    const render = (client: SetupClient, keyId?: string) => renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(Verification, {
        client, model: "team/native", models, keyId, active: false, setActive: () => {}, onSuccess: () => {},
      }),
    }))
    expect(render("claude", "issued")).toContain('href="/usage?key=issued"')
    expect(render("gemini-cli", "issued")).toContain('href="/usage?model=team%2Fnative&amp;key=issued"')
    expect(render("claude")).toContain('href="/usage"')
    expect(render("gemini-cli")).toContain('href="/usage?model=team%2Fnative"')
  })

  it("only labels successful calls with public IDs from the current directory", () => {
    const call = { ...usage, capability: "model:hidden-fixture/echo" }
    const directory = [...models, { ...models[0], id: "echo" }]
    expect(verifiedModel(call, directory)).toBe("echo")
    expect(verifiedModel({ ...call, requested_model: "hidden-fixture/team/native" }, directory)).toBe("team/native")
    expect(verifiedModel({ ...call, requested_model: "team/native" }, directory)).toBe("team/native")
    expect(verifiedModel(call, models)).toBe("")
    expect(verifiedModel({ ...call, requested_model: "unknown" }, directory)).toBe("")
    expect(verifiedModel({ ...call, capability: "model:hidden-fixture" }, directory)).toBe("")
  })

  it("uses a distinct Codex profile and mergeable Claude settings, with placeholders only", () => {
    expect(configPath(config("codex"))).toBe("~/.codex/tollarch.config.toml")
    expect(configPath({ ...config("codex"), platform: "windows" })).toBe("%USERPROFILE%\\.codex\\tollarch.config.toml")
    // Codex refuses a [profiles.tollarch] section next to a profile file, and env_key next to a key command.
    expect(manual(config("codex"))).not.toMatch(/\[profiles|env_key/)
    expect(configPath({ ...config("claude"), platform: "windows" })).toBe("%USERPROFILE%\\.claude\\settings.json")
    expect(JSON.parse(manual(config("claude"))).env.ANTHROPIC_AUTH_TOKEN).toBe("YOUR_TOLLARCH_API_KEY")
    expect(manual(config("cursor"))).toContain(base + "/v1")
    expect(JSON.parse(manual(config("claude"), "pk_live_test_123")).env.ANTHROPIC_AUTH_TOKEN).toBe("pk_live_test_123")
    expect(manual(config("cursor"), "pk_live_test_123")).toContain("OpenAI API Key: pk_live_test_123")
    expect(manual(config("cursor"), "pk_live_test_123")).not.toContain("YOUR_TOLLARCH_API_KEY")
  })

  it("accepts only the builds the gateway can serve, the usual processor first", () => {
    expect(served.map((b) => b.filename)).toHaveLength(6)
    expect(validBuilds({ available: true, targets: served })).toBe(true)
    for (const os of operatingSystems) expect(buildsFor(served, os)[0].arch, os).toBe(os === "macos" ? "arm64" : "amd64")
    expect(validBuilds({ available: true, targets: [{ ...build, url: "https://elsewhere.test/x" }] })).toBe(false)
    expect(validBuilds({ available: true, targets: [{ ...build, filename: "a b;rm" }] })).toBe(false)
  })

  it("gives one setup command, quotes the address and asks for HTTP explicitly", () => {
    const claude = config("claude")
    const codex = config("codex")
    expect(setupCommand(codex)).toBe(`tollarch setup codex --base 'https://fixture.test' --model '${codex.model}'`)
    const tiers = ["opus", "sonnet", "haiku", "subagent"].map((tier) => `--${tier}-model 'team/native'`)
    expect(setupCommand(claude)).toBe(["tollarch setup claude --base 'https://fixture.test' --model 'team/native'", ...tiers].join(" \\\n  "))
    expect(setupCommand(claude)).not.toMatch(/TOLLARCH_CONNECT_CODE|--force|sudo/)
    expect(setupCommand(config("cursor"))).toBeNull()
    expect(setupCommand({ ...claude, base: "https://x.test/'$(id)" })).toBeNull()
    for (const platform of ["unix", "windows"] as const) {
      expect(setupCommand({ ...codex, base: "http://local.test", platform }))
        .toBe(`tollarch setup codex --base 'http://local.test' --model '${codex.model}' --allow-http`)
    }
  })

  it("carries the choices to the Command line page and back", () => {
    const chosen = { model: "team/native", os: "windows", claudeTiers: { opus: "messages", haiku: "team/native" } } as const
    const query = setupQuery("claude", chosen)
    expect(preferencesFrom(new URLSearchParams(query))).toEqual(chosen)
    expect(chooseClient(models, new URLSearchParams(query))).toBe("claude")
    // Tier models belong to Claude Code only.
    expect(preferencesFrom(new URLSearchParams(setupQuery("codex", chosen)))).toEqual({ model: "team/native", os: "windows" })
    expect(preferencesFrom(new URLSearchParams("?os=beos"))).toEqual({ model: "" })
    const before = settings("claude", models, chosen, "unix", base)!.config
    const after = settings("claude", models, preferencesFrom(new URLSearchParams(query)), "unix", base)!.config
    expect(after).toEqual(before)
    expect(setupCommand(after)).toContain("--opus-model 'messages'")
  })
})

describe("multi-model gateway configuration and OS icons", () => {
  const catalog: Model[] = [
    { id: "claude-sonnet-4-5", protocols: ["anthropic"], claude: true },
    { id: "claude-opus-4-5", protocols: ["anthropic"], claude: true },
    { id: "claude-haiku-4-5", protocols: ["anthropic"], claude: true },
    { id: "gpt-5", protocols: ["openai-responses", "openai-chat"], claude: false },
    { id: "tollarch/coding", protocols: ["openai-chat", "openai-responses"], claude: false },
  ]

  it("populates all Claude Code tier env vars and defaults coding clients to tollarch/coding when entitled", () => {
    expect(resolveClaudeTiers(catalog.slice(0, 3), "claude-sonnet-4-5")).toEqual({
      opus: "claude-opus-4-5",
      sonnet: "claude-sonnet-4-5",
      haiku: "claude-haiku-4-5",
      subagent: "claude-haiku-4-5",
    })
    const claudeCfg = settings("claude", catalog, {}, "unix", base)!.config
    const claudeEnv = JSON.parse(manual(claudeCfg)).env
    expect(claudeEnv).toMatchObject({
      ANTHROPIC_BASE_URL: base,
      ANTHROPIC_MODEL: "claude-sonnet-4-5",
      ANTHROPIC_DEFAULT_OPUS_MODEL: "claude-opus-4-5",
      ANTHROPIC_DEFAULT_SONNET_MODEL: "claude-sonnet-4-5",
      ANTHROPIC_DEFAULT_HAIKU_MODEL: "claude-haiku-4-5",
      CLAUDE_CODE_SUBAGENT_MODEL: "claude-haiku-4-5",
    })

    const ocCfg = settings("opencode", catalog, {}, "unix", base)!.config
    const ocJson = JSON.parse(manual(ocCfg))
    expect(ocJson.model).toBe("tollarch/tollarch/coding")
    expect(Object.keys(ocJson.provider.tollarch.models)).toEqual(["tollarch/coding", "gpt-5"])

    const piCfg = settings("pi", catalog, {}, "unix", base)!.config
    const piJson = JSON.parse(manual(piCfg))
    expect(piJson.providers.tollarch.models.map((m: { id: string }) => m.id)).toEqual(["tollarch/coding", "gpt-5"])

    const codexCfg = settings("codex", catalog, {}, "unix", base)!.config
    expect(codexCfg.model).toBe("tollarch/coding")
    expect(manual(codexCfg)).toContain('model = "tollarch/coding"')

    const cursorCfg = settings("cursor", catalog, {}, "unix", base)!.config
    expect(manual(cursorCfg)).toContain("Model: tollarch/coding")
    expect(manual(cursorCfg)).toContain("Other authorized models: gpt-5")

    const customClaudeCfg = settings("claude", catalog, {
      claudeTiers: { opus: "claude-sonnet-4-5", subagent: "claude-sonnet-4-5" },
    }, "unix", base)!.config
    for (const platform of ["unix", "windows"] as const) {
      const command = setupCommand({ ...customClaudeCfg, platform })
      expect(command).toContain("--opus-model 'claude-sonnet-4-5'")
      expect(command).toContain("--subagent-model 'claude-sonnet-4-5'")
      expect(command).toContain("--haiku-model 'claude-haiku-4-5'")
    }
  })

  it("renders distinct vector SVGs for macOS, Linux, and Windows", () => {
    const svgs = operatingSystems.map((os) => renderToStaticMarkup(createElement(OsIcon, { os })))
    expect(new Set(svgs).size).toBe(3)
  })

  it("shows each system's icon beside its name in the switch", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(OsToggle, { value: "linux", onChange: () => {} }) }))
    const buttons = html.match(/<button.*?<\/button>/gs) ?? []
    expect(buttons).toHaveLength(3)
    operatingSystems.forEach((os, i) => {
      expect(buttons[i]).toContain(renderToStaticMarkup(createElement(OsIcon, { os })))
      expect(buttons[i].replace(/<[^>]+>/g, "").trim()).not.toBe("")
    })
  })
})

describe("issue #316 regressions: CLI availability, tier ordering, recent verification, and API reference tabs", () => {
  const demoModels: Model[] = [
    { id: "demo-haiku-4-5", protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"], claude: true },
    { id: "demo-sonnet-4-5", protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"], claude: true },
    { id: "tollarch/coding", protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"], claude: true },
    { id: "tollarch/fast", protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"], claude: true },
    { id: "demo-gpt-5", protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"], claude: false },
    { id: "demo-gpt-5-mini", protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"], claude: false },
  ]
  const mockPortal = (table: Record<string, unknown>) => {
    vi.spyOn(portal, "usePortal").mockImplementation((path: string | null) => ({
      data: (path && table[path]) ?? { recent: [] },
      loading: false,
      error: null,
      reload: vi.fn(),
    }))
  }

  it("falls back to manual setup when CLI binaries are unavailable while honoring explicit tab selection", () => {
    expect(defaultSetupPath("claude", "linux", undefined)).toBe("tool")
    expect(defaultSetupPath("claude", "linux", [])).toBe("manual")
    expect(defaultSetupPath("claude", "macos", [build])).toBe("manual")
    expect(defaultSetupPath("claude", "linux", [build])).toBe("tool")
    expect(defaultSetupPath("cursor", "linux", served)).toBe("manual")

    mockPortal({ "/connect/bin/manifest.json": { available: false, targets: [] } })
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(ClientSetup, { base, models: demoModels, hash: "#connect-tools" }),
    }))
    expect(html).not.toContain("This gateway does not offer tollarch for this system")
    expect(html).toContain("Create key &amp; copy ready config")
  })

  it("defaults Claude Code to tollarch/coding, orders Opus/Sonnet/Haiku by capability, and renders an honest summary", () => {
    const sel = settings("claude", demoModels, {}, "unix", base)!
    expect(sel.selected.id).toBe("tollarch/coding")
    expect(sel.config.claudeTiers).toEqual({
      opus: "demo-sonnet-4-5", sonnet: "demo-sonnet-4-5", haiku: "demo-haiku-4-5", subagent: "demo-haiku-4-5",
    })
    expect(settings("claude", demoModels.slice(0, 2), {}, "unix", base)!.selected.id).toBe("demo-sonnet-4-5")
    expect(resolveClaudeTiers(demoModels.slice(0, 2), "demo-haiku-4-5")).toEqual({
      opus: "demo-sonnet-4-5", sonnet: "demo-sonnet-4-5", haiku: "demo-haiku-4-5", subagent: "demo-haiku-4-5",
    })
    const translated: Model[] = [
      { id: "gpt-5-mini", protocols: ["anthropic"], claude: false },
      { id: "gpt-5", protocols: ["anthropic"], claude: false },
      { id: "o3", protocols: ["anthropic"], claude: false },
    ]
    expect(resolveClaudeTiers(translated, "gpt-5")).toEqual({
      opus: "o3", sonnet: "gpt-5", haiku: "gpt-5-mini", subagent: "gpt-5-mini",
    })

    mockPortal({ "/connect/bin/manifest.json": { available: false, targets: [] } })
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(ClientSetup, { base, models: demoModels, hash: "#connect-tools" }),
    }))
    expect(html).toContain("Opus → demo-sonnet-4-5 · Sonnet → demo-sonnet-4-5 · Haiku → demo-haiku-4-5")
  })

  it("matches recent test requests within the lookback window while ignoring stale, denied, other-client, or retried IDs", () => {
    const now = Date.parse("2026-12-18T09:00:00Z")
    const justSent = {
      request_id: "req-recent", time: "2026-12-18T08:59:45Z", client: "claude-code",
      capability: "model:managed/demo-sonnet-4-5", requested_model: "tollarch/coding", is_slot: true, status: "ok",
    }
    const stale = { ...justSent, request_id: "req-stale", time: "2026-12-18T08:40:00Z" }
    const untimed = { request_id: "req-untimed", client: "claude-code", capability: "model:native", status: "ok" }
    const denied = { ...justSent, request_id: "req-denied", status: "denied" }
    const wrongClient = { ...justSent, request_id: "req-codex", client: "codex" }

    const ignored = new Set<string>()
    const check = (rows: Parameters<typeof verificationEvidence>[0], model = "tollarch/coding") =>
      verificationEvidence(rows, "claude", model, demoModels, ignored, now)
    const unrelated = ["curl", "other", "none", "anthropic-sdk", undefined].map(client => ({ ...justSent, client }))
    const wrongModel = { ...justSent, requested_model: "tollarch/fast" }
    const rejected = [...unrelated, wrongClient, wrongModel, denied, stale, untimed, { ...justSent, request_id: "" },
      { ...justSent, time: "2026-12-18T09:02:00Z" }, { ...justSent, requested_model: undefined }]
    expect(check(rejected).match).toBeUndefined()
    expect(check([...rejected, justSent]).match?.request_id).toBe("req-recent")
    expect(check([justSent], "demo-sonnet-4-5").match).toBeUndefined()
    expect(check([{ ...justSent, requested_model: "other/tollarch/coding", is_slot: false }]).match).toBeUndefined()
    ignored.add("req-recent")
    expect(check([justSent]).match).toBeUndefined()
  })

  it("renders the shared Client wizard | API reference tab bar on /api-reference and clears need-key state when keys exist", () => {
    mockPortal({
      "/portal/api/me": { principal: { user: "bob" }, public_url: base },
      "/portal/api/models": {
        models: [{ id: "tollarch/coding", availability: "ready", claude_code: true, client_protocols: ["anthropic", "openai-chat"] }],
      },
      "/portal/api/keys": { keys: [{ id: "k1" }] },
      "/connect/bin/manifest.json": { available: false, targets: [] },
    })

    const refHtml = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(ReferencePage) }))
    expect(refHtml).toContain('role="tablist"')
    expect(refHtml).toContain("Client wizard")
    expect(refHtml).toContain("API reference")

    const toolsHtml = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(ToolsPage, { hash: "#member-connect", title: "Client setup" }),
    }))
    expect(toolsHtml).not.toContain("Ready")
    expect(toolsHtml).toContain("Replace YOUR_TOLLARCH_API_KEY with your saved key")
    expect(toolsHtml).not.toContain("Command line")
    expect(toolsHtml).not.toContain('href="/keys"')
    expect(refHtml.split("</header>")[0]).not.toContain('href="/keys"')
    expect(refHtml).toContain('href="/keys"') // Recovery link for unauthenticated requests.
    expect(toolsHtml).not.toContain("Create a key for manual setup.")
    expect(toolsHtml).toContain("Create new key &amp; copy config")
    expect(toolsHtml).not.toContain("Create key &amp; copy ready config")
    expect(chooseClient(demoModels, new URLSearchParams(), [{ status: "ok", capability: "model:demo-gpt-5", client: "cursor" }])).toBe("claude")
  })
})

describe("unsupported client guidance by role (#24 item 14)", () => {
  const mockPortal = (table: Record<string, unknown>) => {
    vi.spyOn(portal, "usePortal").mockImplementation((path: string | null) => ({
      data: (path && table[path]) ?? { recent: [] },
      loading: false,
      error: null,
      reload: vi.fn(),
    }))
  }
  const view = (me: Record<string, unknown>, locale = "en") => {
    vi.restoreAllMocks()
    vi.stubGlobal("localStorage", { getItem: () => locale })
    mockPortal({
      "/portal/api/me": { public_url: base, ...me },
      // The gateway offers only chat models, so Claude Code has no protocol match.
      "/portal/api/models": { models: [{ id: "chat-only", availability: "ready", client_protocols: ["openai-chat"] }] },
      "/portal/api/keys": { keys: [] },
      "/connect/bin/manifest.json": { available: false, targets: [] },
    })
    return renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(ToolsPage, { hash: "#connect-tools?client=claude", title: "Client setup" }),
    }))
  }
  const memberSession = { principal: { user: "bob", admin: false }, can_administer: false }
  // A personal key keeps the owner's admin role for data calls but cannot administer.
  const adminPersonalKey = { principal: { user: "alice", admin: true, key_id: "key-alice", key_name: "alice-laptop" }, can_administer: false }
  const adminSession = { principal: { user: "alice", admin: true }, can_administer: true }

  it("keeps the member guidance for a member and an administrator personal key", () => {
    for (const me of [memberSession, adminPersonalKey]) {
      const html = view(me)
      expect(html).toContain("Claude Code needs a model that supports Anthropic Messages. Ask your administrator for one.")
      expect(html).not.toContain("Add one on the Providers page.")
    }
  })

  it("points an administrator session to the Providers page", () => {
    const html = view(adminSession)
    const plain = html.replace(/<[^>]+>/g, "")
    expect(plain).toContain("Claude Code needs a model that supports Anthropic Messages. Add one on the Providers page.")
    expect(html).toMatch(/<a[^>]*href="\/vendors"[^>]*>Providers<\/a>/)
    expect(html).not.toContain("Ask your administrator")
  })

  it("renders the administrator and member guidance in Chinese", () => {
    const admin = view(adminSession, "zh-CN")
    expect(admin.replace(/<[^>]+>/g, "")).toContain("Claude Code 需要支持 Anthropic Messages 的模型，请在「供应商」页面添加。")
    expect(admin).toMatch(/<a[^>]*href="\/vendors"[^>]*>供应商<\/a>/)
    expect(admin).not.toContain("请联系管理员")
    const member = view(memberSession, "zh-CN")
    expect(member).toContain("Claude Code 需要支持 Anthropic Messages 的模型，请联系管理员开通。")
    expect(member).not.toContain("「供应商」页面")
  })
})
