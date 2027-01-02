// The gateway judges the providers (docs/api.md, "Health of the providers").
// Every page shows that verdict from here and decides nothing itself.

export type CallFigures = { requests: number; failures: number; failure_rate: number; top_cause?: string }
/** What the results of a model, or of the models of a provider, showed. */
export const supplierStates = ["working", "warning", "degraded", "failing", "untested", "disabled", "unknown"] as const
export type SupplierState = (typeof supplierStates)[number]
/** A provider can also have a reason why no request reaches it. */
export const providerStates = ["working", "warning", "degraded", "failing", "credential_error", "cooldown", "untested", "disabled", "unknown"] as const
export type ProviderState = (typeof providerStates)[number]

export type ProviderHealth = CallFigures & {
  /** Its ID, as in the account filter of the request records. */
  connection: string
  name: string
  state: ProviderState
  cooldown_until?: string
  /** When every model of the provider became off; absent when unknown. */
  disabled_at?: string
  /** The models that are on, and how many of them fail. */
  models: number
  failing: number
  p50_latency_ms: number | null
  p95_latency_ms: number | null
  /** The model whose failure rate decides the state. */
  worst_model?: CallFigures & { model: string; upstream_model: string }
  /** From the configuration file, so it has no page. */
  from_config?: boolean
}
export type Period = { from: string; to: string }
export type HealthVerdict = Period & {
  state: "healthy" | "warning" | "degraded" | "failing" | "unreachable" | "insufficient_samples" | "unknown"
  provider_requests: number
  provider_failures: number
  failure_rate: number
  top_cause?: string
  /** The one that needs a look first comes first. */
  providers: ProviderHealth[]
}

export const validFigures = (f?: CallFigures) => Number.isSafeInteger(f?.requests) && Number.isSafeInteger(f?.failures) && Number.isFinite(f?.failure_rate)
const validDisabledAt = (value?: string) => value === undefined || typeof value === "string" && Number.isFinite(Date.parse(value))
export const validVerdict = (v?: HealthVerdict) => typeof v?.state === "string" && Number.isFinite(Date.parse(v.from)) && Number.isFinite(Date.parse(v.to))
  && Number.isSafeInteger(v.provider_requests) && Number.isSafeInteger(v.provider_failures) && Number.isFinite(v.failure_rate)
  && Array.isArray(v.providers) && v.providers.every((p) => typeof p?.connection === "string" && typeof p.name === "string"
    && providerStates.includes(p.state) && validFigures(p) && validDisabledAt(p.disabled_at) && (!p.worst_model || validFigures(p.worst_model)))

/** The requests that a number of failures counts, neither more nor fewer. */
export const failuresPath = ({ from, to }: Period, filter: { account?: string; provider_model?: string } = {}) =>
  "/traces?" + new URLSearchParams({ status: "provider_failure", type: "model", ...filter, from, to })
