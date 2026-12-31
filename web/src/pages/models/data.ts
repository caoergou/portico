import type { PriceList } from "@/lib/model-price"
import type { Speed } from "../vendors/history-data"
import { displayCurrency, inDisplay, money, unitMoney } from "@/lib/currency"
import { groupLabel } from "../overview/overview-data"
import { validVerdict, type HealthVerdict } from "../status/health"
import { validSupplier, type SupplierState, type SupplierStatus } from "./suppliers"

// The administrative snapshot includes staged models, which are absent from member lists.
export const directoryPath = "/admin/api/channels?model_metrics=1"
export const accountsPath = "/admin/api/connections"
export type ModelKind = "standard" | "custom"
export type Price = {
  currency: string
  // rate_card, official, provider, catalog, base_model or plan
  source: string
  // the list of a price that an administrator chose; base_model is its model there
  list?: PriceList
  read_at?: string
  base_model?: string
  // the account's factor that the amounts contain
  cost_factor_bps?: number
  // the terms of an account that charges official prices; the amounts contain them
  // from is the currency of the maker's price; the rate counts only when it is another one
  official_pricing?: { currency: string; rate_micros: number; from: string; converted?: boolean
    // the maker's price itself, in the currency from
    list_price?: { input: number | null; output: number | null; cache_read?: number | null; cache_write?: number | null } }
  input: number | null
  output: number | null
  cache_read?: number | null
  cache_write?: number | null
}
export type WireConstraints = {
  disabled_params?: string[]
  disable_sampling_when_reasoning?: boolean
}
// The price is the peak price; the discount applies at all other times.
export type OffPeakSchedule = {
  peak: { days: string[]; start_minute_utc: number; end_minute_utc: number }[]
  holidays?: string
  input_bps: number
  output_bps: number
  label?: string
  label_zh?: string
}
export type Summary = Speed & {
  public_model: string
  display_name?: string
  canonical_model_id?: string
  family?: string
  catalog_status?: string
  retired?: boolean
  model_type?: string
  description?: string
  description_zh?: string
  release_date?: string
  deprecation_date?: string
  sunset_date?: string
  successor_model?: string
  compared_to?: string
  whats_new?: string[]
  whats_new_zh?: string[]
  is_latest_snapshot?: boolean
  wire_constraints?: WireConstraints | null
  off_peak?: OffPeakSchedule | null
  status: string
  supplier_status?: SupplierState
  supplier_note?: string
  // The provider that supplier_status, price and off_peak describe.
  first_supplier?: { connection_id: string; upstream_model: string }
  cooldown_until?: string
  providers: string[]
  mixed_upstreams: boolean
  different_models?: boolean
  ready_route_count: number
  route_count: number
  groups?: string[]
  member_groups: string[]
  inherited_groups?: string[]
  removal_groups?: string[] | null
  all_members: boolean
  price: Price | null
  // What the missing price of a provider means for requests, while the model is on.
  unpriced_effect?: string
  // The currency of a price in use that has no exchange rate, so no spending limit can count it.
  missing_rate?: string
  context?: number
  max_output?: number
  capabilities_known: boolean
  tool_call?: boolean
  structured_output?: boolean
  reasoning?: boolean
  modalities?: { input?: string[] }
  requests_30d: number | null
  success_rate_30d: number | null
  failovers_30d: number | null
  cost_30d: Record<string, number>
  pending_cost_rows_30d: number | null
  sample_count_30d?: number | null
  median_cost_microdollars_30d?: number | null
  availability_7d?: number | null
}
export type Deployment = {
  id: string
  name: string
  protocol: string
  public_model: string
  upstream_model: string
  priority: number
  weight?: number
  input_modalities?: string[]
  enabled: boolean
  revision: number
  base_path?: string
}
type Transport = { base_url: string; proxy?: string; credential_env?: string }
export type RateTier = {
  above_tokens: number
  input_microdollars_per_1m?: number
  output_microdollars_per_1m?: number
  cache_read_microdollars_per_1m?: number
  cache_write_microdollars_per_1m?: number
}
export type RateRules = {
  tiers?: RateTier[]
  explicit_cache_read_microdollars_per_1m?: number
  cache_write_1h_microdollars_per_1m?: number
  explicit_cache_read_bps?: number
  cache_write_1h_bps?: number
}
export type SavedRate = Partial<Record<"input_microdollars_per_1m" | "output_microdollars_per_1m" |
  "cache_read_microdollars_per_1m" | "cache_write_microdollars_per_1m", number>> & { currency?: string; context_threshold_tokens?: number | null } & RateRules
export type Route = Deployment & Transport & { rate_card?: SavedRate }
export type Account = Transport & {
  id: string
  name: string
  provider?: string
  revision: number
  default_groups: string[] | null
  deployments: Deployment[]
  rate_card?: SavedRate
  billing_mode?: string
  official_pricing?: { currency: string; rate_micros: number }
  sync_state?: { upstream?: { id: string; status: string }[] }
}
export type Accounts = { connections: Account[] }
export type Status = {
  connection_id: string
  state: string
  reason?: string
  cooldown_until?: string
  provider_id?: string
  supplier_name?: string
  supports_balance?: boolean
}
export type Directory = {
  channels: Route[]
  suppliers?: SupplierStatus[]
  health_verdict?: HealthVerdict
  channel_status: Record<string, Status>
  model_summaries: Record<string, Summary>
  model_clients: Record<string, {
    model: string
    protocols: string[] | null
    native_protocols?: string[] | null
    converted_protocols?: string[] | null
    claude_code: boolean
  }>
  route_stats: Record<string, Speed & { requests: number | null; price: Price | null }>
  protocols: { id: string; name: string }[]
  groups: { name: string; admin: boolean; member_count: number }[]
  stats_30d: {
    available: boolean
    requests: number | null
    success_rate: number | null
    failovers: number | null
    cost: Record<string, number>
    pending_cost_rows: number | null
  }
}

export const strings = (v: unknown): v is string[] => Array.isArray(v) && v.every((s) => typeof s === "string")
const named = (row: { id: string; name: string }) => typeof row?.id === "string" && !!row.id && typeof row.name === "string"
const validRoute = (r: Deployment) => named(r) && typeof r.enabled === "boolean" && typeof r.protocol === "string"
  && typeof r.public_model === "string" && typeof r.upstream_model === "string" && Number.isInteger(r.priority)
  && Number.isSafeInteger(r.revision) && r.revision > 0 && (r.input_modalities == null || strings(r.input_modalities))

// 与后端 catalog.CanonicalModelKey 对齐，剥离供应商前缀、AWS 区域前缀、日期与版本后缀以识别标准同源模型。
export function canonicalBaseModelKey(id: string): string {
  let key = id.trim().toLowerCase().replace(/(?:-v\d+)?:\d+$/, "")
  if (key.includes("/")) {
    key = key.slice(key.indexOf("/") + 1)
  } else if (key.includes(":")) {
    key = key.slice(key.indexOf(":") + 1)
  }
  key = key.replace(/^(?:(?:us|eu|ap|apac|ca|sa|me|af|gov|cn)\.)?(?:anthropic|amazon|meta|mistral|cohere|ai21|deepseek|google|openai|qwen|stability|twelvelabs)\./, "")
  key = key.replace(/^(?:us|eu|ap|apac|ca|sa|me|af|gov|cn)\.[a-z0-9-]+\./, "")
  key = key.replace(/-\d{8}$/, "")
  return key
}

export function isStandardRoute(r: Pick<Deployment, "public_model" | "upstream_model">) {
  if (r.public_model === r.upstream_model || r.public_model === r.upstream_model.replaceAll("/", ":")) return true
  const pub = canonicalBaseModelKey(r.public_model)
  const up = canonicalBaseModelKey(r.upstream_model)
  return !!pub && pub === up
}

export function validAccounts(a: Accounts) {
  return Array.isArray(a?.connections) && a.connections.every((c) => named(c) && typeof c.base_url === "string"
    && Number.isSafeInteger(c.revision) && Array.isArray(c.deployments) && c.deployments.every(validRoute)
    && (c.default_groups === null || strings(c.default_groups)))
}

export function validDirectory(d: Directory) {
  return Array.isArray(d?.channels) && typeof d.stats_30d?.available === "boolean"
    && Array.isArray(d.protocols) && d.protocols.every(named)
    && Array.isArray(d.groups) && d.groups.every((g) => typeof g?.name === "string" && typeof g.admin === "boolean")
    && (d.suppliers ?? []).every(validSupplier) && (d.health_verdict === undefined || validVerdict(d.health_verdict))
    && !!d.model_summaries && d.channels.every((r) => {
      if (!validRoute(r) || typeof r.base_url !== "string") return false
      const s = d.model_summaries[r.public_model], c = d.model_clients?.[r.public_model]
      return s?.public_model === r.public_model && (s.groups == null || strings(s.groups)) && strings(s.member_groups) && (s.inherited_groups == null || strings(s.inherited_groups)) && strings(s.providers)
        && (s.modalities?.input == null || strings(s.modalities.input))
        && typeof c?.model === "string" && (c.protocols === null || strings(c.protocols))
        && (c.native_protocols == null || strings(c.native_protocols))
        && (c.converted_protocols == null || strings(c.converted_protocols))
        && typeof d.channel_status?.[r.id]?.state === "string" && !!d.route_stats?.[r.id]
    })
}

// The groups a model may be opened to. The built-in default group stays in the
// list before it has members, so a new model can be opened to new members.
export function selectableGroups(groups: Directory["groups"], { includeAdmins = false }: { includeAdmins?: boolean } = {}) {
  return groups.filter((g) => includeAdmins || !g.admin)
}

// A saved name wins; the built-in default group uses its localized name.
export function groupDisplayName(name: string, adminLabel: string, defaultLabel: string, groupNames?: Map<string, string>) {
  return groupNames?.get(name) || (name === "selfhost" ? defaultLabel : groupLabel(name, adminLabel))
}

export function catalog(d: Directory, accounts: Account[]) {
  const names = new Map(accounts.map((a) => [a.id, a.name]))
  const grouped = new Map<string, Route[]>()
  for (const r of d.channels) {
    const routes = grouped.get(r.public_model) ?? []
    routes.push(r)
    grouped.set(r.public_model, routes)
  }
  return [...grouped].map(([key, routes]) => {
    const s = d.model_summaries[key]
    const owners = new Set(routes.map((r) => d.channel_status[r.id].connection_id))
    const providerModels = Array.from(new Set(routes.map((r) => r.upstream_model).filter(Boolean)))
    const isMixed = s.different_models ?? s.mixed_upstreams
    const kind: ModelKind = !isMixed && routes.length > 0 && routes.every(isStandardRoute) ? "standard" : "custom"
    const search = [key, s.display_name, s.description, s.description_zh, ...s.providers, ...routes.flatMap((r) => [r.name, r.upstream_model]),
      ...Array.from(owners, (id) => names.get(id))].join(" ").toLowerCase()
    return { key, s, routes, owners: owners.size, search, kind, providerModels }
  })
}
export type Model = ReturnType<typeof catalog>[number]

export function matches(m: Model, query: string, state: string, group: string, kind: "" | ModelKind = "") {
  return (!kind || m.kind === kind)
    && (!state || (state === "unpriced" ? !!m.s.unpriced_effect : (m.s.supplier_status ?? "unknown") === state))
    && (!group || m.s.member_groups.includes(group))
    && m.search.includes(query.trim().toLowerCase())
}

// Converted to the display currency; `precise` keeps six decimals for unit prices.
export function amount(value?: number | null, currency?: string, precise = false) {
  if (value == null || !Number.isFinite(value) || value < 0 || !currency) return "—"
  return precise ? unitMoney(value, currency) : money(value, currency)
}

export function spend(cost: Record<string, number> | null) {
  const shown = inDisplay(cost ?? {})
  const first = displayCurrency()
  return Object.entries(shown)
    .sort(([a], [b]) => Number(b === first) - Number(a === first))
    .map(([currency, n]) => amount(n, currency))
    .join(" + ") || "—"
}

// 1,000,000 is 1M and 128,000 is 128K. So are 1,048,576 and 131,072.
export function tokens(n: number) {
  for (const [unit, size, binary] of [["M", 1_000_000, 1_048_576], ["K", 1_000, 1_024]] as const) {
    if (n < size) continue
    const exact = n % size !== 0 && n % binary === 0
    return (exact ? n / binary : Math.round((n / size) * 10) / 10).toLocaleString("en-US") + unit
  }
  return String(n)
}

export function median(s: Pick<Summary, "sample_count_30d" | "median_cost_microdollars_30d">) {
  const v = s.median_cost_microdollars_30d
  return (s.sample_count_30d ?? 0) >= 20 && v != null && Number.isFinite(v) && v >= 0 ? v / 1e6 : null
}

export function medianAmount(usd: number | null) {
  if (usd == null) return "—"
  return amount(usd, "USD", true)
}

export function missingMedian(s: Pick<Summary, "sample_count_30d">) {
  const n = s.sample_count_30d
  return n != null && Number.isSafeInteger(n) && n >= 0 && n < 20 ? "models.collecting" : "models.unknown"
}

export function artwork(s: Pick<Summary, "canonical_model_id" | "family" | "public_model">) {
  for (const name of [s.canonical_model_id, s.family, s.public_model]) {
    const leaf = name?.toLowerCase().split("/").pop() ?? ""
    const id = leaf.match(/^[a-z]+(?=[.0-9_:-]|$)/)?.[0] ?? ""
    if (id === "mixtral") return "/model-icons/mistral.svg"
    if (id === "gpt" || /^o[1-9](-|$)/.test(leaf)) return "/provider-icons/openai.svg"
    if (["deepseek", "gemini"].includes(id)) return "/provider-icons/" + id + ".svg"
    if (["claude", "qwen", "gemma", "mistral", "kimi", "llama", "grok", "glm"].includes(id)) return "/model-icons/" + id + ".svg"
  }
}
