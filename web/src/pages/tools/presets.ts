import type { Build } from "@/lib/cli-manifest"
import { clients, compatible, required, type SetupClient } from "../reference/clients"
import { operatingSystems, osToPlatform, type OS } from "../reference/os-icons"
import { publicNames, validSlotMarker } from "../usage/data"
import { gateway, psQuote, quote, type Model, type Protocol } from "../reference/examples"

export type Platform = "unix" | "windows"
export type Path = "tool" | "agent" | "manual"
export type ClaudeTiers = { opus: string; sonnet: string; haiku: string; subagent: string }
export type Preferences = {
  model?: string
  platform?: Platform
  os?: OS
  path?: Path
  claudeTiers?: Partial<ClaudeTiers>
}
export type Config = {
  client: SetupClient
  model: string
  platform: Platform
  os?: OS
  protocol: Protocol
  base: string
  availableModels?: string[]
  claudeTiers?: ClaudeTiers
}
export type Usage = {
  time?: string
  request_id?: string
  key_id?: string
  key?: string // its name
  client?: string
  capability: string
  requested_model?: string
  is_slot?: boolean
  status: string
}

const aliases: Record<SetupClient, string[]> = {
  claude: ["claude-code", "claude"],
  codex: ["codex"],
  "gemini-cli": ["gemini", "gemini-cli"],
  opencode: ["opencode"],
  pi: ["pi", "pi-coding-agent"],
  dsh: ["dsh", "deepseek-harness"],
  cursor: ["cursor"],
}

const LIGHTWEIGHT_TOKENS = new Set(["haiku", "mini", "flash", "fast", "nano", "lite", "small", "micro", "instant"])
const REASONING_TOKENS = new Set(["opus", "o1", "o3", "o4", "r1", "reasoner", "reasoning", "thinking", "pro", "ultra", "max"])

const modelTokens = (id: string) => id.toLowerCase().split(/[^a-z0-9]+/).filter(Boolean)
const isRecommendedCodingModel = (id: string) => /^tollarch\/(?:coding|code|default)$/i.test(id)
const isFixed = (m: Model) => m.fixed || /^tollarch\//i.test(m.id)
const isLightweightModel = (id: string) => modelTokens(id).some((t) => LIGHTWEIGHT_TOKENS.has(t))
const isReasoningModel = (id: string) => !isLightweightModel(id) && modelTokens(id).some((t) => REASONING_TOKENS.has(t))

// `tollarch setup` has the same rule for the model and the tiers in internal/clientcfg/choose.go.
function pickDefaultModel(client: SetupClient, choices: Model[]): Model | undefined {
  if (!choices.length) return undefined
  const codingFixed = choices.find((m) => isRecommendedCodingModel(m.id))
  if (codingFixed) return codingFixed
  const fixed = choices.find((m) => isFixed(m) && !isLightweightModel(m.id))
  if (fixed) return fixed
  const native = client === "claude" ? choices.filter((m) => m.claude) : []
  const pool = native.length ? native : choices
  if (client === "claude") {
    const sonnet = pool.find((m) => !isLightweightModel(m.id) && modelTokens(m.id).includes("sonnet"))
    if (sonnet) return sonnet
  }
  return pool.find((m) => !isLightweightModel(m.id)) ?? pool[0]
}

export function resolveClaudeTiers(choices: Model[], fallbackModel: string, overrides?: Partial<ClaudeTiers>): ClaudeTiers {
  const native = choices.filter((m) => m.claude)
  const pool = native.length ? native : choices
  const valid = new Set(choices.map((m) => m.id))
  const keepValid = (candidate?: string) => (candidate && valid.has(candidate) ? candidate : undefined)
  const byToken = (token: string) => pool.find((m) => modelTokens(m.id).includes(token))?.id

  const sonnet = keepValid(overrides?.sonnet)
    ?? byToken("sonnet")
    ?? pool.find((m) => isRecommendedCodingModel(m.id))?.id
    ?? pool.find((m) => !isLightweightModel(m.id) && !isReasoningModel(m.id))?.id
    ?? (!isLightweightModel(fallbackModel) && valid.has(fallbackModel) ? fallbackModel : undefined)
    ?? pool.find((m) => !isLightweightModel(m.id))?.id
    ?? fallbackModel

  const opus = keepValid(overrides?.opus)
    ?? byToken("opus")
    ?? pool.find((m) => isReasoningModel(m.id) && !isFixed(m))?.id
    ?? pool.find((m) => !isLightweightModel(m.id) && !isFixed(m) && modelTokens(m.id).includes("sonnet"))?.id
    ?? pool.find((m) => !isLightweightModel(m.id) && !isFixed(m))?.id
    ?? sonnet

  const haiku = keepValid(overrides?.haiku)
    ?? byToken("haiku")
    ?? pool.find((m) => isLightweightModel(m.id) && !isFixed(m))?.id
    ?? pool.find((m) => isLightweightModel(m.id))?.id
    ?? sonnet

  const subagent = keepValid(overrides?.subagent) ?? haiku
  return { opus, sonnet, haiku, subagent }
}

// Only these setup clients have distinct identities in access.IdentifyClient.
// A generic SDK or an unknown source cannot prove which client sent a call.
export function canVerifyClient(client: SetupClient) {
  return client === "claude" || client === "codex" || client === "cursor"
}

export function success(row: Usage, client: SetupClient) {
  return row.status === "ok" && row.capability.startsWith("model:") && aliases[client].includes(row.client ?? "")
}

export const VERIFY_TIMEOUT_MS = 10 * 60 * 1000
export const RECENT_VERIFY_WINDOW_MS = 5 * 60 * 1000

// The gateway names the key of a signed-in computer after it.
export const computerKeyName = (computer: string) => computer + "-tollarch"

// The terminal chooses the client. Check the new computer key ID and name instead.
export function verificationEvidence(
  recent: Usage[], client: SetupClient | undefined, model: string | undefined, models: Model[],
  ignored: ReadonlySet<string>, now: number, keyId?: string, keyName?: string,
) {
  // Only the newly approved computer key identifies a single sign-in.
  const windowMs = !client && keyId && keyName ? VERIFY_TIMEOUT_MS : RECENT_VERIFY_WINDOW_MS
  let activity: Usage | undefined
  for (const row of recent) {
    if ((keyId && row.key_id !== keyId) || (keyName && row.key !== keyName)) continue
    if (!row.request_id || ignored.has(row.request_id) || !row.time) continue
    const ts = Date.parse(row.time)
    if (!Number.isFinite(ts) || ts < now - windowMs || ts > now + 60_000) continue
    if (row.status !== "ok" || !row.capability.startsWith("model:")) continue
    // A backup's capability is not the requested fixed name. Only legacy
    // direct calls without a requested name can use the public capability.
    const requested = row.requested_model ?? (row.is_slot ? undefined : verifiedModel(row, models))
    if (client ? success(row, client) && requested === model : keyId && keyName) {
      return { match: { time: row.time, request_id: row.request_id } }
    }
    activity ??= row
  }
  return { activity }
}

// Verification sees raw ledger entries. Only display names from the public directory.
export function verifiedModel(row: Usage, models: Model[]) {
  const name = publicNames({ models })(row.capability, row.requested_model, row.is_slot === true)
  return models.some(model => model.id === name) ? name : ""
}

export function validUsage(data: { recent: Usage[] }) {
  return Array.isArray(data?.recent) && data.recent.every((r) => typeof r?.status === "string" && validSlotMarker(r) &&
    typeof r.capability === "string" && (r.client == null || typeof r.client === "string") && (r.time === undefined || typeof r.time === "string") &&
    (r.key_id === undefined || typeof r.key_id === "string") && (r.key === undefined || typeof r.key === "string") &&
    (r.requested_model === undefined || typeof r.requested_model === "string"))
}

export function chooseClient(models: Model[], query: URLSearchParams, _recent?: Usage[]): SetupClient {
  void _recent
  const explicit = clients.find((c) => c === query.get("client"))
  if (explicit) return explicit
  const requested = models.find((m) => m.id === query.get("model"))
  const enabled = clients.filter((c) => requested ? compatible(c, requested) : models.some((m) => compatible(c, m)))
  return enabled[0] ?? clients[0]
}

export function settings(client: SetupClient, models: Model[], prefs: Preferences, platform: Platform, base: string) {
  const choices = models.filter((m) => compatible(client, m))
  const selected = prefs.model ? choices.find((m) => m.id === prefs.model) : pickDefaultModel(client, choices)
  if (!selected) return null
  const os = prefs.os ? osToPlatform(prefs.os) : (prefs.platform ?? platform)
  const availableModels = [selected.id, ...choices.map((m) => m.id).filter((id) => id !== selected.id)]
  const claudeTiers = client === "claude" ? resolveClaudeTiers(choices, selected.id, prefs.claudeTiers) : undefined
  const config: Config = {
    client,
    model: selected.id,
    protocol: required[client],
    base,
    platform: os,
    ...(prefs.os ? { os: prefs.os } : {}),
    availableModels,
    ...(claudeTiers ? { claudeTiers } : {}),
  }
  return { choices, selected, config }
}

// The settings below are the ones that `tollarch setup` writes. client-settings.test.ts
// compares both with the settings the real clients were tried with.
// Codex gets a file of its own, because lines added at the end of config.toml would land in its last table.
const configFiles: Partial<Record<SetupClient, string>> = {
  claude: ".claude/settings.json",
  codex: ".codex/tollarch.config.toml",
  opencode: ".config/opencode/opencode.json",
  pi: ".pi/agent/models.json",
  "gemini-cli": ".gemini/settings.json",
  dsh: ".dsh/cordis.patch.yml",
}

// These clients read the key from a second file, so it is there in every terminal.
const keyFiles: Partial<Record<SetupClient, string>> = {
  codex: ".codex/tollarch.env",
  "gemini-cli": ".gemini/.env",
  dsh: ".dsh/.env",
}

const inHome = (file: string | undefined, platform: Platform) =>
  !file ? "" : platform === "windows" ? "%USERPROFILE%\\" + file.replaceAll("/", "\\") : "~/" + file

export const configPath = ({ client, platform }: Config) => inHome(configFiles[client], platform)
export const keyPath = ({ client, platform }: Config) => inHome(keyFiles[client], platform)

// Saves the key where the client reads it. Other lines of a .env file stay, and
// nobody else can read the file by the time the key goes into it.
export function keyCommand({ client, base, platform }: Config, apiKey = "YOUR_TOLLARCH_API_KEY") {
  const file = keyFiles[client]
  if (!file) return ""
  const values = client === "gemini-cli" ? { GEMINI_API_KEY: apiKey, GOOGLE_GEMINI_BASE_URL: base } : { TOLLARCH_API_KEY: apiKey }
  const folder = file.split("/")[0]
  if (platform === "windows") {
    const path = `"$HOME\\${file.replaceAll("/", "\\")}"`
    const write = client === "codex" ? `Set-Content ${path} ${psQuote(apiKey)}`
      : `Add-Content ${path} ${["", ...Object.entries(values).map(([name, value]) => `${name}=${value}`)].map(psQuote).join(", ")}`
    return `New-Item -ItemType Directory -Force "$HOME\\${folder}" | Out-Null\n${write}`
  }
  const lines = Object.keys(values).map((name) => `${name}=%s\\n`).join("")
  const [format, into] = client === "codex" ? ["export " + lines, ">"] : ["\\n" + lines, ">>"]
  return `(umask 077; mkdir -p ~/${folder} && touch ~/${file} && chmod 600 ~/${file} &&
  printf '${format}' ${Object.values(values).map(quote).join(" ")} ${into} ~/${file})`
}

export function manual({ client, model, base, platform, availableModels, claudeTiers }: Config, apiKey?: string) {
  const list = availableModels?.length ? availableModels : [model]
  const extra = list.filter((id) => id !== model)
  switch (client) {
    case "claude": {
      const tiers = claudeTiers ?? { opus: model, sonnet: model, haiku: model, subagent: model }
      return JSON.stringify({
        env: {
          ANTHROPIC_BASE_URL: base,
          ANTHROPIC_AUTH_TOKEN: apiKey ?? "YOUR_TOLLARCH_API_KEY",
          ANTHROPIC_MODEL: model,
          ANTHROPIC_DEFAULT_OPUS_MODEL: tiers.opus,
          ANTHROPIC_DEFAULT_SONNET_MODEL: tiers.sonnet,
          ANTHROPIC_DEFAULT_HAIKU_MODEL: tiers.haiku,
          CLAUDE_CODE_SUBAGENT_MODEL: tiers.subagent,
        },
      }, null, 2)
    }
    case "codex": {
      const [command, args] = platform === "windows"
        ? ["powershell", ["-NoProfile", "-NonInteractive", "-Command", "Get-Content -Raw (Join-Path $HOME .codex/tollarch.env)"]]
        : ["sh", ["-c", `. "$HOME/.codex/tollarch.env" && printf %s "$TOLLARCH_API_KEY"`]]
      const comment = extra.length
        ? `\n# Authorized models: ${extra.join(", ")}\n# Switch model at launch: codex --profile tollarch -m <model-id>\n`
        : ""
      return `model = ${JSON.stringify(model)}
model_provider = "tollarch"
web_search = "disabled"

[model_providers.tollarch]
name = "Tollarch"
base_url = ${JSON.stringify(base + "/v1")}
wire_api = "responses"

[model_providers.tollarch.auth]
command = ${JSON.stringify(command)}
args = [${args.map((arg) => JSON.stringify(arg)).join(", ")}]
${platform === "windows" ? "timeout_ms = 15000\n" : ""}${comment}`
    }
    case "opencode": return JSON.stringify({
      $schema: "https://opencode.ai/config.json",
      model: `tollarch/${model}`,
      provider: {
        tollarch: {
          npm: "@ai-sdk/openai-compatible",
          name: "Tollarch",
          options: { baseURL: base + "/v1", apiKey: apiKey ?? "YOUR_TOLLARCH_API_KEY" },
          models: Object.fromEntries(list.map((id) => [id, { name: id }])),
        },
      },
    }, null, 2)
    case "pi": return JSON.stringify({
      providers: {
        tollarch: {
          baseUrl: base + "/v1",
          api: "openai-responses",
          apiKey: apiKey ?? "YOUR_TOLLARCH_API_KEY",
          models: list.map((id) => ({ id, name: id })),
        },
      },
    }, null, 2)
    case "dsh": return `- insert:
    - id: llm-pi-ai-tollarch
      name: "@deepseek-ai/dsh-llm-pi-ai/provider"
      config:
        provider: tollarch
        displayName: Tollarch
        apiKeyEnv: TOLLARCH_API_KEY
        api: openai-completions
        baseURL: ${JSON.stringify(base + "/v1")}
        models:
${list.map((id) => `          - id: ${JSON.stringify(id)}\n`).join("")}- id: agent-default-model
  config:
    provider: tollarch
    model: ${JSON.stringify(model)}
`
    case "cursor": return `Override OpenAI Base URL: ${base}/v1\nOpenAI API Key: ${apiKey ?? "YOUR_TOLLARCH_API_KEY"}\nModel: ${model}` +
      (extra.length ? `\nOther authorized models: ${extra.join(", ")}` : "")
    // chat-base leaves out settings that only Gemini models accept.
    case "gemini-cli": return JSON.stringify({
      security: { auth: { selectedType: "gemini-api-key" } },
      model: { name: model },
      modelConfigs: { customAliases: { "chat-base": {
        extends: "base",
        modelConfig: { generateContentConfig: { temperature: 1, topP: 0.95 } },
      } } },
    }, null, 2)
  }
}

// tollarch configures these clients directly; Cursor is set up by hand.
export const toolClients: readonly SetupClient[] = ["claude", "codex", "opencode", "pi", "gemini-cli", "dsh"]

export { validBuilds, type Build } from "@/lib/cli-manifest"
const modelPattern = /^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,254}$/
const buildOS: Record<OS, string> = { macos: "darwin", linux: "linux", windows: "windows" }

// The builds for one system, the most common processor first.
export function buildsFor(builds: Build[], os: OS) {
  const usual = os === "macos" ? "arm64" : "amd64"
  return builds.filter((b) => b.os === buildOS[os]).sort((a, b) => Number(b.arch === usual) - Number(a.arch === usual))
}

// An assistant runs tollarch, so it cannot help where tollarch does not set up the client or has no build.
export const assistantCanHelp = (client: SetupClient, os: OS, targets?: Build[]) =>
  toolClients.includes(client) && (targets === undefined || buildsFor(targets, os).length > 0)

export function defaultSetupPath(client: SetupClient, os: OS, targets?: Build[]): Path {
  return assistantCanHelp(client, os, targets) ? "tool" : "manual"
}

const claudeTierNames = ["opus", "sonnet", "haiku", "subagent"] as const

// The choices on the page as options of `tollarch setup`. It names every tier, because another version of
// tollarch can recommend another model. Names that a shell could expand are left out.
export function setupOptions({ client, model, claudeTiers }: Config): [string, string][] {
  const tiers = client === "claude" ? claudeTierNames.map((tier) => [`--${tier}-model`, claudeTiers?.[tier] ?? ""]) : []
  return ([["--model", model], ...tiers] as [string, string][]).filter(([, name]) => modelPattern.test(name))
}

// The one command that sets up this client. It never contains a key: tollarch
// signs in through the browser when this computer has none.
export function setupCommand(config: Config): string | null {
  const { base, client, platform } = config
  if (gateway(base) !== base || !toolClients.includes(client)) return null
  const q = platform === "windows" ? psQuote : quote
  const flags = [`tollarch setup ${client} --base ${q(base)}`]
  for (const [option, name] of setupOptions(config)) {
    if (option === "--model") flags[0] += ` ${option} ${q(name)}`
    else flags.push(`${option} ${q(name)}`)
  }
  return flags.join(platform === "windows" ? " `\n  " : " \\\n  ") + (base.startsWith("http://") ? " --allow-http" : "")
}

// The choices on Client setup as a query, so the Command line page can lead back to them.
export function setupQuery(client: SetupClient, { model, os, claudeTiers }: Preferences): string {
  const query = new URLSearchParams({ client })
  if (model) query.set("model", model)
  if (os) query.set("os", os)
  for (const tier of claudeTierNames) {
    const chosen = client === "claude" ? claudeTiers?.[tier] : undefined
    if (chosen) query.set(tier, chosen)
  }
  return "?" + query
}

const setupPaths: readonly Path[] = ["tool", "agent", "manual"]

export function preferencesFrom(query: URLSearchParams): Preferences {
  const tiers = Object.fromEntries(claudeTierNames.flatMap((tier) => {
    const chosen = query.get(tier)
    return chosen ? [[tier, chosen]] : []
  }))
  const os = operatingSystems.find((id) => id === query.get("os"))
  const path = setupPaths.find((id) => id === query.get("path"))
  return {
    model: query.get("model") ?? "",
    ...(os ? { os } : {}),
    ...(path ? { path } : {}),
    ...(Object.keys(tiers).length ? { claudeTiers: tiers } : {}),
  }
}
