import { demoMessage } from "@/lib/portal"
import { compareMicros, validCost } from "@/lib/currency"
import type { PriceList } from "@/lib/model-price"
import { hashToLocation } from "@/lib/routes"

type Price = { currency: string; input?: number | null; output?: number | null; cache_read?: number | null; cache_write?: number | null
  // the price that the maker of the model publishes; the list only where members see providers
  official?: boolean; list?: PriceList }
export type VideoCapability = {
  accepted: boolean
  blocked?: string
  catalog_supported: boolean
  route_allowed: boolean
  audio_track?: boolean
  api_formats?: string[]
  probe_status: "verified" | "failed" | "unsupported" | "unknown"
  probe_format?: string
  probe_checked_at?: string
  probe_request_id?: string
}
export type Model = {
  id: string
  name: string
  canonical_model_id?: string
  family?: string
  model_type?: string
  status?: string
  retired?: boolean
  availability: "ready" | "disabled" | "cooldown" | "failed"
  fixed_name?: boolean
  via_backup?: boolean
  cooldown_until?: string
  context?: number
  max_output?: number
  client_protocols?: string[]
  data_leaves_region?: boolean
  modalities?: { input?: string[] }
  video?: VideoCapability
  reasoning?: boolean
  tool_call?: boolean
  structured_output?: boolean
  price?: Price | null
  prices_by_provider?: { provider: string; price: Price | null }[]
}
export type Directory = { models: Model[]; show_providers?: boolean }
export type Check = { total: number; passed?: number; failed?: number; unsupported?: number; checked_at?: string }
export type Capability = {
  client_protocols?: string[]
  model_profile?: { verified_features?: Record<string, Record<string, Check>> }
  id: string; kind: string; name: string; entitled: boolean; available: boolean
  request?: { status: string; created: string; reason: string; decided_at?: string; note?: string; decided_by?: string }
}
export type Account = { principal: { user: string; key_name?: string }; capabilities: Capability[] | null }
export type Devices = { keys: { name: string; last_client?: string; last_used?: string }[] }
export type Limit = {
  layer: "group" | "person" | "everyone" | "group_pool" | "key"; label?: string; group_name?: string; default_group?: boolean; period: "daily" | "weekly" | "monthly" | "total"; currency: string; limit: number
  remaining: number | null; spent: number | null; held: number | null; unpriced_requests?: number; used_is_lower_bound?: boolean; not_counted?: Record<string, number>; starts_at?: string; resets_at?: string
}
const periods = ["daily", "weekly", "monthly", "total"]
const strings = (data: unknown) => Array.isArray(data) && data.every(v => typeof v === "string")
const optionalStrings = (...data: unknown[]) => strings(data.filter(x => x != null))
const validVideo = (v: unknown) => {
  if (v === undefined) return true
  if (!v || typeof v !== "object") return false
  const c = v as VideoCapability
  return typeof c.accepted === "boolean" && typeof c.catalog_supported === "boolean" && typeof c.route_allowed === "boolean" &&
    (c.audio_track === undefined || typeof c.audio_track === "boolean") &&
    (!c.api_formats || strings(c.api_formats)) &&
    ["verified", "failed", "unsupported", "unknown"].includes(c.probe_status) &&
    optionalStrings(c.blocked, c.probe_format, c.probe_checked_at, c.probe_request_id)
}

export const validDirectory = (v: Directory) => Array.isArray(v?.models) && v.models.every(m =>
  m && typeof m.id === "string" && !!m.id && ["ready", "disabled", "cooldown", "failed"].includes(m.availability) &&
  (m.fixed_name === undefined || typeof m.fixed_name === "boolean") && (m.via_backup === undefined || typeof m.via_backup === "boolean") &&
  optionalStrings(m.canonical_model_id, m.family, m.model_type, m.status) && (m.retired === undefined || typeof m.retired === "boolean") && (!m.client_protocols || strings(m.client_protocols)) && (!m.modalities?.input || strings(m.modalities.input)) &&
  validVideo(m.video) &&
  (!m.prices_by_provider || (Array.isArray(m.prices_by_provider) && m.prices_by_provider.every(p => typeof p?.provider === "string"))))
export const validAccount = (v: Account) => typeof v?.principal?.user === "string" &&
  (v.capabilities === null || (Array.isArray(v.capabilities) && v.capabilities.every(c => c && strings([c.id, c.kind, c.name]) &&
    typeof c.available === "boolean" && typeof c.entitled === "boolean" && (!c.client_protocols || strings(c.client_protocols)) &&
    (!c.request || (strings([c.request.reason, c.request.status, c.request.created]) &&
      optionalStrings(c.request.note, c.request.decided_at, c.request.decided_by))))))
export const validLimits = (v: { limits: Limit[] }) => Array.isArray(v?.limits) && v.limits.every(r => r &&
  periods.includes(r.period) && ["person", "group", "everyone", "group_pool", "key"].includes(r.layer) &&
  (r.default_group === undefined || r.default_group === false ||
    (r.default_group === true && (r.layer === "group" || r.layer === "group_pool"))) &&
  optionalStrings(r.label, r.group_name, r.starts_at) && typeof r.currency === "string" &&
  /^[A-Z]{3}$/.test(r.currency) && Number.isSafeInteger(r.limit) &&
  (r.period === "total" ? (r.resets_at === undefined || typeof r.resets_at === "string") : (typeof r.resets_at === "string" && Number.isFinite(Date.parse(r.resets_at)))) &&
  [r.remaining, r.spent, r.held].every(n => n === null || Number.isSafeInteger(n)) &&
  validCost(r.not_counted) && (r.used_is_lower_bound === undefined || typeof r.used_is_lower_bound === "boolean") &&
  (r.unpriced_requests === undefined || (Number.isSafeInteger(r.unpriced_requests) && r.unpriced_requests >= 0)))

// A known zero already blocks requests in any currency. Other balances
// need a common currency and a known amount before we can rank them.
export function firstLimit(limits: Limit[]) {
  const stopped = limits.filter(r => r.remaining === 0)
  if (stopped.length) return stopped.length === 1 ? stopped[0] : undefined
  let least: Limit | undefined
  let tied = false
  for (const row of limits) {
    if (row.remaining == null) return
    const order = least?.remaining == null ? -1 : compareMicros(row.remaining, row.currency, least.remaining, least.currency)
    if (order === undefined) return
    if (order < 0) {
      least = row
      tied = false
    } else if (order === 0) tied = true
  }
  return tied ? undefined : least
}

// A pause is stored as an amount of zero. The limit of a key has no pause.
export const spendingPaused = (row: Limit) => row.limit === 0 && row.layer !== "key"

// Without an exchange rate the gateway cannot check a limit, and refuses too.
export const blocksRequests = (row: Limit) => !row.remaining

// A real group can be named "selfhost" too. Only the gateway knows which
// label is a fallback for the built-in group.
export const limitSource = (r: Limit) => JSON.stringify([r.layer, !!r.default_group, r.label, r.group_name?.trim()])

// A pause is one row for each amount that it replaces, and one card. The gateway
// names it before any other limit.
export function sortedLimits(limits: Limit[], first = firstLimit(limits)) {
  const rank = (r: Limit) => spendingPaused(r) ? 0 : r.remaining === 0 ? 1 : r.remaining == null ? 2 : r === first ? 3 : 4
  const pauses = new Set<string>()
  return limits.filter(r => {
    const pause = limitSource(r)
    if (!spendingPaused(r)) return true
    return !pauses.has(pause) && pauses.add(pause)
  }).sort((a, b) => rank(a) - rank(b) || periods.indexOf(a.period) - periods.indexOf(b.period))
}

export function limitHelp(row: Limit) {
  if (spendingPaused(row)) return "paused"
  if (row.remaining == null) return "pending"
  if (row.remaining !== 0) return null
  return row.held != null && row.held > 0 && row.spent != null && row.spent < row.limit ? "wait" : "full"
}

// Older gateways omit the verdict. Never infer first use from missing data.
export function welcome(hasExternalRequest: unknown) {
  return hasExternalRequest === true ? "verified" : hasExternalRequest === false ? "first" : null
}

export const protocols = new Map([
  ["openai-chat", "OpenAI Chat Completions"], ["openai-responses", "OpenAI Responses"],
  ["anthropic", "Anthropic Messages"], ["gemini", "Google Gemini"],
])
export function trialChoices(model: Model) {
  return model.availability === "ready" ? model.client_protocols?.filter(p => protocols.has(p)) ?? [] : []
}

export function trialFailure(status: number, type?: string, reason?: string) {
  const refusal = demoMessage(type)
  if (refusal) return refusal
  if (status === 402 && reason === "paused") return "connect.spending_paused"
  if (status === 402 || ["quota_exceeded", "insufficient_quota", "budget_exceeded"].includes(type ?? "")) return "connect.quota"
  if (status === 429) return "connect.later"
  if (status === 403 || type === "forbidden") return "portal.forbidden"
  if (status === 401) return "portal.expired"
  if (status === 503 || type === "unavailable") return "connect.offline"
  return status === 400 || type === "invalid_request" ? "connect.invalid" : "connect.unconfirmed"
}

export function keysPathFor(hash: string) {
  const plugin = new URLSearchParams(hashToLocation(hash)?.search).get("open")
  return plugin ? "/keys?" + new URLSearchParams({ open: plugin }) : "/keys"
}

export type MemberRequest = {
  id?: string
  capability: string
  status: string
  reason?: string
  created?: string
}

export const REASON_PRESET_KEYS = [
  "connect.reason_daily",
  "connect.reason_review",
  "connect.reason_debug",
  "connect.reason_eval",
] as const

export type ReasonPresetKey = (typeof REASON_PRESET_KEYS)[number]

export function requestableModelName(c: Capability): string {
  return c.name || c.id.replace(/^model:(?:managed\/)?/, "")
}

export function requestableModels(
  capabilities?: Capability[] | null,
  entitledIds?: ReadonlySet<string>,
): Capability[] {
  if (!Array.isArray(capabilities)) return []
  return capabilities.filter(
    c =>
      c &&
      c.kind === "model" &&
      c.available &&
      !c.entitled &&
      (!entitledIds || !entitledIds.has(requestableModelName(c))),
  )
}
