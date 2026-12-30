import { readPref, writePref } from "./prefs"

export const SETUP_CONTEXT_KEY = "tollarch-setup-context"
export const SETUP_CLIENTS = ["claude", "codex", "gemini-cli", "opencode", "pi", "dsh", "cursor"] as const
export type SetupClientId = (typeof SETUP_CLIENTS)[number]

export const SETUP_OS = ["macos", "linux", "windows"] as const
export type SetupOsId = (typeof SETUP_OS)[number]

export const SETUP_CLAUDE_TIERS = ["opus", "sonnet", "haiku", "subagent"] as const
export const SETUP_MODEL_PATTERN = /^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,254}$/

const LAST_CLIENT_ALIASES: Record<SetupClientId, readonly string[]> = {
  claude: ["claude-code", "claude"],
  codex: ["codex"],
  "gemini-cli": ["gemini", "gemini-cli"],
  opencode: ["opencode"],
  pi: ["pi", "pi-coding-agent"],
  dsh: ["dsh", "deepseek-harness"],
  cursor: ["cursor"],
}

export function setupClientFromLastClient(value?: string): SetupClientId | undefined {
  const normalized = value?.trim().toLowerCase()
  if (!normalized) return undefined
  return SETUP_CLIENTS.find((id) => LAST_CLIENT_ALIASES[id].includes(normalized))
}

export function validatedSetupParams(query: URLSearchParams): URLSearchParams {
  const out = new URLSearchParams()
  const client = SETUP_CLIENTS.find((id) => id === query.get("client"))
  if (client) out.set("client", client)
  const model = query.get("model")
  if (model && SETUP_MODEL_PATTERN.test(model)) out.set("model", model)
  const os = SETUP_OS.find((id) => id === query.get("os"))
  if (os) out.set("os", os)
  if (client === "claude") {
    for (const tier of SETUP_CLAUDE_TIERS) {
      const value = query.get(tier)
      if (value && SETUP_MODEL_PATTERN.test(value)) out.set(tier, value)
    }
  }
  return out
}

type StoredSetupContext = {
  user?: string
  params?: string
}

function writeStored(user: string | undefined, params: URLSearchParams): void {
  const valid = validatedSetupParams(params)
  if (!valid.size) return
  if (user) {
    writePref(SETUP_CONTEXT_KEY, JSON.stringify({ user, params: valid.toString() }))
  } else {
    writePref(SETUP_CONTEXT_KEY, "")
  }
}

export function saveSetupContext(query: URLSearchParams, user?: string): void {
  if (!user) return
  writeStored(user, query)
}

export function mergeSetupOS(os: SetupOsId, user?: string): void {
  if (!user) return
  const current = readSetupContext(user)
  current.set("os", os)
  writeStored(user, current)
}

export function readSetupContext(user?: string): URLSearchParams {
  const raw = readPref(SETUP_CONTEXT_KEY)
  if (!raw) return new URLSearchParams()
  try {
    const parsed = JSON.parse(raw) as StoredSetupContext
    if (!parsed || typeof parsed !== "object" || typeof parsed.params !== "string") {
      clearSetupContext()
      return new URLSearchParams()
    }
    if (typeof parsed.user !== "string" || !parsed.user || (user && parsed.user !== user)) {
      clearSetupContext()
      return new URLSearchParams()
    }
    return validatedSetupParams(new URLSearchParams(parsed.params))
  } catch {
    clearSetupContext()
    return new URLSearchParams()
  }
}

export function clearSetupContext(): void {
  writePref(SETUP_CONTEXT_KEY, "")
}

// From the page that allowed a sign-in, so Client setup starts its check at once.
export function cliLoginSetupPath(user?: string): string {
  const params = user ? readSetupContext(user) : new URLSearchParams()
  params.set("check", "1")
  return "/connect/tools?" + params.toString()
}

export function keyHandoffToolsPath(lastClient?: string): string {
  const params = new URLSearchParams({ path: "manual" })
  const mapped = setupClientFromLastClient(lastClient)
  if (mapped) params.set("client", mapped)
  return "/connect/tools?" + params.toString()
}
