import { spawnSync } from "node:child_process"
import { chmodSync, mkdtempSync, readFileSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { describe, expect, it } from "vitest"
import { clients, type SetupClient } from "../reference/clients"
import { availableModels } from "../reference/examples"
import { configPath, keyCommand, keyPath, manual, settings, setupOptions, toolClients } from "./presets"

// The settings that each real client was tried with, and the text that `tollarch setup` writes.
const testdata = join(__dirname, "../../../../internal/clientcfg/testdata")
const recorded = JSON.parse(readFileSync(join(testdata, "client-settings.json"), "utf8"))
const written = (name: string) => readFileSync(join(testdata, "settings", name), "utf8")
const models = availableModels(recorded.models.map((m: object) => ({ ...m, availability: "ready" })))!
const choices = JSON.parse(readFileSync(join(testdata, "model-choice.json"), "utf8"))
const config = (client: SetupClient, platform: "unix" | "windows" = "unix") =>
  settings(client, models, { model: recorded.model }, platform, recorded.base)!.config

describe("manual settings", () => {
  it("covers every client that tollarch sets up", () => {
    expect(Object.keys(recorded.clients).sort()).toEqual([...toolClients].sort())
  })

  it.each([...toolClients])("shows the settings that %s was tried with", (client) => {
    const { files, page = {} } = recorded.clients[client]
    const paths = Object.keys(files)
    const shown = config(client)
    expect([configPath(shown), keyPath(shown)].filter(Boolean)).toEqual(paths.map((path) => page[path] ?? path))
    if (client === "codex") {
      expect(manual(shown).split("\n# ")[0]).toBe(written("codex.toml"))
      expect(manual(config(client, "windows")).split("\n# ")[0]).toBe(written("codex.windows.toml"))
    } else if (client === "dsh") {
      expect(manual(shown)).toBe(written("dsh.yml"))
    } else {
      expect(JSON.parse(manual(shown, recorded.key))).toEqual(files[paths[0]])
    }
    if (paths[1]) expect(manual(shown, recorded.key)).not.toContain(recorded.key)
  })

  it.each(toolClients.filter((client) => keyPath(config(client))))("saves the key where %s reads it", (client) => {
    const home = mkdtempSync(join(tmpdir(), "tollarch-key-"))
    try {
      const file = join(home, keyPath(config(client)).slice(2))
      // Nobody else can read the file at the moment when the key goes into it, also when the file is there already.
      const watched = `umask 022; printf() { ls -l "${file}" >> "$HOME/modes"; command printf "$@"; }\n`
      for (const key of ["tla_old", recorded.key]) {
        const run = spawnSync("sh", ["-c", watched + keyCommand(config(client), key)], { env: { HOME: home, PATH: process.env.PATH }, encoding: "utf8" })
        expect(run.status, run.stderr).toBe(0)
        chmodSync(file, 0o644)
      }
      expect(readFileSync(join(home, "modes"), "utf8").split("\n").filter(Boolean).map((line) => line.slice(0, 10))).toEqual(["-rw-------", "-rw-------"])
      const values = Object.fromEntries(readFileSync(file, "utf8").split("\n").filter(Boolean)
        .map((line) => line.replace(/^export /, "").split(/=(.*)/).slice(0, 2)))
      expect(values).toEqual(Object.values(recorded.clients[client].files)[1])
    } finally {
      rmSync(home, { recursive: true })
    }
    const windows = keyCommand(config(client, "windows"), recorded.key)
    expect(windows).toContain(keyPath(config(client, "windows")).replace("%USERPROFILE%", "$HOME"))
    expect(windows).toContain(recorded.key)
    expect(windows).not.toMatch(/mkdir|chmod|export/)
  })

  it("shows a placeholder until there is a key", () => {
    for (const client of clients) {
      const shown = config(client)
      expect(manual(shown) + keyCommand(shown), client).toContain("YOUR_TOLLARCH_API_KEY")
    }
  })
})

type Case = { name: string; client: SetupClient; model: string; chosen?: object; tiers?: string[]; models: object[] }
describe("the recommended model", () => {
  it.each(choices.cases as Case[])("$name", ({ client, model, chosen, tiers, models }) => {
    const all = availableModels(models.map((m) => ({ ...m, availability: "ready", client_protocols: ["anthropic", "gemini", "openai-chat", "openai-responses"] })))!
    const shown = settings(client, all, { claudeTiers: chosen }, "unix", recorded.base)!.config
    expect(shown.model).toBe(model)
    // Every version of tollarch writes what the command and the instructions name.
    expect(setupOptions(shown).map(([, name]) => name)).toEqual([model, ...(tiers ?? Object.values(shown.claudeTiers ?? {}))])
  })
})
