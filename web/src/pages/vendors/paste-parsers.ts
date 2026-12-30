import { protocolMismatch } from "../models/validation"
import type { Account, BillingMode, Form, Preset } from "./contract"

type PresetRegion = NonNullable<Preset["regions"]>[number]

// Pure offline smart-paste parser pipeline.
// SECURITY INVARIANT: Never performs network I/O, never executes shell expressions,
// and never guesses target origins from ambiguous key prefixes alone.

export type ImportFormat =
  | "claude_code_json"
  | "cline_roo_json"
  | "opencode_json"
  | "cloud_iam"
  | "codex_toml"
  | "dotenv"
  | "curl"
  | "key_list"

export type PasteResult = {
  kind?: "service_account" | "aws_iam"
  keys: string[]
  base?: string
  model?: string
  protocol?: string
}

export type ImportDraft = PasteResult & {
  format: ImportFormat
}

export type PasteHelpers = {
  endpoint: (value: string) => URL | undefined
  sanitizeBaseURL: (value: string) => { url: string; trimmed: boolean }
  validKey: (value: string) => boolean
  validModel: (value: string) => boolean
  credentialKind: (value: string) => string
  normalizeIAMObject: (json: unknown) => string | null
  normalizeAWSINI: (raw: string) => string | null
}

export type PasteFormatParser = {
  format: ImportFormat
  parse: (text: string, h: PasteHelpers) => ImportDraft | "reject" | null
}

const MAX_PASTE_CHARS = 65536

// Rejects any shell variable expansion ($VAR, ${VAR}, $(cmd)) or backtick subshell.
function hasShellExpansion(value: string): boolean {
  return value.includes("$") || value.includes("`")
}

function stripQuotes(raw: string): string {
  const s = raw.trim()
  if ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'"))) {
    return s.slice(1, -1).trim()
  }
  return s
}

function normalizeStructuredBase(rawBase: string, protocol: string | undefined, h: PasteHelpers): string | null {
  const trimmed = rawBase.trim()
  if (!trimmed || hasShellExpansion(trimmed)) return null
  const parsed = h.endpoint(trimmed)
  if (!parsed || parsed.protocol !== "https:") return null
  let clean = h.sanitizeBaseURL(trimmed).url.replace(/\/+$/, "")
  if (protocol === "anthropic" && /\/v1$/i.test(clean) && !/\/api\/v1$/i.test(clean)) {
    // Anthropic Messages protocol in Tollarch expects the origin/prefix before /v1/messages.
    clean = clean.replace(/\/v1$/i, "")
  }
  return h.endpoint(clean) ? clean : null
}

// Centralized fail-closed validator applied to every ImportDraft before returning.
export function validateImportDraft(draft: ImportDraft, h: PasteHelpers): ImportDraft | null {
  if (!draft.keys.length || draft.keys.length > 20) return null
  for (const key of draft.keys) {
    if (!key || !h.validKey(key)) return null
    if (draft.kind !== "service_account" && draft.kind !== "aws_iam" && (hasShellExpansion(key) || /\s/.test(key))) {
      return null
    }
  }
  if (draft.base !== undefined) {
    if (!draft.base || hasShellExpansion(draft.base) || !h.endpoint(draft.base)) return null
    if (draft.keys.some(k => k.length >= 6 && draft.base!.includes(k))) return null
  }
  if (draft.model !== undefined) {
    if (!draft.model || hasShellExpansion(draft.model) || !h.validModel(draft.model)) return null
    if (draft.keys.some(k => k.length >= 6 && draft.model!.includes(k))) return null
  }
  return draft
}

// 1. Claude Code settings.json (`{"env": {"ANTHROPIC_AUTH_TOKEN": "...", "ANTHROPIC_BASE_URL": "..."}}`)
const claudeCodeJsonParser: PasteFormatParser = {
  format: "claude_code_json",
  parse(text, h) {
    if (!text.startsWith("{")) return null
    let obj: Record<string, unknown>
    try {
      obj = JSON.parse(text) as Record<string, unknown>
    } catch {
      return "reject"
    }
    if (!obj || typeof obj !== "object") return "reject"
    if ("apiKeyHelper" in obj) return "reject" // Fail closed on shell helper scripts.
    const env = obj.env
    if (!env || typeof env !== "object" || Array.isArray(env)) return null
    const envMap = env as Record<string, unknown>
    const rawKey = String(envMap.ANTHROPIC_AUTH_TOKEN ?? envMap.ANTHROPIC_API_KEY ?? envMap.OPENAI_API_KEY ?? "").trim()
    if (!rawKey || hasShellExpansion(rawKey)) return "reject"
    const isAnthropic = Boolean(envMap.ANTHROPIC_AUTH_TOKEN || envMap.ANTHROPIC_API_KEY || envMap.ANTHROPIC_BASE_URL)
    const protocol = isAnthropic ? "anthropic" : "openai-chat"
    const rawBase = String(envMap.ANTHROPIC_BASE_URL ?? envMap.OPENAI_BASE_URL ?? "").trim()
    let base: string | undefined
    if (rawBase) {
      const clean = normalizeStructuredBase(rawBase, protocol, h)
      if (!clean) return "reject"
      base = clean
    }
    const rawModel = String(
      envMap.ANTHROPIC_MODEL ?? envMap.ANTHROPIC_DEFAULT_SONNET_MODEL ?? envMap.OPENAI_MODEL ?? "",
    ).trim()
    const draft: ImportDraft = {
      format: "claude_code_json",
      keys: [rawKey],
      ...(base ? { base, protocol } : {}),
      ...(rawModel ? { model: rawModel } : {}),
    }
    return draft
  },
}

// Rejects shell expansion ($VAR, ${VAR}, $(cmd), backticks) and OpenCode {env:VAR} placeholders.
function hasDisallowedPlaceholder(value: string): boolean {
  return hasShellExpansion(value) || /\{env:[^}]*\}/i.test(value)
}

function asPlainObject(value: unknown): Record<string, unknown> | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null
  return value as Record<string, unknown>
}

const CLINE_KEY_FIELDS = [
  "openAiApiKey",
  "apiKey",
  "anthropicApiKey",
  "geminiApiKey",
  "openRouterApiKey",
  "deepseekApiKey",
  "qwenApiKey",
] as const

const CLINE_BASE_FIELDS = [
  "openAiBaseUrl",
  "anthropicBaseUrl",
  "googleGeminiBaseUrl",
  "openRouterBaseUrl",
  "baseUrl",
] as const

const CLINE_MODEL_FIELDS = ["openAiModelId", "apiModelId", "modelId"] as const

const CLINE_SIGNATURE_FIELDS = new Set<string>([
  "openAiApiKey",
  "anthropicApiKey",
  "geminiApiKey",
  "openRouterApiKey",
  "deepseekApiKey",
  "qwenApiKey",
  "openAiBaseUrl",
  "anthropicBaseUrl",
  "googleGeminiBaseUrl",
  "openRouterBaseUrl",
  "openAiModelId",
  "apiModelId",
  "apiProvider",
])

function extractClineProfile(profile: Record<string, unknown>, h: PasteHelpers): ImportDraft | "reject" {
  if ("apiKeyHelper" in profile) return "reject"
  const keys = new Set<string>()
  let sawAnthropic = false
  let sawGemini = false
  for (const field of CLINE_KEY_FIELDS) {
    const raw = profile[field]
    if (typeof raw !== "string") continue
    const val = raw.trim()
    if (!val) continue
    if (hasDisallowedPlaceholder(val)) return "reject"
    keys.add(val)
    if (field === "anthropicApiKey") sawAnthropic = true
    if (field === "geminiApiKey") sawGemini = true
  }
  if (keys.size !== 1) return "reject"

  const rawProvider = typeof profile.apiProvider === "string" ? profile.apiProvider.trim().toLowerCase() : ""
  const bases = new Set<string>()
  for (const field of CLINE_BASE_FIELDS) {
    const raw = profile[field]
    if (typeof raw !== "string") continue
    const val = raw.trim()
    if (!val) continue
    if (hasDisallowedPlaceholder(val)) return "reject"
    bases.add(val)
    if (field === "anthropicBaseUrl") sawAnthropic = true
    if (field === "googleGeminiBaseUrl") sawGemini = true
  }
  if (bases.size > 1) return "reject"

  let protocol = "openai-chat"
  if (rawProvider === "anthropic" || rawProvider === "claude" || (!rawProvider && sawAnthropic)) {
    protocol = "anthropic"
  } else if (rawProvider === "gemini" || rawProvider === "google" || (!rawProvider && sawGemini)) {
    protocol = "gemini"
  }

  let base: string | undefined
  if (bases.size === 1) {
    const clean = normalizeStructuredBase([...bases][0], protocol, h)
    if (!clean) return "reject"
    base = clean
  }

  let model: string | undefined
  for (const field of CLINE_MODEL_FIELDS) {
    const raw = profile[field]
    if (typeof raw !== "string") continue
    const val = raw.trim()
    if (!val) continue
    if (hasDisallowedPlaceholder(val)) return "reject"
    model = val
    break
  }

  return {
    format: "cline_roo_json",
    keys: [...keys],
    ...(base ? { base, protocol } : {}),
    ...(model ? { model } : {}),
  }
}

// 1b. Cline / Roo Code single profile JSON or `{"currentApiConfigName": "...", "apiConfigs": {...}}`
const clineRooJsonParser: PasteFormatParser = {
  format: "cline_roo_json",
  parse(text, h) {
    if (!text.startsWith("{")) return null
    let parsed: unknown
    try {
      parsed = JSON.parse(text)
    } catch {
      return "reject"
    }
    const obj = asPlainObject(parsed)
    if (!obj) return "reject"
    if ("apiKeyHelper" in obj) return "reject"

    if ("apiConfigs" in obj) {
      const apiConfigs = asPlainObject(obj.apiConfigs)
      if (!apiConfigs) return "reject"
      const currentName = typeof obj.currentApiConfigName === "string" ? obj.currentApiConfigName.trim() : ""
      if (currentName) {
        const selected = asPlainObject(apiConfigs[currentName])
        if (!selected) return "reject"
        return extractClineProfile(selected, h)
      }
      const entries = Object.values(apiConfigs).map(asPlainObject).filter((v): v is Record<string, unknown> => v !== null)
      if (!entries.length) return "reject"
      const drafts: ImportDraft[] = []
      for (const entry of entries) {
        const d = extractClineProfile(entry, h)
        if (d === "reject") return "reject"
        drafts.push(d)
      }
      const first = drafts[0]
      for (const other of drafts.slice(1)) {
        if (other.keys[0] !== first.keys[0] || other.base !== first.base || other.protocol !== first.protocol) {
          return "reject"
        }
      }
      return first
    }

    const hasSignature = Object.keys(obj).some(k => CLINE_SIGNATURE_FIELDS.has(k))
    if (!hasSignature) return null
    return extractClineProfile(obj, h)
  },
}

function extractOpenCodeEntry(
  entry: Record<string, unknown>,
  fallbackModel: string | undefined,
  h: PasteHelpers,
): ImportDraft | "reject" {
  if ("apiKeyHelper" in entry) return "reject"
  const options = asPlainObject(entry.options)
  if (options && "apiKeyHelper" in options) return "reject"

  const rawKey = options?.apiKey ?? entry.apiKey
  if (typeof rawKey !== "string") return "reject"
  const key = rawKey.trim()
  if (!key || hasDisallowedPlaceholder(key)) return "reject"

  const rawBase = options?.baseURL ?? options?.apiBase ?? entry.baseURL ?? entry.apiBase
  const rawNpm = typeof entry.npm === "string" ? entry.npm.trim().toLowerCase() : ""
  let protocol = "openai-chat"
  if (rawNpm === "@ai-sdk/anthropic") {
    protocol = "anthropic"
  } else if (rawNpm === "@ai-sdk/google" || rawNpm === "@ai-sdk/google-vertex") {
    protocol = "gemini"
  }

  let base: string | undefined
  if (rawBase !== undefined) {
    if (typeof rawBase !== "string") return "reject"
    const trimmedBase = rawBase.trim()
    if (trimmedBase) {
      if (hasDisallowedPlaceholder(trimmedBase)) return "reject"
      if (!rawNpm && /anthropic/i.test(trimmedBase)) {
        protocol = "anthropic"
      }
      const clean = normalizeStructuredBase(trimmedBase, protocol, h)
      if (!clean) return "reject"
      base = clean
    }
  }

  let model: string | undefined
  if (typeof entry.model === "string" && entry.model.trim()) {
    model = entry.model.trim()
  } else if (fallbackModel) {
    model = fallbackModel
  } else {
    const modelsObj = asPlainObject(entry.models)
    if (modelsObj) {
      const modelKeys = Object.keys(modelsObj).map(k => k.trim()).filter(Boolean)
      if (modelKeys.length === 1) model = modelKeys[0]
    }
  }
  if (model !== undefined && hasDisallowedPlaceholder(model)) return "reject"

  return {
    format: "opencode_json",
    keys: [key],
    ...(base ? { base, protocol } : {}),
    ...(model ? { model } : {}),
  }
}

// 1c. OpenCode `opencode.json` (`{"provider": {"<id>": {"npm": ..., "options": {"baseURL", "apiKey"}}}}`)
//     or direct single-provider OpenCode block.
const opencodeJsonParser: PasteFormatParser = {
  format: "opencode_json",
  parse(text, h) {
    if (!text.startsWith("{")) return null
    let parsed: unknown
    try {
      parsed = JSON.parse(text)
    } catch {
      return "reject"
    }
    const obj = asPlainObject(parsed)
    if (!obj) return "reject"
    if ("apiKeyHelper" in obj) return "reject"

    const topModel = typeof obj.model === "string" && obj.model.trim() ? obj.model.trim() : undefined

    if ("provider" in obj) {
      const providers = asPlainObject(obj.provider)
      if (!providers) return "reject"
      const entries = Object.values(providers).map(asPlainObject).filter((v): v is Record<string, unknown> => v !== null)
      if (!entries.length) return "reject"
      const drafts: ImportDraft[] = []
      for (const entry of entries) {
        const d = extractOpenCodeEntry(entry, entries.length === 1 ? topModel : undefined, h)
        if (d === "reject") return "reject"
        drafts.push(d)
      }
      const first = drafts[0]
      for (const other of drafts.slice(1)) {
        if (other.keys[0] !== first.keys[0] || other.base !== first.base || other.protocol !== first.protocol) {
          return "reject"
        }
      }
      return first
    }

    const options = asPlainObject(obj.options)
    const looksLikeDirect =
      Boolean(options && ("baseURL" in options || "apiBase" in options || "apiKey" in options)) ||
      "baseURL" in obj ||
      "apiBase" in obj ||
      "npm" in obj
    if (!looksLikeDirect) return null
    return extractOpenCodeEntry(obj, topModel, h)
  },
}

// 2. Cloud IAM JSON / Service Account JSON / `{"api_key": "..."}`
const cloudIamAndJsonKeyParser: PasteFormatParser = {
  format: "cloud_iam",
  parse(text, h) {
    if (!text.startsWith("{")) return null
    try {
      const json = JSON.parse(text) as Record<string, unknown>
      const iam = h.normalizeIAMObject(json)
      const rawKey = json?.type === "service_account" ? JSON.stringify(json) : iam ?? json?.api_key
      if (typeof rawKey !== "string" || !h.validKey(rawKey)) return "reject"
      const kind = h.credentialKind(rawKey)
      if (kind === "service_account" || kind === "aws_iam") {
        return { format: "cloud_iam", kind, keys: [rawKey] }
      }
      if (kind === "token") {
        return { format: "cloud_iam", keys: [rawKey] }
      }
      return "reject"
    } catch {
      return "reject"
    }
  },
}

// 3. Codex CLI `config.toml` (`[model_providers.foo]`, `base_url = "..."`, `wire_api = "responses"`)
const codexTomlParser: PasteFormatParser = {
  format: "codex_toml",
  parse(text, h) {
    if (!/\[model_providers\.[^\]]+\]|wire_api\s*=|experimental_bearer_token\s*=/i.test(text)) return null
    const bases = new Set<string>()
    const keys: string[] = []
    let wireApi = ""
    let model = ""

    for (const rawLine of text.split(/\r?\n/)) {
      const line = rawLine.trim()
      if (!line || line.startsWith("#") || (line.startsWith("[") && line.endsWith("]"))) continue
      const eq = line.indexOf("=")
      if (eq <= 0) continue
      const k = line.slice(0, eq).trim().toLowerCase()
      const val = stripQuotes(line.slice(eq + 1).replace(/\s+#.*$/, ""))
      if (!val) continue
      if (hasShellExpansion(val)) return "reject"
      if (k === "base_url") bases.add(val)
      else if (k === "wire_api") wireApi = val.toLowerCase()
      else if (k === "model") model = val
      else if (k === "api_key" || k === "experimental_bearer_token" || k.endsWith("_api_key")) keys.push(val)
    }

    if (bases.size > 1 || keys.length !== 1) return "reject"
    const protocol = wireApi === "responses" ? "openai-responses" : "openai-chat"
    let base: string | undefined
    if (bases.size === 1) {
      const clean = normalizeStructuredBase([...bases][0], protocol, h)
      if (!clean) return "reject"
      base = clean
    }
    return {
      format: "codex_toml",
      keys,
      ...(base ? { base, protocol } : {}),
      ...(model ? { model } : {}),
    }
  },
}

const DOTENV_KEY_NAMES = new Set([
  "openai_api_key", "anthropic_api_key", "anthropic_auth_token", "gemini_api_key", "google_api_key",
  "deepseek_api_key", "dashscope_api_key", "qwen_api_key", "ark_api_key", "volcengine_api_key",
  "zhipuai_api_key", "zhipu_api_key", "moonshot_api_key", "kimi_api_key", "minimax_api_key",
  "siliconflow_api_key", "stepfun_api_key", "modelscope_api_key", "infiniai_api_key",
  "nvidia_api_key", "fireworks_api_key", "cerebras_api_key", "cohere_api_key",
  "openrouter_api_key", "xai_api_key", "mistral_api_key", "groq_api_key", "together_api_key",
  "qianfan_api_key", "tencent_api_key", "azure_openai_api_key", "api_key", "llm_api_key",
])

const DOTENV_BASE_NAMES = new Set([
  "openai_base_url", "openai_api_base", "anthropic_base_url", "gemini_base_url",
  "google_gemini_base_url", "deepseek_base_url", "dashscope_base_url", "ark_base_url",
  "base_url", "api_base", "llm_base_url", "azure_openai_endpoint",
])

const DOTENV_MODEL_NAMES = new Set([
  "openai_model", "anthropic_model", "anthropic_default_sonnet_model", "gemini_model", "model", "llm_model",
])

// 4. Multi-line or single-line `.env` / `export KEY=VALUE` blocks
const dotenvParser: PasteFormatParser = {
  format: "dotenv",
  parse(text, h) {
    if (/^curl\b/i.test(text) || /aws_access_key_id|aws_secret_access_key/i.test(text)) return null
    const lines = text.split(/\r?\n/).map(l => l.trim()).filter(l => l && !l.startsWith("#"))
    if (!lines.length) return null
    const looksLikeEnv = lines.some(l => /^(?:export\s+)?[A-Za-z_][A-Za-z0-9_]{1,63}\s*=/.test(l))
    if (!looksLikeEnv) return null

    const keys = new Set<string>()
    const bases = new Set<string>()
    let model = ""
    let sawAnthropicVar = false
    let sawGeminiVar = false

    for (const rawLine of lines) {
      let line = rawLine
      if (line.startsWith("export ")) line = line.slice("export ".length).trim()
      const eq = line.indexOf("=")
      if (eq <= 0) return "reject" // Mixed bare lines and KEY=VALUE lines fail closed.
      const varName = line.slice(0, eq).trim().toLowerCase()
      if (!/^[a-z_][a-z0-9_]{1,63}$/.test(varName)) return "reject"
      let rawVal = line.slice(eq + 1).trim()
      if (!rawVal.startsWith('"') && !rawVal.startsWith("'")) {
        rawVal = rawVal.replace(/\s+#.*$/, "").trim()
      }
      const val = stripQuotes(rawVal)
      if (!val) continue
      if (hasShellExpansion(val)) return "reject"

      if (varName.startsWith("anthropic_")) sawAnthropicVar = true
      if (varName.startsWith("gemini_") || varName.startsWith("google_gemini_")) sawGeminiVar = true

      if (DOTENV_KEY_NAMES.has(varName) || varName.endsWith("_api_key") || varName.endsWith("_auth_token")) {
        keys.add(val)
      } else if (DOTENV_BASE_NAMES.has(varName) || varName.endsWith("_base_url") || varName.endsWith("_api_base")) {
        bases.add(val)
      } else if (DOTENV_MODEL_NAMES.has(varName) || varName.endsWith("_model")) {
        if (!model) model = val
      }
    }

    // Conflicting multiple URLs or multiple distinct API keys in one .env block fail closed.
    if (keys.size !== 1 || bases.size > 1) return "reject"
    const protocol = sawAnthropicVar ? "anthropic" : sawGeminiVar ? "gemini" : "openai-chat"
    let base: string | undefined
    if (bases.size === 1) {
      const clean = normalizeStructuredBase([...bases][0], protocol, h)
      if (!clean) return "reject"
      base = clean
    }
    return {
      format: "dotenv",
      keys: [...keys],
      ...(base ? { base, protocol } : {}),
      ...(model ? { model } : {}),
    }
  },
}

// 5. AWS IAM INI / `AWS_ACCESS_KEY_ID` + `AWS_SECRET_ACCESS_KEY`
const awsIniParser: PasteFormatParser = {
  format: "cloud_iam",
  parse(text, h) {
    if (/^curl\b/i.test(text) || !/aws_access_key_id|aws_secret_access_key/i.test(text)) return null
    const key = h.normalizeAWSINI(text)
    if (!key || !h.validKey(key)) return "reject"
    return { format: "cloud_iam", kind: "aws_iam", keys: [key] }
  },
}

// 6. cURL snippet parser
const curlParser: PasteFormatParser = {
  format: "curl",
  parse(text, h) {
    if (!/^curl\b/i.test(text)) return null
    const command = text.replace(/\\\r?\n/g, " ")
    const urls = command.match(/https?:\/\/[^\s'"\\]+/gi)
    if (!urls || urls.length !== 1) return "reject"
    try {
      const url = new URL(urls[0])
      const key =
        command.match(/(?:authorization\s*:\s*bearer\s+|(?:x-goog-api-key|x-api-key|api-key)\s*:\s*)([^\s'"\\]+)/i)?.[1] ||
        url.searchParams.get("key")
      if (!key || hasShellExpansion(key) || !h.validKey(key)) return "reject"
      const gemini = url.pathname.match(/\/models\/([^/]+):(?:streamGenerateContent|generateContent)$/)
      const model = gemini?.[1] || command.match(/["']model["']\s*:\s*["']([^"']+)["']/)?.[1]
      const protocol = gemini
        ? "gemini"
        : /\/v1\/messages\/?$/.test(url.pathname)
          ? "anthropic"
          : /\/responses\/?$/.test(url.pathname)
            ? "openai-responses"
            : "openai-chat"
      url.hash = ""
      url.search = ""
      url.pathname = gemini
        ? url.pathname.slice(0, gemini.index)
        : url.pathname.replace(/\/(?:v1\/messages|chat\/completions|responses|embeddings|rerank|models|decisions)\/?$/, "")
      const base = url.href.replace(/\/$/, "")
      if (!h.endpoint(base) || base.includes(key) || (model && (!h.validModel(model) || model.includes(key)))) {
        return "reject"
      }
      return {
        format: "curl",
        keys: [key],
        base,
        ...(model ? { model } : {}),
        protocol,
      }
    } catch {
      return "reject"
    }
  },
}

// 7. Batch newline-separated bare API keys (up to 20 keys, never KEY=VALUE assignments)
const newlineKeysParser: PasteFormatParser = {
  format: "key_list",
  parse(text, h) {
    const keys = [...new Set(text.split(/\r?\n/).map(k => k.trim()).filter(Boolean))]
    if (!keys.length || keys.length > 20) return "reject"
    if (keys.some(k => !h.validKey(k) || /\s/.test(k) || hasShellExpansion(k) || /^[A-Za-z_][A-Za-z0-9_]{1,63}=/.test(k))) {
      return "reject"
    }
    return { format: "key_list", keys }
  },
}

export const PASTE_FORMAT_PARSERS: readonly PasteFormatParser[] = [
  claudeCodeJsonParser,
  clineRooJsonParser,
  opencodeJsonParser,
  cloudIamAndJsonKeyParser,
  codexTomlParser,
  dotenvParser,
  awsIniParser,
  curlParser,
  newlineKeysParser,
]

export function parseImportDraftWithHelpers(raw: string, h: PasteHelpers): ImportDraft | null {
  const text = raw.trim()
  if (!text || text.length > MAX_PASTE_CHARS) return null
  for (const parser of PASTE_FORMAT_PARSERS) {
    const res = parser.parse(text, h)
    if (res === "reject") return null
    if (res !== null) return validateImportDraft(res, h)
  }
  return null
}

// Reports whether clipboard text represents a structured snippet or multi-line
// payload that should route through offline smart-paste parsing rather than
// default single-field browser text insertion.
export function shouldInterceptSmartPaste(raw: string): boolean {
  if (!raw) return false
  if (/^\s*(?:curl\b|\{)/i.test(raw)) return true
  if (/[\r\n]/.test(raw)) return true
  if (/aws_access_key_id|aws_secret_access_key/i.test(raw)) return true
  if (/^\s*(?:export\s+)?[A-Za-z_][A-Za-z0-9_]{2,63}\s*=/.test(raw)) return true
  return false
}

// --- Consolidated platform endpoint, credential & IAM parsers ---

export function endpoint(value: string): URL | undefined {
  try {
    const url = new URL(value)
    if (/^https?:$/.test(url.protocol) && !url.username && !url.password &&
      !/[?#{}\\\s]/.test(value) && url.href.length <= 2048 && value.length <= 2048) return url
  } catch { /* Incomplete address. */ }
}

const ENDPOINT_OP_SUFFIXES = [
  "/chat/completions",
  "/completions",
  "/responses",
  "/embeddings",
  "/rerank",
  "/models",
  "/decisions",
] as const

export function sanitizePastedBaseURL(value: string): { url: string; trimmed: boolean } {
  const parsed = endpoint(value.trim())
  if (!parsed) return { url: value, trimmed: false }
  let path = parsed.pathname.replace(/\/+$/, "")
  let trimmed = false
  if (/\/(?:v1|anthropic)\/messages$/i.test(path)) {
    path = path.replace(/\/messages$/i, "")
    trimmed = true
  } else {
    for (const suffix of ENDPOINT_OP_SUFFIXES) {
      if (path.toLowerCase().endsWith(suffix)) {
        path = path.slice(0, path.length - suffix.length)
        trimmed = true
        break
      }
    }
  }
  if (!trimmed) return { url: value, trimmed: false }
  return { url: parsed.origin + path, trimmed: true }
}

export function regionChoiceValue(region: PresetRegion): string {
  return region.endpoints["openai-chat"] || Object.values(region.endpoints)[0] || ""
}

export function defaultPresetPattern(preset?: Preset): string {
  const firstRegion = preset?.regions?.[0]
  if (firstRegion) {
    return regionChoiceValue(firstRegion)
  }
  return preset?.deployments[0]?.base_url ?? ""
}

function normalizeEndpointKey(value: string): string {
  const trimmed = value.trim()
  if (!trimmed) return ""
  const parsed = endpoint(trimmed)
  if (!parsed) return trimmed.replace(/\/+$/, "")
  return parsed.origin + parsed.pathname.replace(/\/+$/, "")
}

export function matchingPresetRegion(preset: Preset | undefined, address: string): PresetRegion | undefined {
  const target = normalizeEndpointKey(address)
  if (!preset?.regions || !target) return undefined
  return preset.regions.find(r => Object.values(r.endpoints).some(candidate => normalizeEndpointKey(candidate) === target))
}

function regionBillingMode(region: PresetRegion | undefined): BillingMode {
  if (!region) return "paygo"
  if (region.default_billing_mode === "subscription_quota" || region.default_billing_mode === "free_pool" || region.default_billing_mode === "paygo") {
    return region.default_billing_mode
  }
  return /coding plan|token plan|step plan/i.test(region.name) ? "subscription_quota" : "paygo"
}

export function isSubscriptionRegion(preset: Preset | undefined, pattern: string): boolean {
  return regionBillingMode(matchingPresetRegion(preset, pattern)) === "subscription_quota"
}

export function defaultBillingModeForEndpoint(presets: Preset[], providerId: string, address: string, saved?: Pick<Account, "billing_mode">): BillingMode {
  // On edit, an omitted mode is the stored pay-as-you-go default.
  if (saved) return saved.billing_mode || "paygo"
  const preset = (providerId ? presets.find(p => p.id === providerId) : undefined) ?? matchingPreset(presets, address)
  return regionBillingMode(matchingPresetRegion(preset, address))
}

// An existing account can share an origin across protocols. Each saved
// route may replace its path. On creation the Gemini preset supplies these
// overrides on the server, while a custom endpoint defaults to Chat.
export function addressConflict(base: string, account?: Account, provider?: string, protocol?: string) {
  if (account) return account.deployments.some(d => protocolMismatch(d.protocol, base, d.base_path))
  if (!protocol && provider === "gemini") return false
  return protocolMismatch(protocol ?? "openai-chat", base)
}

// Only the new custom account's explicit protocol picker calls this.
// Never guess a proxy path or repair a malformed or credential-bearing URL.
export function protocolAddress(base: string, protocol: string) {
  const url = endpoint(base)
  if (!url || !protocolMismatch(protocol, base)) return base
  return url.origin + (protocol === "gemini" ? "/v1beta" : "/v1beta/openai")
}

export const validModel = (id: string) =>
  !!id && !/[\s\p{Cc}]/u.test(id) && new TextEncoder().encode(id).length <= 256

export const validKey = (s: string) => {
  if (!s.trim() || new TextEncoder().encode(s).length > 4096) return false
  const kind = credentialKind(s)
  const allowWS = kind === "aws_iam" || kind === "service_account"
  return !(allowWS ? /[^\P{Cc}\r\n\t]/u : /\p{Cc}/u).test(s)
}

// Same grammar as provider.AddressPlaceholders in the gateway.
const placeholders: Record<string, string> = { project: "[a-z0-9][a-z0-9-]{0,62}", location: "[a-z]+[-][a-z]+[0-9]+", region: "[a-z]{2}(?:[-][a-z]{1,16}){1,3}[-][0-9]{1,2}" }
const literal = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")

// Compare the literal address with a template from the supplier's form rules:
// an exact scheme, host and path, an optional final slash, nothing else. A
// placeholder that appears twice must have the same value both times.
function addressMatches(template: string, base: string) {
  const names: string[] = []
  let pattern = "^", last = 0
  for (const m of template.matchAll(/\{([a-z]+)\}/g)) {
    const grammar = placeholders[m[1]]
    if (!grammar) return false
    pattern += literal(template.slice(last, m.index)) + "(" + grammar + ")"
    names.push(m[1])
    last = m.index + m[0].length
  }
  const found = new RegExp(pattern + literal(template.slice(last)) + "/?$").exec(base)
  if (!found) return false
  const seen = new Map<string, string>()
  return names.every((name, i) => (seen.get(name) ?? (seen.set(name, found[i + 1]), found[i + 1])) === found[i + 1])
}

// Check the literal address as well as its origin. A bare origin, a
// sibling API or a template without a project must never receive a private key.
export function serviceAccountAddress(form: Form | undefined, base: string) {
  return !!form?.service_account_addresses?.some(template => addressMatches(template, base))
}

export function iamAddress(form: Form | undefined, base: string) {
  return !!form?.iam_addresses?.some(template => addressMatches(template, base))
}

function normalizeIAMObject(json: unknown): string | null {
  if (!json || typeof json !== "object" || (json as { type?: unknown }).type === "service_account") return null
  const root = json as Record<string, unknown>
  const src = (root.Credentials && typeof root.Credentials === "object" ? root.Credentials
    : root.credentials && typeof root.credentials === "object" ? root.credentials : root) as Record<string, unknown>
  const accessKeyId = String(src.access_key_id ?? src.AccessKeyId ?? "").trim()
  const secretAccessKey = String(src.secret_access_key ?? src.SecretAccessKey ?? "").trim()
  const sessionToken = String(src.session_token ?? src.SessionToken ?? src.Token ?? "").trim()
  if (!accessKeyId || !secretAccessKey || /[\s/,=;"']/.test(accessKeyId) || /\s/.test(secretAccessKey) || /\s/.test(sessionToken)) return null
  if (accessKeyId.startsWith("ASIA") && !sessionToken) return null
  return JSON.stringify(sessionToken
    ? { access_key_id: accessKeyId, secret_access_key: secretAccessKey, session_token: sessionToken }
    : { access_key_id: accessKeyId, secret_access_key: secretAccessKey })
}

function normalizeAWSINI(raw: string): string | null {
  let accessKeyId = ""
  let secretAccessKey = ""
  let sessionToken = ""
  for (const segment of raw.split(/[\r\n;]+/)) {
    let line = segment.trim()
    if (!line || line.startsWith("#") || (line.startsWith("[") && line.endsWith("]"))) continue
    if (line.startsWith("export ")) line = line.slice("export ".length).trim()
    const eq = line.indexOf("=")
    if (eq < 0) continue
    const k = line.slice(0, eq).trim().toLowerCase()
    const v = line.slice(eq + 1).trim().replace(/^["']+|["']+$/g, "")
    if (k === "aws_access_key_id") accessKeyId = v
    else if (k === "aws_secret_access_key") secretAccessKey = v
    else if (k === "aws_session_token" || k === "aws_security_token") sessionToken = v
  }
  if (accessKeyId.length < 8 || accessKeyId.length > 128 || !secretAccessKey) return null
  if (/[^\x20-\x7e]|[\s/,=;"']/.test(accessKeyId) || /[\s\p{Cc}]/u.test(secretAccessKey) || /[\s\p{Cc}]/u.test(sessionToken)) return null
  if (accessKeyId.startsWith("ASIA") && !sessionToken) return null
  return JSON.stringify(sessionToken
    ? { access_key_id: accessKeyId, secret_access_key: secretAccessKey, session_token: sessionToken }
    : { access_key_id: accessKeyId, secret_access_key: secretAccessKey })
}

// Reclassify the current password at each network boundary. Direct typing,
// password managers and wrapped JSON can all bypass a clipboard flag.
export function credentialKind(value: string) {
  const key = value.trim()
  if (key.startsWith("{")) {
    try {
      const parsed = JSON.parse(key)
      if (parsed?.type === "service_account") return "service_account"
      if (normalizeIAMObject(parsed)) return "aws_iam"
    } catch { /* Never treat partial JSON as a token. */ }
    return "invalid"
  }
  if (/^(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{12,124}(?::.*)?$/.test(key)) {
    const parts = key.split(":")
    if ((parts.length === 2 || parts.length === 3) && parts.every(p => p && !/\s/.test(p)) &&
      (!parts[0].startsWith("ASIA") || parts.length === 3)) return "aws_iam"
    return "invalid"
  }
  if (/aws_access_key_id|aws_secret_access_key/i.test(key)) {
    return normalizeAWSINI(key) ? "aws_iam" : "invalid"
  }
  return /private[_ ]key|service_account|[{}]/i.test(key) ? "invalid" : "token"
}

export function credentialAllowed(value: string, form: Form | undefined, base: string) {
  const kind = credentialKind(value)
  return kind === "token" ||
    kind === "service_account" && serviceAccountAddress(form, base) ||
    kind === "aws_iam" && iamAddress(form, base)
}

const pasteHelpers: PasteHelpers = {
  endpoint,
  sanitizeBaseURL: sanitizePastedBaseURL,
  validKey,
  validModel,
  credentialKind,
  normalizeIAMObject,
  normalizeAWSINI,
}

export function parseImportDraft(raw: string): ImportDraft | null {
  return parseImportDraftWithHelpers(raw, pasteHelpers)
}

// Treat snippets as data. Never execute shell expressions or retain the source
// command, query string, request payload or unrelated headers.
export function parsePaste(raw: string): PasteResult | null {
  const draft = parseImportDraft(raw)
  if (!draft) return null
  return {
    ...(draft.kind ? { kind: draft.kind } : {}),
    keys: draft.keys,
    ...(draft.base ? { base: draft.base } : {}),
    ...(draft.model ? { model: draft.model } : {}),
    ...(draft.protocol ? { protocol: draft.protocol } : {}),
  }
}

// Match only a declared preset address. A pasted sibling path may belong to
// a different protocol, especially Gemini's Chat compatibility endpoint.
export function matchingPreset(presets: Preset[], address: string) {
  const target = endpoint(address)
  if (!target) return
  const matches = (candidate: string) => {
    const known = endpoint(candidate)
    return known?.origin === target.origin && known.pathname.replace(/\/$/, "") === target.pathname.replace(/\/$/, "")
  }
  return presets.find(p => p.deployments.some(d => matches(d.base_url)) ||
    p.regions?.some(region => Object.values(region.endpoints).some(matches)))
}

export function knownCredential(preset: Preset | undefined, base: string) {
  const region = matchingPresetRegion(preset, base)
  const target = normalizeEndpointKey(base)
  return region?.credential_env || preset?.deployments.find(d => normalizeEndpointKey(d.base_url) === target)?.credential_env
}

// The gateway picks the price list for the address. Send its origin only: a
// half-typed address can still carry a credential or a private path.
export function catalogQuery(pid: string, base: string, q: string) {
  return new URLSearchParams({ provider: pid, base_url: base.trim().match(/^https:\/\/[^/@?#\\\s]+(?=$|\/)/)?.[0] ?? "", q: q.trim() })
}

export function expandEndpoint(pattern: string, workspace: string, project: string) {
  return pattern.replaceAll("{workspace}", workspace).replaceAll("{project}", project)
}
