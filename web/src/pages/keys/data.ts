import { validPlace, type Place } from "@/components/ip-place"
import { addDays, dayOf, isDay, startOfDay } from "@/lib/time"

// This month's use of one key, summed by the gateway from the ledger. Cost has
// the known amounts per currency; pending_cost_rows counts requests whose cost
// is not known yet.
export type KeyMonth = { calls: number; cost: Record<string, number>; pending_cost_rows: number; unpriced_rows?: number }
export type Key = {
  id: string
  name: string
  prefix: string
  created?: string
  last_used?: string
  last_client?: string
  last_used_ip?: string
  last_used_ip_location?: Place
  month?: KeyMonth
  expires_at?: string | null
  allowed_models?: string[] | null
  sub_budget_micros?: number | null
  sub_budget_currency?: string | null
  ip_allowlist_cidr?: string | null
  /** The limits are unknown, not absent. */
  limits_unreadable?: boolean
}
export type KeyCreatePayload = {
  name: string
  expires_at?: string
  allowed_models?: string[]
  sub_budget_micros?: number
  sub_budget_currency?: string
  ip_allowlist_cidr?: string
}
export type ExpiryPreset = "never" | "7" | "30" | "90" | "custom"
export type Owner = { user: string; key_id?: string; key_name?: string }
export type Profile = { principal: Owner; public_url?: string; capabilities?: unknown }

export const validOwner = (data: Profile) => typeof data?.principal?.user === "string" && !!data.principal.user &&
  (data.principal.key_name === undefined || typeof data.principal.key_name === "string") &&
  (data.principal.key_id === undefined || typeof data.principal.key_id === "string")

export function keyName(agent: string, date: Date, zone: string) {
  const platform = /Mac/.test(agent) ? "mac" : /Windows/.test(agent) ? "windows" : /Linux/.test(agent) ? "linux" : "browser"
  return platform + "-" + dayOf(date, zone)
}

// The suggested name, numbered when a listed key already uses it, so that two
// keys made on the same day can be told apart when one is revoked.
export function uniqueKeyName(base: string, taken: readonly string[]) {
  const names = new Set(taken.map((n) => n.trim().toLowerCase()))
  if (!names.has(base.toLowerCase())) return base
  for (let i = 2; ; i++) {
    const next = base + "-" + i
    if (!names.has(next.toLowerCase())) return next
  }
}

const count = (v: unknown) => typeof v === "number" && Number.isSafeInteger(v) && v >= 0
const validMonth = (m: KeyMonth) => !!m && count(m.calls) && count(m.pending_cost_rows) && (m.unpriced_rows === undefined || count(m.unpriced_rows)) &&
  !!m.cost && typeof m.cost === "object" && !Array.isArray(m.cost) &&
  Object.entries(m.cost).every(([code, v]) => /^[A-Z]{3}$/.test(code) && Number.isFinite(v))

export function validPath(id: unknown): id is string {
  return typeof id === "string" && !!id.trim() && id !== "." && id !== ".." && !id.includes("\\") && !id.includes("/")
}

export function validKeys(data: { keys: Key[] }) {
  return Array.isArray(data?.keys) && data.keys.every((key) => key && validPath(key.id) &&
    typeof key.name === "string" && typeof key.prefix === "string" &&
    (key.last_client === undefined || typeof key.last_client === "string") &&
    (key.last_used_ip === undefined || typeof key.last_used_ip === "string") && validPlace(key.last_used_ip_location) &&
    (key.month === undefined || validMonth(key.month)) &&
    (key.created === undefined || (typeof key.created === "string" && Number.isFinite(Date.parse(key.created)))) &&
    (key.last_used === undefined || (typeof key.last_used === "string" && Number.isFinite(Date.parse(key.last_used)))) &&
    (key.expires_at == null || (typeof key.expires_at === "string" && Number.isFinite(Date.parse(key.expires_at)))) &&
    (key.allowed_models == null || (Array.isArray(key.allowed_models) && key.allowed_models.every((m) => typeof m === "string" && !!m.trim()))) &&
    (key.sub_budget_micros == null || (Number.isSafeInteger(key.sub_budget_micros) && key.sub_budget_micros >= 0)) &&
    (key.sub_budget_currency == null || /^[A-Z]{3}$/.test(key.sub_budget_currency)) &&
    (key.ip_allowlist_cidr == null || typeof key.ip_allowlist_cidr === "string") &&
    (key.limits_unreadable === undefined || typeof key.limits_unreadable === "boolean"))
}

export function masked(prefix: string) {
  return prefix.replace(/…$/, "").slice(0, 12) + "…"
}

export function parseUsdMicros(raw: string): number | null | "invalid" {
  const trimmed = raw.trim()
  if (!trimmed) return null
  if (!/^\d+(?:\.\d{1,6})?$/.test(trimmed)) return "invalid"
  const usd = Number(trimmed)
  if (!Number.isFinite(usd) || usd < 0) return "invalid"
  const micros = Math.round(usd * 1_000_000)
  return Number.isSafeInteger(micros) ? micros : "invalid"
}

export function resolveExpiry(preset: ExpiryPreset, customDate: string, now: number, zone: string): string | null | "invalid" {
  if (preset === "never") return null
  if (preset === "7" || preset === "30" || preset === "90") {
    return new Date(now + Number(preset) * 86_400_000).toISOString()
  }
  const trimmed = customDate.trim()
  if (!isDay(trimmed)) return "invalid"
  // The last second of the day in the zone.
  const ts = startOfDay(addDays(trimmed, 1), zone) - 1000
  if (!Number.isFinite(ts) || ts <= now) return "invalid"
  return new Date(ts).toISOString()
}

export function mergeAllowedModels(checked: readonly string[], extraCsv: string): string[] {
  const fromCsv = extraCsv.split(",").map((s) => s.trim()).filter(Boolean)
  return [...new Set([...checked, ...fromCsv])]
}

function isValidIPv4(addr: string): boolean {
  const parts = addr.split(".")
  if (parts.length !== 4) return false
  return parts.every((part) => /^(?:0|[1-9]\d*)$/.test(part) && Number(part) >= 0 && Number(part) <= 255)
}

function isValidIPv6(addr: string): boolean {
  if (!addr || addr.includes("%") || addr.includes(":::")) return false
  const halves = addr.split("::")
  if (halves.length > 2) return false
  const parseSide = (side: string, allowTrailingV4: boolean): number | null => {
    if (!side) return 0
    const groups = side.split(":")
    let count = 0
    for (let i = 0; i < groups.length; i++) {
      const g = groups[i]
      if (allowTrailingV4 && i === groups.length - 1 && g.includes(".")) {
        if (!isValidIPv4(g)) return null
        count += 2
      } else {
        if (!/^[0-9a-fA-F]{1,4}$/.test(g)) return null
        count += 1
      }
    }
    return count
  }
  if (halves.length === 1) {
    return parseSide(halves[0], true) === 8
  }
  const left = parseSide(halves[0], false)
  const right = parseSide(halves[1], true)
  return left !== null && right !== null && left + right < 8
}

export function isValidIpAllowlist(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed) return true
  const tokens = trimmed.split(",").map((part) => part.trim()).filter(Boolean)
  if (tokens.length === 0) return false
  return tokens.every((tok) => {
    if (tok.includes("%")) return false
    if (tok.includes("/")) {
      const parts = tok.split("/")
      if (parts.length !== 2 || !/^(?:0|[1-9]\d*)$/.test(parts[1])) return false
      const bits = Number(parts[1])
      if (isValidIPv4(parts[0])) return bits >= 0 && bits <= 32
      if (isValidIPv6(parts[0])) return bits >= 0 && bits <= 128
      return false
    }
    return isValidIPv4(tok) || isValidIPv6(tok)
  })
}
