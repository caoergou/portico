import * as React from "react"

import { ModelBrandMark } from "@/components/brand-mark"
import { CapabilityMatrix } from "@/components/capability-matrix"
import { CopyName } from "@/components/copy-id"
import { StatusDot } from "@/components/status-dot"
import { localizedCopy, localizedList, useI18n } from "@/i18n"
import { keepInboxReturn } from "@/lib/inbox-return"
import { toDisplay, unitAmount } from "@/lib/currency"
import { inputOnly, listPrice, pricePair } from "@/lib/model-price"
import { usePortal } from "@/lib/portal"
import { dayName, dayOf, formatDuration, UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { completePrice, providerPrices } from "./validation"
import { speedLabels } from "../vendors/history"
import { failedOnly, recordsURL, type Activity, type ModelSelection } from "./activity-data"
import { amount, medianAmount, spend, tokens, type Directory, type Model, type Price, type Summary } from "./data"

export const disclosure = "cursor-pointer py-3 font-semibold"
export const count = (v?: number | null) => v?.toLocaleString("en-US", { maximumFractionDigits: 1 }) ?? "—"
const percent = (v?: number | null) => v == null ? "—" : count(v * 100) + "%"

export function Mark({ s }: { s: Summary }) {
  return <ModelBrandMark model={s} />
}

export function Features({ s }: { s: Summary }) {
  const { t } = useI18n()
  const inputs = s.modalities?.input
  const supports = (kind: string) => (inputs?.length ? inputs.includes(kind) : undefined)
  return (
    <CapabilityMatrix
      values={{
        tool_call: s.tool_call,
        reasoning: s.reasoning,
        image: supports("image"),
        audio: supports("audio"),
        pdf: supports("pdf"),
        structured_output: s.structured_output,
      }}
      labels={{
        tool_call: t("models.tool_call"),
        reasoning: t("models.reasoning"),
        image: t("models.image"),
        audio: t("models.audio"),
        pdf: t("models.pdf"),
        structured_output: t("models.structured_output"),
      }}
      unknownLabel={t("models.unknown")}
    />
  )
}

export function Rates({ price: p, type }: { price: Price | null; type?: string }) {
  const { t } = useI18n()
  return completePrice(p) ? pricePair(t, type, p.input, p.output, p.currency) : t("models.unpriced")
}

/** A price in the currency that the provider charges, to compare with its quotation.
 * Other prices are in the display currency. An amount stays beside its currency. */
export function ContractPrice({ price: p, type, cache }: { price: Price; type?: string; cache?: boolean }) {
  const { t } = useI18n()
  const one = (value?: number | null) => value != null && unitAmount(value) + " " + p.currency
  const [input, output, read, write] = [one(p.input), !inputOnly(type, p.output) && one(p.output), cache && one(p.cache_read), cache && one(p.cache_write)]
  const parts = [input && t("vendors.input") + " " + input, output && t("vendors.output") + " " + output,
    read && t("models.cacheHit", read), write && t("models.cacheCreation", write), t("models.perMillionTokens")].filter(Boolean)
  return <span data-contract-price={p.currency} className="tabular-nums">{parts.map((part, i) =>
    <React.Fragment key={i}>{i > 0 && " · "}<span className="whitespace-nowrap">{part}</span></React.Fragment>)}</span>
}

/** The price of a model at one provider. At one that charges official prices it is in the
 * currency that is charged; contract says so for a price from another source. */
export const AccountPrice = ({ price, type, contract }: { price: Price | null; type?: string; contract?: boolean }) =>
  completePrice(price) && (contract || price.official_pricing) ? <ContractPrice price={price} type={type} cache /> : <Rates price={price} type={type} />

/** Finish the contract calculation in the charged currency when the model
 * page shows prices in a different currency for comparison. */
export function DisplayPriceSource({ price, type }: { price: Price; type?: string }) {
  const { t } = useI18n()
  const source = <PriceSource price={price} />
  if (!price.official_pricing || !completePrice(price)) return source
  const [shown] = toDisplay(price.input, price.currency)
  if (shown === price.currency) return source
  const charge = inputOnly(type, price.output) ? unitAmount(price.input) : unitAmount(price.input) + " / " + unitAmount(price.output)
  return <>{source} = {charge} {price.currency} · {t("models.displayedIn", shown)}</>
}

/** A saved price on one line: the amounts, the source and the cache prices. */
export function SavedPrice({ price, type }: { price: Price | null; type?: string }) {
  const { t } = useI18n()
  const cache = price && cacheText(t, price)
  return <><Rates price={price} type={type} />{price && <> · <DisplayPriceSource price={price} type={type} /></>}{cache && <> · {cache}</>}</>
}

const sources = { rate_card: "models.source_rate_card", plan: "models.source_plan" } as const
type PricedFrom = Pick<Price, "read_at" | "base_model" | "cost_factor_bps" | "list" | "official_pricing"> & { source?: string }

/** Where a price comes from, and the factor of the account that it contains. cache names the cache prices of the maker as well. */
export function PriceSource({ price, unknown, cache }: { price: PricedFrom; unknown?: string; cache?: boolean }) {
  const { t } = useI18n()
  const source = useSource(price) || unknown || ""
  const terms = price.official_pricing
  if (terms) {
    const { input, output, cache_read, cache_write } = terms.list_price ?? {}
    // The price of the maker itself, so that the amounts can be checked.
    const list = [[input, output].filter(v => v != null).map(v => unitAmount(v!)).join(" / "),
      cache && cache_read != null && t("models.cacheHit", unitAmount(cache_read)), cache && cache_write != null && t("models.cacheCreation", unitAmount(cache_write))].filter(Boolean).join(" · ")
    const from = [list, terms.converted ? t("models.officialConverted", terms.from) : terms.from].filter(Boolean).join(" ")
    const factor = (price.cost_factor_bps ?? 0) / 10000
    return terms.from === terms.currency ? t("models.officialTermsOwn", source, from, factor) : t("models.officialTerms", source, from, factor, terms.rate_micros / 1e6)
  }
  return [source, price.cost_factor_bps != null && t("models.factorApplied", String(price.cost_factor_bps / 10000))].filter(Boolean).join(" · ")
}

function useSource(p: PricedFrom) {
  const { t, locale } = useI18n()
  const time = useTime()
  if (p.list) return listPrice(t, locale, p.list)
  if (p.source === "catalog") {
    // A catalog has a date and no hour, so its day is the same in every zone.
    const day = p.read_at ? dayOf(p.read_at, UTC) : ""
    return day ? t("models.source_catalog", dayName(day, time.today(), locale)) : t("models.source_catalog_undated")
  }
  if (p.source === "provider") {
    const day = p.read_at ? time.date(p.read_at) : ""
    return day ? t("models.source_provider", day) : t("models.source_provider_undated")
  }
  if (p.source === "base_model" && p.base_model) return t("models.source_base_model", p.base_model)
  return p.source && p.source in sources ? t(sources[p.source as keyof typeof sources]) : ""
}

/** The known cache prices. A missing one is left out, never shown as zero. */
export function cacheText(t: ReturnType<typeof useI18n>["t"], p: Price) {
  return [p.cache_read != null && t("models.cacheHit", amount(p.cache_read, p.currency, true)),
    p.cache_write != null && t("models.cacheCreation", amount(p.cache_write, p.currency, true))].filter(Boolean).join(" · ")
}

const effects = {
  refused: ["models.unpriced_refused", "models.markRefused"],
  skipped: ["models.unpriced_skipped", "models.markSkipped"],
  unknown_cost: ["models.unpriced_unknown_cost", "models.markUnknownCost"],
} as const

/** What follows from a missing price, as the gateway says: a sentence, or a few
 * words for a list. An effect that this page does not know is left out. */
export const unpricedEffect = (t: ReturnType<typeof useI18n>["t"], effect?: string, form: "sentence" | "mark" = "sentence") =>
  effect && effect in effects ? t(effects[effect as keyof typeof effects][form === "mark" ? 1 : 0]) : ""

/** A price that no spending limit can count, because its currency has no exchange rate. */
export function MissingRate({ currency, link }: { currency?: string | string[]; /** Where a rate is set, or true for the settings. */ link?: string | boolean }) {
  const { t, locale } = useI18n()
  const codes = Array.isArray(currency) ? currency : currency ? [currency] : []
  if (!codes.length) return null
  const message = codes.length === 1 ? t("models.noRate", codes[0]) : t("models.noRates", new Intl.ListFormat(locale).format(codes))
  return <p data-missing-rate={codes.join(" ")} className="text-xs text-warning">
    {message}{link && <> <a href={typeof link === "string" ? link : keepInboxReturn("/settings")} className="inline-flex items-center text-primary underline-offset-4 hover:underline max-md:flex max-md:min-h-11">{t("member.setRate")}</a></>}
  </p>
}

export function Fact({ label, children }: { label: string; children: React.ReactNode }) {
  return <dl><dt className="text-xs text-muted-foreground">{label}</dt><dd className="mt-1 font-semibold tabular-nums">{children}</dd></dl>
}

/** Limits, release date and off-peak terms of a model, in one line. */
export function ModelLine({ model: { s } }: { model: Model }) {
  const { t, locale } = useI18n()
  const parts = [s.context && t("models.contextShort", tokens(s.context)), s.max_output && t("models.maxOutShort", tokens(s.max_output)),
    s.release_date && t("models.released", s.release_date),
    s.off_peak && localizedCopy(locale, s.off_peak.label, s.off_peak.label_zh)].filter(Boolean)
  return parts.length ? <p className="text-xs text-muted-foreground tabular-nums">{parts.join(" · ")}</p> : null
}

export function ModelIntelligence({ s }: { s: Summary }) {
  const { t, locale } = useI18n()
  const desc = localizedCopy(locale, s.description, s.description_zh)
  const highlights = localizedList(locale, s.whats_new, s.whats_new_zh)
  const hasLifecycle = Boolean(s.retired || s.sunset_date || (s.retired && s.successor_model) || (s.deprecation_date && s.successor_model))
  if (!desc && !highlights.length && !hasLifecycle) return null

  const lifecycleParts: string[] = []
  if (s.retired) lifecycleParts.push(t("models.retiredNotice"))
  if (s.sunset_date) lifecycleParts.push(t("models.sunsetOn", s.sunset_date))
  if (s.successor_model && (s.retired || s.deprecation_date || s.sunset_date)) {
    lifecycleParts.push(t("models.recommendedSuccessor", s.successor_model))
  }

  return (
    <div className="space-y-1.5" data-testid="model-intelligence">
      {lifecycleParts.length > 0 && (
        <div className="text-xs text-warning">
          <StatusDot tone="warn" className="text-warning" label={lifecycleParts.join(" · ")} />
        </div>
      )}
      {desc && <p className="text-sm leading-relaxed text-muted-foreground">{desc}</p>}
      {highlights.length > 0 && (
        <p className="text-xs text-muted-foreground">
          <span className="font-medium text-foreground">{t("models.whatsNew")}</span>
          {s.compared_to ? ` (${t("models.comparedTo", s.compared_to)})` : ""}
          {" · "}
          {highlights.join(" · ")}
        </p>
      )}
    </div>
  )
}

export function FactsAdvanced({ model, d }: { model: Model; d: Directory }) {
  const { t } = useI18n()
  const visibility = usePortal<{ show_providers: boolean }>("/admin/api/settings/member-visibility")
  const { s } = model
  const client = d.model_clients[model.key]
  const protocols = client?.protocols ?? []
  const names = (ids: string[]) => ids.map((id) => d.protocols.find((p) => p.id === id)?.name ?? id)
    .join(t("models.formatSeparator"))
  const formats = [
    { label: t("models.nativeFormats"), ids: client?.native_protocols },
    { label: t("models.convertedFormats"), ids: client?.converted_protocols },
  ]
  const showProviders = visibility.data?.show_providers === true && s.providers.length > 0
  const disabledParams = s.wire_constraints?.disabled_params ?? []
  const stripThinkingSampling = Boolean(s.wire_constraints?.disable_sampling_when_reasoning)
  const hasWireHygiene = disabledParams.length > 0 || stripThinkingSampling
  const p = completePrice(s.price) ? s.price : null
  const offers = providerPrices(model.routes, d)
  const cached = (price: Price | null) => !!price && (price.cache_read != null || price.cache_write != null)
  const cache = (price: Price) => t("models.cacheSummary", amount(price.cache_read, price.currency, true), amount(price.cache_write, price.currency, true))
  const hasCache = cached(p) || offers.some((o) => cached(o.price))
  if (!showProviders && !protocols.length && !hasWireHygiene && !hasCache) return null
  return (
    <details className="border-t pt-3">
      <summary className="cursor-pointer py-1 text-xs font-medium text-muted-foreground hover:text-foreground">
        {t("models.advancedCall")}
      </summary>
      <div className="mt-3 space-y-3 text-xs">
        {hasCache && (
          <div className="space-y-1 tabular-nums" data-cache-prices="">
            <p className="font-medium text-muted-foreground">{t("models.cachePrices")} · {t("models.unit")}</p>
            {offers.length ? offers.map(({ id, name, price }) => (
              <p key={id}>{name} · {cached(price) ? cache(price!) : t("models.unknown")}</p>
            )) : <p>{cache(p!)}</p>}
          </div>
        )}
        {protocols.length > 0 && (
          <div className="space-y-1.5">
            <p className="font-medium text-muted-foreground">{t("models.client")}</p>
            {formats.some(({ ids }) => ids?.length) ? (
              <dl className="space-y-1">
                {formats.map(({ label, ids }) => ids?.length ? (
                  <div key={label} className="flex flex-wrap gap-x-3 gap-y-0.5">
                    <dt className="text-muted-foreground">{label}</dt>
                    <dd>{names(ids)}</dd>
                  </div>
                ) : null)}
              </dl>
            ) : <p>{names(protocols)}</p>}
            {client?.claude_code ? <p>{t("models.claudeNative")}</p>
              : client?.converted_protocols?.includes("anthropic") && <p>{t("models.claudeConverted")}</p>}
          </div>
        )}
        {hasWireHygiene && (
          <div className="space-y-1" data-testid="model-wire-hygiene">
            <p className="font-medium text-muted-foreground">{t("models.wireHygiene")}</p>
            {disabledParams.length > 0 && (
              <p className="text-muted-foreground">{t("models.wireDisabledParams", disabledParams.join(", "))}</p>
            )}
            {stripThinkingSampling && (
              <p className="text-muted-foreground">{t("models.wireThinkingSampling")}</p>
            )}
          </div>
        )}
        {showProviders && (
          <div className="space-y-1.5">
            <p className="font-medium text-muted-foreground">{t("models.qualified")}</p>
            <p className="text-muted-foreground">{t("models.restriction")}</p>
            <div className="flex flex-wrap gap-x-4 gap-y-1 max-md:gap-y-2">
              {s.providers.map((id) => id + "/" + model.key).map((name) => <CopyName key={name} name={name}><code className="min-w-0 select-all">{name}</code></CopyName>)}
            </div>
          </div>
        )}
      </div>
    </details>
  )
}

type FactProps = {
  activity: Activity
  selection: ModelSelection
  mixed?: boolean
}

export function Facts({ activity: a, selection, mixed }: FactProps) {
  const i18n = useI18n()
  const { t, locale } = i18n
  const speed = speedLabels(a, i18n)
  const link = (query: Record<string, string> = {}) => recordsURL(selection, a, query)
  const measured = (sample: string) => link({ sample })
  const hint = "flex min-h-6 items-center text-xs text-muted-foreground underline-offset-4 hover:underline max-sm:min-h-11"
  const main = "block min-w-0 space-y-1 underline-offset-4 hover:underline max-sm:min-h-11"
  const judged = a.successful + a.failed
  // Nothing in these says how the provider works, so the success rate leaves them out.
  const others = [["canceled", "models.activityCanceled"], ["unsent", "models.activityUnsent"], ["rejected", "models.activityRejected"], ["running", "models.activityRunning"]] as const
  return (
    <div className="space-y-3">
      {mixed && <p className="text-xs text-warning">{t("models.mixed")}</p>}
      <div className="grid grid-cols-2 gap-x-5 gap-y-3 tabular-nums md:grid-cols-3 xl:grid-cols-5">
        <div>
          <a href={link()} className={main}><Fact label={t("models.activityRequests")}>{count(a.requests)}</Fact></a>
          {others.map(([key, label]) => !!a[key] && <a key={key} href={link({ status: key === "running" ? "pending" : key })} className={hint}>{t(label, count(a[key]))}</a>)}
          {a.cached_input_share != null && <a href={measured("cache")} className={hint}>{t("models.activityCache", percent(a.cached_input_share), count(a.cache_input_reports))}</a>}
        </div>
        <div>
          <a href={link({ status: "answered" })} className={main}><Fact label={t("models.activitySuccess")}>{judged ? percent(a.successful / judged) : "—"}</Fact></a>
          {!!a.failed && <a href={link(failedOnly(selection))} className={hint}>{t("models.activityFailed", count(a.failed))}</a>}
          {!!a.failovers && <p className="text-xs text-muted-foreground">{a.failovers === 1 ? t("models.activityFailover") : t("models.activityFailovers", count(a.failovers))}</p>}
        </div>
        <div>
          <a href={Object.keys(a.cost).length ? measured("spend") : link()} className={main}><Fact label={t("usage.cost")}>{spend(a.cost)}</Fact></a>
          {!!a.pending_cost_rows && <a href={link({ cost: "unknown" })} className={hint}>{t("models.pending", count(a.pending_cost_rows))}</a>}
          {a.median_cost_microdollars != null && <a href={measured("median_cost")} className={hint}>
            {t("models.activityMedianCost", medianAmount(a.median_cost_microdollars / 1e6))}
          </a>}
        </div>
        {(speed.state !== "none" || a.requests === 0) && <>
          <a href={a.total_p50_ms == null ? link() : measured("total")} className={main}>
            <Fact label={t("models.activityTotal")}>{speed.total}</Fact>
            {a.total_p95_ms != null && <span className="text-xs text-muted-foreground">{t("models.activityP95", formatDuration(a.total_p95_ms, locale, t))}</span>}
          </a>
          <div className="min-w-0">
            <a href={a.speed_samples ? measured("streaming") : link()} className={main}>
              <dl data-speed={speed.state}>
                <dt className="text-xs text-muted-foreground">{t("models.activityFirst")}</dt>
                <dd className="mt-1 font-semibold tabular-nums">{speed.first}</dd>
                {speed.state === "known" && <dd className="text-xs text-muted-foreground">{t("models.streamSamples", count(a.speed_samples))}</dd>}
              </dl>
            </a>
            {(speed.output !== speed.first || speed.state === "none") && <a href={measured(speed.state === "known" ? "streaming" : "non_stream")} className={hint}>
              <dl><dt className="sr-only">{t("vendors.outputSpeed")}</dt><dd>{speed.output}</dd></dl>
            </a>}
          </div>
        </>}
      </div>
    </div>
  )
}
