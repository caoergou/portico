export type ErrorCodeEntry = {
  code: string
  status: number
  /** The usual X-Should-Retry. "depends": the gateway decides per request, or sends no header. */
  retry: "true" | "depends" | "false"
  retryAfter?: boolean
  link?: { href: string; labelKey: "reference.link_keys" | "reference.link_models" | "reference.link_usage" }
}

// Mirrors `modelErrorCodes` in internal/gateway/retry_advice.go.
// web/src/pages/reference/errors.test.ts parses the Go source and fails if these diverge.
export const ERROR_CODES: readonly ErrorCodeEntry[] = [
  // Worth sending again
  { code: "public_demo_visitor_limit", status: 429, retry: "true", retryAfter: true },
  { code: "public_demo_day_limit", status: 503, retry: "true", retryAfter: true },
  { code: "rate_limited", status: 503, retry: "true", retryAfter: true },
  { code: "principal_rate_limited", status: 429, retry: "true", retryAfter: true },
  { code: "batch_throttled", status: 429, retry: "true", retryAfter: true },
  { code: "ledger_unavailable", status: 503, retry: "true" },
  { code: "upload_incomplete", status: 408, retry: "true" },
  { code: "reservation_released", status: 409, retry: "true" },

  // Depends on what happened
  { code: "upstream_error", status: 502, retry: "depends", retryAfter: true, link: { href: "/usage", labelKey: "reference.link_usage" } },
  { code: "upstream_credential_rejected", status: 502, retry: "depends" },
  { code: "upstream_forbidden", status: 502, retry: "depends" },
  { code: "upstream_model_unavailable", status: 502, retry: "depends" },
  { code: "no_vendor", status: 503, retry: "depends" },
  { code: "guardrail_policy_unavailable", status: 503, retry: "depends" },
  { code: "server_error", status: 200, retry: "depends", link: { href: "/usage", labelKey: "reference.link_usage" } },
  { code: "rate_limit_exceeded", status: 200, retry: "depends" },
  { code: "server_overloaded", status: 200, retry: "depends" },
  { code: "invalid_api_key", status: 200, retry: "depends" },
  { code: "insufficient_permissions", status: 200, retry: "depends" },

  // Change something first
  { code: "secret_detected", status: 400, retry: "false" },
  { code: "unauthenticated", status: 401, retry: "false", link: { href: "/keys", labelKey: "reference.link_keys" } },
  { code: "public_demo_not_available", status: 403, retry: "false" },
  { code: "public_demo_full", status: 403, retry: "false" },
  { code: "not_entitled", status: 403, retry: "false", link: { href: "/connect", labelKey: "reference.link_models" } },
  { code: "invalid_request", status: 400, retry: "false", link: { href: "/connect", labelKey: "reference.link_models" } },
  { code: "request_too_large", status: 413, retry: "false" },
  { code: "unsupported_content_encoding", status: 415, retry: "false" },
  { code: "request_cost_unbounded", status: 400, retry: "false" },
  { code: "unsupported_request_format", status: 400, retry: "false" },
  { code: "invalid_session_pin", status: 400, retry: "false" },
  { code: "provider_conflict", status: 400, retry: "false" },
  { code: "session_pin_required", status: 400, retry: "false" },
  { code: "unsupported_model_input", status: 400, retry: "false", link: { href: "/connect", labelKey: "reference.link_models" } },
  { code: "image_input_disabled", status: 400, retry: "false", link: { href: "/connect", labelKey: "reference.link_models" } },
  { code: "video_input_disabled", status: 400, retry: "false", link: { href: "/connect", labelKey: "reference.link_models" } },
  { code: "video_link_unsupported", status: 400, retry: "false" },
  { code: "video_type_unsupported", status: 400, retry: "false" },
  { code: "video_too_large", status: 413, retry: "false" },
  { code: "budget_exhausted", status: 402, retry: "false", link: { href: "/usage", labelKey: "reference.link_usage" } },
  { code: "zdr_policy_blocked", status: 403, retry: "false" },
  { code: "not_found", status: 404, retry: "false" },
  { code: "conflict", status: 409, retry: "false" },
  { code: "quota_exhausted", status: 429, retry: "false", retryAfter: true, link: { href: "/usage", labelKey: "reference.link_usage" } },
  { code: "session_paused", status: 429, retry: "false", retryAfter: true, link: { href: "/usage?view=sessions", labelKey: "reference.link_usage" } },
  { code: "unpriced_model", status: 503, retry: "false" },
  { code: "missing_exchange_rate", status: 503, retry: "false" },
  { code: "guardrail_policy_unusable", status: 503, retry: "false" },
  { code: "setup_required", status: 503, retry: "false" },
  { code: "upstream_outcome_unknown", status: 502, retry: "false", link: { href: "/usage", labelKey: "reference.link_usage" } },
  { code: "incompatible_tool_history", status: 502, retry: "false" },
  { code: "invalid_decision_output", status: 502, retry: "false" },
  { code: "experimental_capability_hub_disabled", status: 404, retry: "false" },
  { code: "invalid_request_error", status: 400, retry: "false" },
  { code: "context_length_exceeded", status: 400, retry: "false" },
  { code: "max_tokens_required", status: 400, retry: "false" },
  { code: "unsupported_feature", status: 400, retry: "false" },
  { code: "unsupported_parameter", status: 400, retry: "false" },
  { code: "conflicting_token_limits", status: 400, retry: "false" },
  { code: "invalid_reasoning_effort", status: 400, retry: "false" },
  { code: "unsupported_reasoning_effort", status: 400, retry: "false" },
  { code: "conflicting_reasoning_controls", status: 400, retry: "false" },
  { code: "provider_routing_disabled", status: 400, retry: "false" },
  { code: "invalid_provider_field_type", status: 400, retry: "false" },
  { code: "empty_provider_field", status: 400, retry: "false" },
  { code: "unknown_provider_field", status: 400, retry: "false" },
  { code: "too_many_provider_entries", status: 400, retry: "false" },
  { code: "invalid_provider_id", status: 400, retry: "false" },
  { code: "duplicate_provider_entry", status: 400, retry: "false" },
  { code: "conflicting_provider_filters", status: 400, retry: "false" },
] as const
