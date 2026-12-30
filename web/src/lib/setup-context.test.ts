import { afterEach, describe, expect, it, vi } from "vitest"
import {
  clearSetupContext,
  cliLoginSetupPath,
  keyHandoffToolsPath,
  mergeSetupOS,
  readSetupContext,
  saveSetupContext,
  SETUP_CONTEXT_KEY,
  setupClientFromLastClient,
  validatedSetupParams,
} from "./setup-context"

function stubStorage() {
  const store = new Map<string, string>()
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => { store.set(k, v) },
    removeItem: (k: string) => { store.delete(k) },
  })
  return store
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("setup context helpers", () => {
  it("maps known last_client values to SetupClient IDs and builds secret-safe handoff URLs", () => {
    expect(setupClientFromLastClient("claude-code")).toBe("claude")
    expect(setupClientFromLastClient("gemini")).toBe("gemini-cli")
    expect(setupClientFromLastClient("pi-coding-agent")).toBe("pi")
    expect(setupClientFromLastClient("deepseek-harness")).toBe("dsh")
    expect(setupClientFromLastClient("curl")).toBeUndefined()
    expect(setupClientFromLastClient(undefined)).toBeUndefined()

    expect(keyHandoffToolsPath()).toBe("/connect/tools?path=manual&handoff=copied")
    expect(keyHandoffToolsPath("claude-code")).toBe("/connect/tools?path=manual&handoff=copied&client=claude")
    expect(keyHandoffToolsPath("curl")).toBe("/connect/tools?path=manual&handoff=copied")
  })

  it("validates client, model, os, and Claude tiers", () => {
    const claude = validatedSetupParams(new URLSearchParams("client=claude&model=tollarch/coding&os=macos&opus=claude-opus-4-5&bad=1"))
    expect(claude.toString()).toBe("client=claude&model=tollarch%2Fcoding&os=macos&opus=claude-opus-4-5")

    const codex = validatedSetupParams(new URLSearchParams("client=codex&model=gpt-5&os=linux&opus=claude-opus-4-5"))
    expect(codex.toString()).toBe("client=codex&model=gpt-5&os=linux")

    const invalid = validatedSetupParams(new URLSearchParams("client=evil&model=$(whoami)&os=plan9"))
    expect(invalid.toString()).toBe("")
  })

  it("persists user-scoped validated options, merges OS without overwriting client/model, and degrades safely", () => {
    const store = stubStorage()
    saveSetupContext(new URLSearchParams("client=codex&model=gpt-5&os=windows&token=tla_secret&code=K7QF-29XM"), "alice")
    expect(JSON.parse(store.get(SETUP_CONTEXT_KEY)!)).toEqual({
      user: "alice",
      params: "client=codex&model=gpt-5&os=windows",
    })
    expect(cliLoginSetupPath("alice")).toBe("/connect/tools?client=codex&model=gpt-5&os=windows")

    // mergeSetupOS keeps client and model intact.
    mergeSetupOS("linux", "alice")
    expect(cliLoginSetupPath("alice")).toBe("/connect/tools?client=codex&model=gpt-5&os=linux")

    // Mismatched user clears saved context and returns bare /connect/tools.
    expect(cliLoginSetupPath("bob")).toBe("/connect/tools")
    expect(store.has(SETUP_CONTEXT_KEY)).toBe(false)

    // Corrupt JSON clears storage and falls back.
    store.set(SETUP_CONTEXT_KEY, "{not-json")
    expect(readSetupContext("alice").toString()).toBe("")
    expect(store.has(SETUP_CONTEXT_KEY)).toBe(false)

    // Missing user never returns saved data.
    saveSetupContext(new URLSearchParams("client=claude&os=macos"), "alice")
    expect(cliLoginSetupPath()).toBe("/connect/tools")

    clearSetupContext()
    expect(store.has(SETUP_CONTEXT_KEY)).toBe(false)

    // Unavailable localStorage never throws and falls back cleanly.
    vi.stubGlobal("localStorage", {
      getItem: () => { throw new Error("blocked") },
      setItem: () => { throw new Error("blocked") },
      removeItem: () => { throw new Error("blocked") },
    })
    expect(() => saveSetupContext(new URLSearchParams("client=claude&os=linux"), "alice")).not.toThrow()
    expect(cliLoginSetupPath("alice")).toBe("/connect/tools")
  })
})
