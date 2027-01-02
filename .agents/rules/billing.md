# Billing rules

Status: v2, 2026-12-20.

Read before changing `internal/pricing`, `internal/meter`, the usage structs in `internal/model` (`openAIUsage`, `anthropicUsage`, `responsesUsage`), quota or budget code, or any ledger field.

Terms: **usage** is what an upstream reported (`pricing.Usage`); a **dim** is one priced quantity in a ledger row (`meter.Dim`); an **attempt** is one outbound call (`meter.Attempt`).

## B1 Known usage only grows (INV-04)

- Merge usage field by field as frames arrive. A later frame without a field leaves the earlier value in place.
- Read usage from error frames and from non-2xx bodies too (`providerFailure`).
- An invalid count (negative, fractional, past the exact-integer range, cache larger than input) drops that one field. It never lowers another field. See `validCount`.
- Check: `TestChatUsageAccumulatesAcrossEventsIncludingError`, `TestInvalidProviderCountsNeverReduceBillableDimensions`.

## B2 Unknown and zero are different values (INV-03)

- The Go zero value is the trap: a `float64` cannot tell "not provided" from `0`. An optional scalar that affects money or usage is a pointer (`*float64` or `*int64`), as in the manifest token prices and the usage structs. Never write `x == 0` to mean "absent".
- A missing price gives `price_status: "unknown"`, no `unit_price` and no `cost` on the wire, and `cost_pending` on the row. An explicit zero price (including `subscription_quota` Coding Plans and `free_pool` self-hosted capacity) is a known free rate and is written as `0`.
- A count the upstream did not report is absent from `pricing.Usage`. A reported zero is present with value 0.
- Check: `TestMissingPriceIsDistinctFromAnExplicitFreeRate`, `TestManifestTokenPricesPreserveMissingAndExplicitZero`, `TestLegacyManagedPriceAndKnownFreeRemainDistinct`.

## B3 A failure that reported usage is billed and not replayed (INV-02)

- Price it, record it on its own attempt, set `X-Should-Retry: false`, and leave the attempt loop.
- A usage object in unknown units, a truncated error body, or a transport failure after connecting is `unknown`: status `unknown`, cost pending, no further attempt.
- For the interrupted stream exception in INV-03, count output only after a successful downstream write. Keep no content after parsing. Preserve the original receipt for routing and retry decisions. Fill only absent token counts in a separate pricing input, using measurable text and the rates of the actual attempt. Reported zero counts remain zero.
- Mark the settled amount `cost_estimated` only when the local counts contributed. Keep the failed or aborted outcome. Use the same settlement, hold release, currency, rollups and limit checks as a reported charge. No output means no estimate. An unmeasurable input without an input receipt, a missing price, or an uncertain acceptance cannot justify an estimate.
- Check: `TestInterruptedUsageAcrossProtocols`, `TestInterruptedUsageReceipts`, `TestInterruptedEstimateCountsAgainstLimits`.
- Check: `TestManagedFailoverHonorsErrorUsageAcrossProtocols`, `TestErrorReceiptBoundsAndUnknownUsage`, `TestManagedFailoverPreservesUnconfirmedAcceptance`.

## B4 One request, one row

- A managed request has one request ID and one ledger row with one attempt per outbound call. Each attempt carries its own dims. Never write a row per attempt. A skipped candidate is not an attempt.
- The requested model name and the upstream model name are separate fields. Do not reuse one for the other, and do not look up a price by the requested name.
- Attempt creation (`BeginAttempt`) and settlement (`SettleAttempt`) run synchronously against the database store (updating `usage_window_rollups` inside the settlement transaction). Outbound telemetry/billing fan-out runs strictly post-settlement via bounded `MeterSink` workers (`internal/ext`), never on an unbounded `Emit` bus.
- Check: `TestManagedFailoverAttemptsShareOneRequestAndUsage`.

## B5 Currencies never mix

- Every priced dim carries its currency (`USD`, `CNY`, etc.). Totals, budgets and displays are kept per currency unless settled via an explicit configured exchange rate snapshot.
- No implicit cross-currency sum without a configured rate, and no default currency for a dim that has none.
- Check: give any test that sums cost a second currency and assert two separate totals.

## B6 Money arithmetic: integer micro-units

- Settled amounts are stored as integers (`int64` micro-units, `1e6` per currency unit) next to `currency`, `native_currency`, `native_cost_micros`, `fx_rate_bps`, and `price_source`.
- Do not add new `float64` accumulators, compare money with `==`, or round inside a sum. Both managed Deployments and declarative Supplier Pack manifests resolve into integer `pricing.ResolvedRates` and compute costs via `pricing.ComputeMicrodollarsWithTier`.
- Window totals aggregate atomically into `usage_window_rollups` (`scope_kind, scope_id, bucket_start, currency, settled_micros, request_count`) inside `SettleAttempt` so raw `ledger_events` can be pruned by retention TTL without losing financial totals.

## B7 Entry bounds and pragmatic account cost policies

- A client-supplied number that multiplies cost is range-checked before the reserve step: `max_tokens`, `n`, image count and size, request body size. Out of range is a 400 before egress. The limits are set in the card that adds the check.
- Arithmetic saturates. A quantity never wraps, goes negative or becomes NaN.
- Tollarch has no top-ups, payment gateways, or public resale redemption codes. However, real enterprise and team accounts frequently operate under negotiated cloud discounts, 3rd-party relay group multipliers, flat-rate Coding Plan subscriptions, or self-hosted GPU pools: provider accounts MAY configure an integer `cost_factor_bps` (default `10000` = `1.00x`, range `[0, 1000000]`) and `billing_mode` (`paygo` | `subscription_quota` | `free_pool`), plus catalog UTC off-peak discount schedules, applied via saturating integer basis-point math.

## B8 Pre-egress reserve-and-settle budgets

- Daily quota exceeded answers 429 with `Retry-After`; monthly budget exceeded answers 402 (`TestMonthlyBudgetReturns402`).
- `quota.ReserveTx` atomically places a pre-egress hold against settled spend plus active `quota_reservations`; `SettleAttempt` deducts the hold inside the same transaction. High-volume window queries read bounded `usage_window_rollups` (`RollupTotals`) plus active holds.
- Traffic with an unknown price does not raise spend. Show it as pending, never as zero cost.
