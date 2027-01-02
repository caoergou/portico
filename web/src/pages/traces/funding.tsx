import { useState } from "react"
import { ChevronDown, Gauge, Ticket } from "lucide-react"
import { Badge } from "@/components/ui/badge"
import { useI18n } from "@/i18n"
import { tokenCounts } from "../usage/data"
import { Button } from "@/components/ui/button"
import { estimatedCharges } from "@/lib/charge"
import { estimateAmount, unitMoney } from "@/lib/currency"
import { queryModelFilter, type Funding, type FundingTotal, type Trace } from "./data"

type T = ReturnType<typeof useI18n>["t"]

export function fundingName(source: Funding, t: T) {
  switch (source.mode) {
    case "subscription_quota":
      return [source.label || t("vendors.fundSubscription"), source.subscription_id?.slice(4, 12)].filter(Boolean).join(" · ")
    case "free_pool": return t("vendors.fundFree")
    case "paygo": return t("vendors.fundPaygo")
    case "mixed": return t("vendors.fundMixed")
    case "unsent": return t("vendors.fundUnsent")
    default: return t("vendors.fundUnknown")
  }
}

export function FundingLabel({ source, names }: { source: Funding; names?: string }) {
  const { t } = useI18n()
  const subscription = source.mode === "subscription_quota"
  if (!subscription && source.mode !== "paygo") return <>{fundingName(source, t)}{names && <> · {names}</>}</>
  return <span className="inline-flex max-w-full flex-wrap items-center gap-x-2 gap-y-1 align-middle">
    {subscription
      ? <Badge variant="secondary" className="bg-primary/10 text-primary"><Ticket aria-hidden />{t("vendors.fundSubscription")}</Badge>
      : <Badge variant="outline"><Gauge aria-hidden />{t("vendors.fundPaygo")}</Badge>}
    {subscription && <span className="min-w-0 wrap-anywhere">{fundingName(source, t)}</span>}
  </span>
}

export function equivalentText(source: Funding, t: T) {
  if (source.mode !== "subscription_quota" || !source.metered_equivalent) return ""
  const amount = estimateAmount(source.metered_equivalent)
  return amount ? t("vendors.fundEquivalent", amount) : ""
}

export function fundingPath(user: string, id: string, search = globalThis.location?.search) {
  const origin = new URLSearchParams(search)
  const query = new URLSearchParams({ user, subscription: id })
  const model = queryModelFilter(origin)
  if (model) query.set("model", model)
  for (const key of ["from", "to", "range", "since", "until", "origin"]) {
    const value = origin.get(key)
    if (value) query.set(key, value)
  }
  if (!query.has("from") && !query.has("to") && !query.has("range")) query.set("range", "all")
  return "/traces?" + query
}

export function subscriptionLabels(row: Pick<Trace, "funding" | "attempts">, t: T) {
  if (row.funding?.mode !== "mixed") return ""
  const labels = new Set<string>()
  for (const a of row.attempts ?? []) {
    if (a.failure_stage === "not_sent" || !a.funding) continue
    const text = fundingName(a.funding, t)
    labels.add(a.funding.subscription_id ? t("vendors.fundSubscription") + " · " + text : text)
  }
  return [...labels].join(", ")
}

const otherColor = "text-chart-other"
const colors = ["text-chart-1", "text-chart-3", "text-chart-4", "text-chart-2", otherColor]

function SourceRing({ slices, total }: { slices: number[]; total: number }) {
  const { t, locale } = useI18n()
  // Work in whole requests so even very small segments start at the exact count.
  const offsets = slices.map((_, i) => slices.slice(0, i).reduce((sum, n) => sum + n, 0))
  return <div aria-hidden className="relative grid size-20 shrink-0 place-items-center @2xl:mx-3 @2xl:size-24">
    <svg viewBox="0 0 100 100" className="absolute inset-0 size-full -rotate-90" fill="none">
      {slices.map((calls, i) => <circle key={i} cx="50" cy="50" r="42" strokeWidth="14"
        className={colors[i]} stroke="currentColor"
        pathLength={total} strokeDasharray={calls + " " + (total - calls)} strokeDashoffset={-offsets[i]} />)}
      {offsets.map((start, i) => Math.min(slices[i], slices.at(i - 1)!) / total > 0.02 &&
        <path key={i} d="M84 50h16" transform={"rotate(" + (360 * start / total) + " 50 50)"} className="stroke-background" strokeWidth="2" />)}
    </svg>
    <div className="text-center tabular-nums">
      <div className={total < 1000 ? "text-base leading-5 font-semibold" : "text-xs font-semibold"}>{total.toLocaleString(locale, { notation: "compact", maximumFractionDigits: 1 })}</div>
      <div className="text-xs text-muted-foreground">{t("vendors.fundRequests")}</div>
    </div>
  </div>
}

function settlement(item: FundingTotal) {
  return Object.entries(item.cost ?? {}).filter(([, amount]) => item.mode !== "subscription_quota" || amount !== 0)
}

export function FundingSummary({ items, matched, monthly, selected, subscription, subscriptionEstimate, select }: {
  monthly?: boolean; subscriptionEstimate?: Record<string, number>
  items: FundingTotal[]; matched?: number; selected: string; subscription?: string; select: (id: string, clear?: boolean) => void
}) {
  const { t, locale } = useI18n()
  const [expanded, setExpanded] = useState(false)
  const sent = items.filter(item => item.mode !== "unsent" && item.calls > 0)
  if (!selected && !subscription && !(monthly && sent.length) &&
    !sent.some(s => s.mode === "subscription_quota" || s.mode === "mixed" || s.mode === "unknown")) return null
  const total = sent.reduce((sum, row) => sum + row.calls, 0)
  const number = (value?: number | null) => value == null ? "—" : value.toLocaleString(locale)
  // The API ranks sources by requests. Fold only when at least two would be grouped.
  const limit = sent.length > colors.length ? colors.length - 1 : colors.length
  const visible = sent.slice(0, limit)
  const more = sent.slice(limit)
  const slices = visible.map(item => item.calls)
  const otherCalls = more.reduce((sum, item) => sum + item.calls, 0)
  if (otherCalls) slices.push(otherCalls)
  const chart = slices.length > 1
  const hasSettlement = sent.some(item => settlement(item).length > 0)
  const plans = sent.filter(item => item.mode === "subscription_quota")
  const hasDetails = chart && (plans.length > 0 || hasSettlement || sent.some(item => Object.keys(item.quantities ?? {}).length))
  const share = (calls: number) => {
    const ratio = calls / total
    if (ratio < 0.001) return "<0.1%"
    if (ratio > 0.999 && ratio < 1) return ">99.9%"
    return ratio.toLocaleString(locale, { style: "percent", maximumFractionDigits: 1 })
  }
  const list = (sources: FundingTotal[], grouped = false) => sources.map((item, i) => {
    const id = item.subscription_id ?? item.mode
    const { input, output } = tokenCounts(Object.entries(item.quantities ?? {}).map(([dim, quantity]) => ({ dim, quantity })))
    const cost = settlement(item).map(([currency, amount]) => unitMoney(amount, currency))
    const quantities = input != null || output != null ? t("vendors.fundUnits", number(input), number(output)) : ""
    const estimate = item.mode === "subscription_quota" && !cost.length && !item.pending_cost_rows && item.subscription_estimate
    const equivalent = equivalentText(item, t)
    const amounts = [
      ...cost.map(value => t("vendors.fundSettled", value)),
      estimatedCharges(item.estimated_requests, t),
      estimate ? t("vendors.fundEstimated", estimateAmount(estimate)) : equivalent ? t("vendors.fundEstimate", equivalent)
        : item.mode === "subscription_quota" && !cost.length && !item.pending_cost_rows && t("vendors.fundEstimateMissing"),
      item.pending_cost_rows ? t("vendors.fundPending", item.pending_cost_rows) : "",
    ].filter(Boolean).join(" · ")
    const hideDetails = hasDetails && !expanded && !item.pending_cost_rows && !item.estimated_requests
    return <Button key={id} type="button" variant="ghost" aria-pressed={selected === id}
      onClick={() => select(selected === id ? "" : id)}
      className="grid h-auto min-h-11 w-full grid-cols-12 gap-1 px-1 py-1 text-start @2xl:gap-x-2 @2xl:px-2 whitespace-normal aria-pressed:bg-muted">
      <span className="col-span-9 flex min-w-0 items-center gap-1.5 wrap-anywhere @max-2xl:text-xs @2xl:col-span-5 @2xl:gap-2">
        {chart && <span aria-hidden className={"size-2.5 shrink-0 rounded-full bg-current " + (grouped ? otherColor : colors[i])} />}
        <FundingLabel source={item} />
      </span>
      <span className="col-span-3 flex flex-wrap items-end justify-end gap-x-2 wrap-anywhere text-xs tabular-nums @max-2xl:flex-col">
        <span className="text-primary underline underline-offset-2">
          <span aria-hidden className="@2xl:hidden">{t("vendors.fundShort", number(item.calls))}</span>
          <span className="@max-2xl:sr-only">{item.calls === 1 ? t("vendors.fundCall") : t("vendors.fundCalls", number(item.calls))}</span>
        </span>
        {chart && <span className="whitespace-nowrap text-muted-foreground">{share(item.calls)}</span>}
      </span>
      {(quantities || amounts) && <span title={estimate ? t("vendors.fundEstimateBasis") : cost.length ? t("vendors.fundPrecision") : undefined}
        className={"col-span-full wrap-anywhere text-xs font-normal text-muted-foreground tabular-nums @2xl:col-span-4 @2xl:text-end" + (hideDetails ? " @max-2xl:hidden" : "")}>
        {quantities}{quantities && amounts && <span className="@max-2xl:hidden"> · </span>}
        {amounts && <span className="@max-2xl:block">{amounts}</span>}
      </span>}
    </Button>
  })
  return <section aria-label={t("vendors.fundSource")} className="@container mb-3 min-w-0 rounded-lg border p-2 text-foreground">
    <div className="flex flex-wrap items-center gap-1 px-1 text-sm font-medium @2xl:gap-2 @2xl:px-2">
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 @max-2xl:flex-1">
        <span>{t(monthly ? "vendors.fundMonth" : "vendors.fundSource")}</span>
        {matched != null && total > 0 && matched > total && <span className="text-xs font-normal text-muted-foreground">{t("vendors.fundScope")}</span>}
      </div>
      {subscriptionEstimate && chart && plans.length > 0 && <span className="order-last w-full text-xs tabular-nums wrap-anywhere @2xl:order-none @2xl:ms-auto @2xl:w-auto"
        title={t("vendors.fundEstimateBasis")}>{t("vendors.fundSubscriptionTotal", estimateAmount(subscriptionEstimate))}</span>}
      {total > 0 && <span className={chart && total < 1000 ? "sr-only" : "text-xs text-muted-foreground"}>{t("vendors.fundIncluded", number(total))}</span>}
      {subscription && <span className="text-xs text-muted-foreground">{subscription.slice(4, 12)}</span>}
      {hasDetails && <Button variant="ghost" type="button" size="sm" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}
        className="ms-auto px-1 text-xs text-muted-foreground @2xl:hidden">
        {t("vendors.fundDetails")}<ChevronDown aria-hidden className={expanded ? "rotate-180" : ""} />
      </Button>}
      {(selected || subscription) && <Button type="button" variant="link" className="ms-auto" onClick={() => select("", true)}>{t("vendors.fundClear")}</Button>}
    </div>
    <div className="flex items-center gap-1 @2xl:gap-3">
      {chart && <SourceRing slices={slices} total={total} />}
      <div className="min-w-0 flex-1">
        {list(visible)}
        {!!more.length && <details>
          <summary className="min-h-11 cursor-pointer px-2 py-3 text-xs font-medium">
            <span aria-hidden className={"me-2 inline-block size-2.5 rounded-full bg-current " + otherColor} />
            {t("vendors.fundOther", number(more.length))} · {t("vendors.fundCalls", number(otherCalls))} · {share(otherCalls)}
          </summary>
          {list(more, true)}
        </details>}
      </div>
    </div>
    {hasSettlement && (!chart || expanded) &&
      <p className="px-2 pt-2 text-xs text-muted-foreground @2xl:hidden">{t("vendors.fundPrecision")}</p>}
  </section>
}

// References establish which resources were available at dispatch.
// Only a request receipt could establish which of them was debited.
const reasons = [
  "reused",
  "miss_new",
  "miss_expired",
  "released_cooldown",
  "released_disabled",
  "released_revoked",
  "released_revision",
  "released_missing",
  "released_higher_tier",
  "released_preflight",
  "skipped_pin",
  "skipped_disabled_model",
  "no_session_key",
] as const

export function FundingEvidence({ source }: { source: Funding }) {
  const { t } = useI18n()
  if (!source.subscription_id || !source.approval_revision) return null
  const reason = reasons.find(value => value === source.route_reason)
  const facts = [
    [t("vendors.fundReason"), reason && t(`vendors.route${reason}`)],
    [t("vendors.fundSubscription"), source.subscription_id],
    [t("vendors.fundAccount"), source.account_ref],
    [t("vendors.fundProject"), source.project_ref],
    [t("vendors.fundAllowances"), source.allowance_refs?.join(" · ")],
    [t("vendors.fundRevision"), String(source.approval_revision)],
  ]
  return <details className="text-xs">
    <summary className="w-fit cursor-pointer py-2 text-primary hover:underline">{t("vendors.fundReferences")}</summary>
    {!source.account_ref && <p>{t("vendors.fundLocal")}</p>}
    <dl className="space-y-1">
      {facts.map(([label, value]) => value && <div key={label}>
        <dt className="text-muted-foreground">{label}</dt>
        <dd className="font-mono select-all wrap-anywhere">{value}</dd>
      </div>)}
    </dl>
  </details>
}
