import { gateway, psQuote, quote } from "../reference/examples"
import type { SetupClient } from "../reference/clients"
import type { OS } from "../reference/os-icons"
import type { Build } from "../tools/presets"
import samples from "./samples.json"

// Every tollarch command on the page is built here. commands.test.ts compares
// them with the command list and the flags in cmd/tollarch.

const isHttp = (base: string) => base.startsWith("http://")
const httpFlag = (base: string) => isHttp(base) ? " --allow-http" : ""

// Installs tollarch and signs in. gateway() allows no character that a shell
// would read except the brackets of an IPv6 address, which zsh takes as a pattern.
export function installCommand(base: string, os: OS): string | null {
  if (gateway(base) !== base) return null
  const quoted = (url: string) => url.includes("[") ? quote(url) : url
  if (os === "windows") {
    const script = quoted(base + "/install.ps1")
    return isHttp(base) ? `& ([scriptblock]::Create((irm ${script}))) -AllowHttp` : `irm ${script} | iex`
  }
  return `curl -fsS ${quoted(base + "/install.sh")} | sh${isHttp(base) ? " -s -- --allow-http" : ""}`
}

// Puts a downloaded file on PATH and signs in, as the installer does.
export function placeCommand(base: string, { os, filename }: Build): string {
  if (os === "windows") {
    return [
      "$bin = Join-Path $env:LOCALAPPDATA 'Tollarch\\bin'",
      "New-Item -ItemType Directory -Path $bin -Force | Out-Null",
      `Unblock-File "$HOME\\Downloads\\${filename}"`,
      `Copy-Item "$HOME\\Downloads\\${filename}" "$bin\\tollarch.exe" -Force`,
      "$path = [Environment]::GetEnvironmentVariable('Path', 'User')",
      "if (\"$path\" -split ';' -notcontains $bin) { [Environment]::SetEnvironmentVariable('Path', \"$path;$bin\".TrimStart(';'), 'User') }",
      "$env:Path = \"$bin;$env:Path\"",
      `tollarch login --base ${psQuote(base)}${httpFlag(base)}`,
    ].join("\n")
  }
  return [
    "mkdir -p ~/.local/bin",
    ...(os === "darwin" ? [`xattr -c ~/Downloads/${filename}`] : []),
    `install -m 0755 ~/Downloads/${filename} ~/.local/bin/tollarch`,
    'export PATH="$HOME/.local/bin:$PATH"',
    `tollarch login --base ${quote(base)}${httpFlag(base)}`,
  ].join("\n")
}

export const simpleSetupCommand = (base: string, client: SetupClient) => `tollarch setup ${client}${httpFlag(base)}`
export const updateCommand = (base: string) => "tollarch update" + httpFlag(base)

export function everydayCommands(base: string) {
  return [
    ["status", "tollarch status"],
    ["usage", "tollarch usage"],
    ["models", "tollarch models"],
    ["reset", "tollarch reset claude"],
    ["login", "tollarch login" + httpFlag(base)],
  ] as const
}
export type Everyday = ReturnType<typeof everydayCommands>[number][0]

// What a command prints, for made-up data and the member's own gateway.
// cmd/tollarch/samples_test.go compares samples.json with the real output.
export function sampleOutput(base: string, command: string): string {
  const name = command.replace(" --allow-http", "") as keyof typeof samples
  return samples[name].replaceAll("https://ai.example.com", base)
}

export function removeCommand(os: OS): string {
  return os === "windows"
    ? "tollarch reset --all; if ($?) { Remove-Item \"$env:LOCALAPPDATA\\Tollarch\\bin\\tollarch.exe\" }"
    : "tollarch reset --all && rm ~/.local/bin/tollarch"
}
