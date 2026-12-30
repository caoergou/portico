import { spawnSync } from "node:child_process"
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { describe, expect, it } from "vitest"

import { read, repoRoot } from "@/test/source"
import { names } from "../reference/clients"
import { operatingSystems } from "../reference/os-icons"
import { buildsFor, setupCommand, toolClients, type Build } from "../tools/presets"
import { en, zhCN } from "@/i18n/cli"
import { everydayCommands, installCommand, placeCommand, removeCommand, sampleOutput, simpleSetupCommand, updateCommand } from "./commands"
import samples from "./samples.json"

const go = (name: string) => read(join(repoRoot, "cmd/tollarch", name))
const main = go("main.go")
const help = main.slice(main.indexOf("Commands:\n"), main.indexOf("version          Print"))
const documented = [...help.matchAll(/^ {2}([a-z]+)/gm)].map((m) => m[1]).concat("version")

// The flags each command defines, read from its flag set.
function flagsOf(command: string): string[] {
  const source = ["main.go", "login_cmd.go", "update_cmd.go", "portal_cmds.go"].map(go).join("\n")
  const start = source.indexOf(`flag.NewFlagSet("tollarch ${command}"`)
  expect(start, command).toBeGreaterThan(0)
  return [...source.slice(start, source.indexOf("fs.Parse(", start)).matchAll(/fs\.(?:String|Bool)\("([\w-]+)"/g)].map((m) => m[1])
}

const builds: Build[] = ["darwin/arm64", "darwin/amd64", "linux/amd64", "windows/amd64"].map((target) => {
  const [os, arch] = target.split("/")
  return { os, arch, filename: `tollarch-${os}-${arch}${os === "windows" ? ".exe" : ""}`, url: "/connect/bin/" + target }
})

describe("commands on the Command line page", () => {
  it("exist in tollarch help with the flags they use", () => {
    expect(documented).toEqual(["login", "setup", "reset", "status", "usage", "models", "update", "version"])
    const lines: string[] = []
    for (const base of ["https://ai.example.com", "http://ai.example.com"]) {
      lines.push(updateCommand(base), ...everydayCommands(base).map(([, command]) => command))
      for (const client of toolClients) {
        lines.push(simpleSetupCommand(base, client))
        lines.push(setupCommand({ client, base, model: "team/model", protocol: "anthropic", platform: "unix",
          claudeTiers: { opus: "a", sonnet: "b", haiku: "c", subagent: "d" } })!.replaceAll(" \\\n", ""))
      }
      for (const os of operatingSystems) {
        lines.push(removeCommand(os), ...buildsFor(builds, os).map((build) => placeCommand(base, build)))
      }
    }
    const commands = lines.flatMap((line) => line.split("\n")).filter((line) => line.startsWith("tollarch ")).map((line) => line.split(/;| && /)[0])
    // Every command of the tool is on the page, except the one that prints its version.
    expect([...new Set(commands.map((command) => command.split(/\s+/)[1]))].sort()).toEqual(documented.filter((name) => name !== "version").sort())
    for (const command of commands) {
      const [, name, ...rest] = command.split(/\s+/)
      expect(documented, command).toContain(name)
      const flags = rest.filter((word) => word.startsWith("--")).map((word) => word.slice(2))
      if (flags.length) expect(flagsOf(name), command).toEqual(expect.arrayContaining(flags))
    }
  })

  it("show an example for each command, with the address of this gateway", () => {
    // cmd/tollarch/samples_test.go compares the examples with the real output.
    const commands = everydayCommands("http://gateway.test").map(([, command]) => command)
    expect(commands.map((command) => command.replace(" --allow-http", ""))).toEqual(Object.keys(samples))
    for (const command of commands) expect(sampleOutput("http://gateway.test", command)).not.toMatch(/ai\.example\.com|undefined/)
    expect(sampleOutput("http://gateway.test", "tollarch login --allow-http")).toContain("http://gateway.test/cli/login?code=K7QF-29XM\n")
    expect(sampleOutput("https://gateway.test", "tollarch status")).toContain("Spending limits:\n  Stops first: Monthly limit")
  })

  it("install and sign in with one line, and ask for HTTP explicitly", () => {
    const base = "https://ai.department.example-company.com"
    expect(base.length).toBeGreaterThanOrEqual(40)
    expect(operatingSystems.map((os) => installCommand(base, os))).toEqual([
      `curl -fsS ${base}/install.sh | sh`, `curl -fsS ${base}/install.sh | sh`, `irm ${base}/install.ps1 | iex`])
    expect(installCommand("http://local.test", "macos")).toBe("curl -fsS http://local.test/install.sh | sh -s -- --allow-http")
    expect(installCommand("http://local.test", "windows")).toBe("& ([scriptblock]::Create((irm http://local.test/install.ps1))) -AllowHttp")
    // zsh reads brackets as a file pattern.
    expect(installCommand("https://[fd00::1]:8443", "macos")).toBe("curl -fsS 'https://[fd00::1]:8443/install.sh' | sh")
    expect(installCommand("https://[fd00::1]:8443", "windows")).toBe("irm 'https://[fd00::1]:8443/install.ps1' | iex")
    for (const hostile of ["https://x.test/'$(id)", "https://x.test/;id", "https://x.test/a b", "https://x.test/`id`", "https://x.test/|id", "https://x.test/&id"]) {
      for (const os of operatingSystems) expect(installCommand(hostile, os), hostile).toBeNull()
    }
    // The options exist in the scripts that the gateway serves.
    const script = (name: string) => read(join(repoRoot, "internal/gateway/connect", name))
    expect(script("connect.sh")).toContain("--allow-http) allow_http=yes")
    expect(script("connect.ps1")).toContain("[switch]$AllowHttp")
    for (const command of [updateCommand, (base: string) => simpleSetupCommand(base, "codex"), (base: string) => everydayCommands(base)[4][1]]) {
      expect(command("http://local.test")).toMatch(/ --allow-http$/)
      expect(command("https://local.test")).not.toContain("--allow-http")
    }
    expect(removeCommand("windows")).toContain("Remove-Item")
    expect(placeCommand("https://x.test", builds[0])).toContain("xattr -c")
  })

  it("name every client that tollarch sets up", () => {
    for (const messages of [en, zhCN]) {
      for (const client of toolClients) expect(messages["cli.fact.clients"]).toContain(names[client].replace(" (dsh)", ""))
    }
  })

  it("name the line that the installer adds to a profile", () => {
    const marker = "# Added by the tollarch installer"
    expect(read(join(repoRoot, "internal/gateway/connect/connect.sh"))).toContain(`'${marker}' "$tollarch_path_line"`)
    for (const messages of [en, zhCN]) expect(messages["cli.removePath"]).toContain(marker)
  })

  it("puts a downloaded file on PATH, signs in and removes it again", () => {
    const home = mkdtempSync(join(tmpdir(), "cli-commands-"))
    try {
      mkdirSync(join(home, "Downloads"))
      const build = builds[2]
      const file = join(home, "Downloads", build.filename)
      writeFileSync(file, '#!/bin/sh\nprintf "%s|" "$@"\necho\n')
      chmodSync(file, 0o644)
      const script = placeCommand("https://fixture.test", build) + "\n" + removeCommand("linux")
      const result = spawnSync("bash", ["-ec", script], { env: { HOME: home, PATH: process.env.PATH }, encoding: "utf8" })
      expect(result.status, result.stderr).toBe(0)
      expect(result.stdout).toBe("login|--base|https://fixture.test|\nreset|--all|\n")
      expect(existsSync(join(home, ".local/bin/tollarch"))).toBe(false)
    } finally { rmSync(home, { recursive: true }) }
  })
})
