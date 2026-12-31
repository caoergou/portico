import type { Directory, Price, RateTier, Route, SavedRate } from "./data"
import { maximumPriority, minimumPriority } from "./writes"

export function inheritsGrants(routes: Pick<Route, "public_model">[], alias: string, previous?: string) {
  return alias !== previous && routes.some(row => row.public_model === alias)
}

export function priorityValue(text: string) {
  if (!/^-?\d+$/.test(text)) return null
  const value = Number(text)
  return Number.isInteger(value) && value >= minimumPriority && value <= maximumPriority ? value : null
}

// A route's base path replaces the entire account path. These restrictions
// apply only to the two official Google endpoints, never to custom proxies.
export function protocolMismatch(protocol: string, baseURL: string, basePath?: string) {
  const url = URL.parse(baseURL)
  if (url?.origin !== "https://generativelanguage.googleapis.com" || url.search || url.hash) return false
  const path = (basePath?.trim() || url.pathname).replace(/\/+$/, "")
  return (protocol === "openai-chat" && path === "/v1beta") || (protocol === "gemini" && path === "/v1beta/openai")
}

export function completePrice(p?: Price | null): p is Price & { input: number; output: number } {
  return typeof p?.currency === "string" && !!p.currency.trim()
    && p.input != null && Number.isFinite(p.input) && p.input >= 0
    && p.output != null && Number.isFinite(p.output) && p.output >= 0
}

// These are configured roles in priority order. Live health is shown separately.
export function configuredRole(row: Pick<Route, "enabled">, tierIndex: number, tierSize: number) {
  if (!row.enabled) return "disabled"
  if (tierSize > 1) return "equal"
  return tierIndex === 0 ? "primary" : "backup"
}

// A provider's preferred enabled route represents its pricing. A different
// source alone does not imply that requests are priced differently.
export function providerPrices(routes: Route[], d: Directory) {
  const seen = new Set<string>()
  const rates = new Set<string>()
  const offers = []
  const rank = (r: Route) => !r.enabled ? 2 : d.channel_status[r.id].state === "ready" ? 0 : 1
  for (const row of [...routes].sort((a, b) => rank(a) - rank(b))) {
    const status = d.channel_status[row.id]
    const provider = status.provider_id || status.supplier_name || row.id
    if (seen.has(provider)) continue
    seen.add(provider)
    const price = d.route_stats[row.id].price
    const p = completePrice(price) ? price : null
    rates.add(p ? JSON.stringify([p.currency, p.input, p.output, p.cache_read, p.cache_write]) : "unknown")
    offers.push({ id: row.id, name: status.supplier_name || status.provider_id || row.name, price: p })
  }
  return rates.size > 1 ? offers : []
}

// Match the gateway's case-insensitive USD default; a price keeps its own currency. A rounded JSON
// integer cannot safely be sent back as a complete replacement card.
export function editableRate(saved?: SavedRate) {
  const threshold = saved?.context_threshold_tokens
  if (threshold != null && (!Number.isSafeInteger(threshold) || threshold <= 0
    || saved?.input_microdollars_per_1m == null || saved.output_microdollars_per_1m == null)) return false
  const currency = saved?.currency?.trim().toUpperCase() || "USD"
  const amount = (value?: number | null) => value == null || (Number.isSafeInteger(value) && value >= 0)
  const tier = (value?: RateTier) => !!value && Number.isSafeInteger(value.above_tokens) && value.above_tokens > 0 &&
    value.input_microdollars_per_1m != null && value.output_microdollars_per_1m != null &&
    [value.input_microdollars_per_1m, value.output_microdollars_per_1m, value.cache_read_microdollars_per_1m, value.cache_write_microdollars_per_1m].every(amount)
  return /^[A-Z]{3}$/.test(currency) && [saved?.input_microdollars_per_1m, saved?.output_microdollars_per_1m,
    saved?.cache_read_microdollars_per_1m, saved?.cache_write_microdollars_per_1m,
    saved?.explicit_cache_read_microdollars_per_1m, saved?.cache_write_1h_microdollars_per_1m,
    saved?.explicit_cache_read_bps, saved?.cache_write_1h_bps].every(amount) &&
    (saved?.tiers == null || (Array.isArray(saved.tiers) && saved.tiers.every(tier)))
}

export function microInput(micros: number | undefined) {
  if (micros == null || !Number.isSafeInteger(micros) || micros < 0) return ""
  const digits = String(micros).padStart(7, "0")
  return (digits.slice(0, -6) + "." + digits.slice(-6)).replace(/\.?0+$/, "")
}

// A partial override is still stored even when there is no billable price.
// Render its known fields exactly, including a zero cache price.
export function priceInput(saved: SavedRate | undefined, price: Price | null, key: "input" | "output" | "cache_read" | "cache_write") {
  const micros = saved?.[`${key}_microdollars_per_1m`]
  if (micros != null) return editableRate(saved) ? microInput(micros) : ""
  const amount = price?.[key]
  const savedCur = saved?.currency?.trim().toUpperCase()
  const priceCur = price?.currency?.trim().toUpperCase() || "USD"
  if (amount == null || (savedCur ? priceCur !== savedCur : !/^[A-Z]{3}$/.test(priceCur)) || !Number.isFinite(amount) || amount < 0) return ""
  return amount.toFixed(6).replace(/\.?0+$/, "")
}
