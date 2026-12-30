import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"
import { I18nProvider, type Locale } from "@/i18n"
import { TimeZoneProvider } from "@/lib/time-zone"
import { Setup } from "./manual"
import type { ManifestQuery } from "@/lib/cli-manifest"
import type { IssuedKeys } from "./issued-keys"
import { setupCommand, type Config, type Preferences } from "./presets"

let activeLocale: Locale = "en"

vi.mock("@/lib/prefs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/prefs")>()
  return {
    ...actual,
    readPref: (k: string) => (k === actual.LOCALE_KEY ? activeLocale : null),
    writePref: () => {},
  }
})

vi.mock("./installer", () => ({
  SetupTool: () => null,
  Verification: () => null,
}))

const config: Config = {
  client: "claude",
  base: "https://ai.example.com",
  model: "claude-sonnet-4",
  protocol: "anthropic",
  platform: "unix",
  os: "macos",
}

const issued: IssuedKeys = { keyFor: () => undefined, unsaved: false, pending: false, error: undefined, asked: undefined, issue: () => {}, markUsed: () => {}, forget: () => {} }

const texts = (html: string) => html.replace(/&#x27;/g, "'").replace(/<[^>]+>/g, "\n")

const offeredBuild = { data: { available: true, targets: [{ os: "darwin", arch: "arm64", filename: "tollarch-darwin-arm64", url: "/connect/bin/darwin/arm64" }] }, loading: false, error: null, reload: () => {} } as unknown as ManifestQuery
function renderSetup(locale: Locale, prefs: Preferences, shown = config, manifest: ManifestQuery = offeredBuild, keys = issued) {
  activeLocale = locale
  return renderToStaticMarkup(
    createElement(
      I18nProvider,
      null,
      createElement(
        TimeZoneProvider,
        { local: "UTC", children: createElement(Setup, { config: shown, manifest, models: [], prefs, update: () => {}, seen: () => {}, issued: keys }) },
      ),
    ),
  )
}

describe("Setup assistant tab", () => {
  it("renders one-prompt and undo blocks pointing to /connect/agent.md in English", () => {
    const html = renderSetup("en", { path: "agent" })
    expect(html).toContain("Follow https://ai.example.com/connect/agent.md to set up Claude Code with Tollarch.")
    expect(html).toContain("To undo it later")
    expect(html).toContain("Follow https://ai.example.com/connect/agent.md to remove Tollarch from Claude Code.")
    expect(html).toContain("Your browser opens once to ask for permission.")
    expect(html).toContain("never asks for a key in chat.")
    expect(html).toContain("The key is saved on this computer and never appears in chat.")
    expect(html).toContain("Manual setup")
    expect(html).not.toContain("tla_")
    expect(html).not.toContain("ANTHROPIC_AUTH_TOKEN")
    expect(html).not.toContain("TOLLARCH_API_KEY")
  })

  it("renders one-prompt and undo blocks pointing to /connect/agent.md in Chinese", () => {
    const html = renderSetup("zh-CN", { path: "agent" })
    expect(html).toContain("请按 https://ai.example.com/connect/agent.md 的说明，为 Claude Code 配置 Tollarch。")
    expect(html).toContain("以后如需撤销")
    expect(html).toContain("请按 https://ai.example.com/connect/agent.md 的说明，从 Claude Code 移除 Tollarch 并恢复原有设置。")
    expect(html).toContain("浏览器会打开一次请求授权")
    expect(html).toContain("不会让你在聊天里粘贴密钥。")
    expect(html).toContain("密钥只保存在这台电脑上，不会出现在聊天记录里")
    expect(html).toContain("手动配置")
    expect(html).not.toContain("tla_")
    expect(html).not.toContain("ANTHROPIC_AUTH_TOKEN")
    expect(html).not.toContain("TOLLARCH_API_KEY")
  })

  it("carries the model and the tiers chosen on the page, as the command does", () => {
    const chosen = { ...config, model: "tollarch/coding", claudeTiers: { opus: "claude-opus-4-5", sonnet: "tollarch/coding", haiku: "claude-haiku-4-5", subagent: "claude-haiku-4-5" } }
    const options = "--model tollarch/coding --opus-model claude-opus-4-5 --sonnet-model tollarch/coding --haiku-model claude-haiku-4-5 --subagent-model claude-haiku-4-5"
    expect(renderSetup("en", { path: "agent" }, chosen)).toContain(`set up Claude Code with Tollarch. Use these options with tollarch setup: ${options}<`)
    expect(renderSetup("zh-CN", { path: "agent" }, chosen)).toContain(`配置 Tollarch。运行 tollarch setup 时加上这些选项：${options}<`)
    expect(setupCommand(chosen)!.replace(/[\\\n']+/g, "").replace(/ +/g, " ")).toContain(options)
    // Removing needs no choices.
    expect(renderSetup("en", { path: "agent" }, chosen)).toContain("to remove Tollarch from Claude Code.<")
  })

  it("offers an assistant only where tollarch can do the setup", () => {
    const manifest = (targets: object[]) => ({ data: { available: true, targets }, loading: false, error: null, reload: () => {} }) as unknown as ManifestQuery
    const linux = manifest([{ os: "linux", arch: "amd64", filename: "tollarch-linux-amd64", url: "/connect/bin/linux/amd64" }])
    expect(texts(renderSetup("en", {}, config, linux))).not.toContain("Command line")
    expect(texts(renderSetup("en", {}, config, linux))).toContain("Manual setup")
    expect(texts(renderSetup("en", { path: "tool" }, config, manifest([])))).not.toContain("Command line")
    const offered = (html: string) => /Ask an assistant|让助手配置/.test(texts(html))
    expect(offered(renderSetup("en", {}, { ...config, os: "linux" }, linux))).toBe(true)
    expect(offered(renderSetup("en", {}, config, offeredBuild))).toBe(true)
    expect(offered(renderSetup("en", {}, config, manifest([])))).toBe(false)
    for (const locale of ["en", "zh-CN"] as const) {
      // An assistant chosen earlier must not stay on the screen either.
      for (const prefs of [{}, { path: "agent" }] as Preferences[]) {
        for (const html of [renderSetup(locale, prefs, { ...config, client: "cursor", protocol: "openai-chat" }, linux), renderSetup(locale, prefs, config, linux)]) {
          expect(offered(html)).toBe(false)
          expect(html).not.toContain("/connect/agent.md")
          expect(html).toMatch(/YOUR_TOLLARCH_API_KEY/)
        }
      }
    }
  })

  it("waits for a stale download list before offering to issue a manual key", () => {
    const stale = { ...offeredBuild, data: { available: false, targets: [] }, refreshing: true }
    expect(renderSetup("en", {}, config, stale)).not.toContain('data-testid="tools-one-click-setup"')
    expect(renderSetup("en", { path: "manual" }, config, stale)).toContain('data-testid="tools-one-click-setup"')
  })

  it("preserves Manual setup mode", () => {
    const html = renderSetup("en", { path: "manual" })
    expect(html).toContain("Create key &amp; copy ready config")
    expect(html).toContain("ANTHROPIC_BASE_URL")
  })

  it("fills in a key that another page handed over, for whichever client is shown", () => {
    const brought = { ...issued, keyFor: () => ({ text: "handed-over" }), unsaved: true }
    const claude = renderSetup("en", { path: "manual" }, config, undefined, brought)
    expect(claude).toContain("&quot;ANTHROPIC_AUTH_TOKEN&quot;: &quot;handed-over&quot;")
    expect(claude).toContain("The key is shown only this once and is gone when you leave or reload this page.")
    const codex = renderSetup("zh-CN", { path: "manual" }, { ...config, client: "codex", protocol: "openai-responses" }, undefined, brought)
    expect(codex).toContain("handed-over")
    expect(codex).toContain("密钥只显示这一次，离开或刷新本页后就看不到了。")
    for (const html of [claude, codex]) {
      expect(html).not.toContain("YOUR_TOLLARCH_API_KEY")
      expect(html).not.toContain('data-testid="tools-one-click-setup"')
    }
    // The other ways never show it, and say where it is.
    const assistant = renderSetup("en", { path: "agent" }, config, undefined, brought)
    expect(assistant).not.toContain("handed-over")
    expect(assistant).toContain("Your new key is still under Manual setup.")
  })
})
