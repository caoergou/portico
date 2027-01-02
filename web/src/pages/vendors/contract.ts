import type { PriceList } from "@/lib/model-price"
import type { OffPeakSchedule, Price, RateRules } from "../models/data"
import type { SupplierStatus } from "../models/suppliers"
import type { Deployment, Group, RouteStatus } from "../overview/overview-data"
import type { HealthVerdict } from "../status/health"

export const ACCOUNTS = "/admin/api/connections"
export const accountPath = (id: string) => ACCOUNTS + "/" + encodeURIComponent(id)
export const PAGE_SIZE = 25
export const MAX_SELECTION = 200

export type BillingMode = "paygo" | "subscription_quota" | "free_pool"

type Template = { model: string; base_url: string; protocol: string; credential_env?: string }
export type PresetRegion = {
  name: string
  display_names?: Record<string, string>
  default_billing_mode?: BillingMode
  restricted?: boolean
  subscription_terms?: string
  endpoints: Record<string, string>
  keys_url?: string
  credential_env?: string
}
export type Preset = {
  id: string
  name: string
  display_names?: Record<string, string>
  aliases?: string[]
  first_party_stems?: string[]
  group: string
  keys_url?: string
  model_catalog: boolean
  regions?: PresetRegion[]
  deployments: Template[]
  form?: Form
}
// The supplier's form rules, declared in the gateway's provider registry.
export type Form = { service_account_addresses?: string[]; iam_addresses?: string[]; model_prefix?: string; stage_each_model?: boolean }

export type WireConstraints = {
  disabled_params?: string[]
  disable_sampling_when_reasoning?: boolean
}

export type Model = {
  id: string
  name?: string
  canonical_model_id?: string
  status?: string
  retired?: boolean
  gateway_supported?: boolean
  model_type?: string
  description?: string
  description_zh?: string
  successor_model?: string
  compared_to?: string
  whats_new?: string[]
  whats_new_zh?: string[]
  is_latest_snapshot?: boolean
  wire_constraints?: WireConstraints | null
  off_peak?: OffPeakSchedule | null
  context?: number | null
  max_output?: number | null
  reasoning?: boolean | null
  tool_call?: boolean | null
  structured_output?: boolean | null
  modalities?: { input?: string[] | null; output?: string[] | null } | null
  input_per_mtok?: number | null
  output_per_mtok?: number | null
  cache_read_per_mtok?: number | null
  cache_write_per_mtok?: number | null
  catalog_rate_card?: Partial<Rate> & { source?: string }
  suggested_rate_card?: Partial<Rate> & { source?: string }
}

export type Snapshot = { last_synced_at?: string; last_error?: string; upstream: Model[] }
export type ResolvedPrice = {
  source?: string; read_at?: string; base_model?: string; cost_factor_bps?: number; list?: PriceList; official_pricing?: Price["official_pricing"]
  currency: string; input: number | null; output: number | null
  cache_read?: number | null; cache_write?: number | null
}
/** The account charges official prices in this currency: rate_micros / 1e6 of it for one USD. */
export type OfficialTerms = { currency: string; rate_micros: number }
export type Rate = { currency: string } & Partial<Record<RateField, number>> & RateRules
export type RateField = "input_microdollars_per_1m" | "output_microdollars_per_1m" | "cache_read_microdollars_per_1m" | "cache_write_microdollars_per_1m"

export type Route = Deployment & {
  name: string
  revision: number
  upstream_model: string
  /** Whether the gateway has ever enabled this route; absent on older gateways. */
  ever_enabled?: boolean
  base_model?: string
  protocol: string
  priority: number
  base_path?: string
  rate_card?: Rate
  clear_rate_card?: boolean
}
export type Subscription = {
  attribution?: { allowance_refs?: string[]; account_ref?: string; project_ref?: string }
  state: "approved" | "revoked" | "none" | "unknown"
  revision: number; restricted?: string; notice: string; current_notice_sha256: string
  subscription_id: string; attention?: string; automation?: boolean; protected_names?: string[]
  plan: { plan?: string; provider: string }; terms_url?: string; approved_by?: string; approved_at?: string
  scope?: Record<string, { model: string; slots?: Record<string, number> }>
}

export type Account = {
  subscription?: Subscription
  id: string
  name: string
  provider?: string
  base_url: string
  proxy?: string
  weight?: number
  icon?: string
  credential_env?: string
  has_secret?: boolean
  masked_hint?: string
  revision: number
  rate_card?: Rate
  billing_mode?: BillingMode
  cost_factor_bps?: number | null
  preferred_currency?: string
  official_pricing?: OfficialTerms
  default_groups: string[] | null
  auto_sync: boolean
  sync_state?: Snapshot
  deployments: Route[]
}
export type RouteStats = {
  price?: ResolvedPrice | null
  requests?: number | null
  // Of the requests that say something about the provider.
  succeeded?: number | null
  failed?: number | null
  success_rate?: number | null
  speed_samples?: number | null
  ttft_p50_ms?: number | null
  ttft_p95_ms?: number | null
  output_tps_p50?: number | null
  output_tps_p95?: number | null
}
export type Directory = {
  channels?: Pick<Route, "id" | "enabled" | "priority" | "public_model" | "protocol" | "upstream_model" | "base_model" | "revision">[]
  presets: Preset[]
  protocols: { id: string; name: string }[]
  proxy_profiles: string[]
  proxy_labels?: Record<string, string>
  preset_credentials?: Record<string, boolean>
  credential_encryption?: boolean
  channel_status: Record<string, RouteStatus & { provider_id?: string; catalog_model?: Model | null }>
  model_summaries?: Record<string, { providers?: string[]; model_type?: string; mixed_upstreams?: boolean; different_models?: boolean; removal_groups?: string[] | null }>
  route_stats?: Record<string, RouteStats>
  suppliers?: SupplierStatus[]
  health_verdict?: HealthVerdict
  groups: Group[]
}
export type Entitlements = { groups: Group[]; default_groups: string[] }
export type Catalog = {
  models: { provider_id: string; provider_name?: string; model: Model }[]
  available: boolean
  refresh_failed?: boolean
  truncated: boolean
}

export type Probe = {
  status: string
  protocol: string
  request_id?: string
  http_status?: number
  error?: { type?: string }
}
export type Outcome = {
  public_model: string
  upstream_model: string
  groups_status: string
  groupRequestId?: string
  groups?: string[]
  deployments: Probe[]
}
export type Published = { connection: Account; results: Outcome[]; activationError?: unknown }
