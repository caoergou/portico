import * as React from "react"
import { Check, ListFilter } from "lucide-react"

import { Heading } from "@/components/heading"
import { Pager } from "@/components/portal"
import { callerText, ServiceAccountName } from "@/components/service-account"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { opensRow, plainClick } from "@/lib/rows"
import { useTime } from "@/lib/time-zone"
import { cn } from "@/lib/utils"
import { shortSessionId } from "../sessions/data"
import {
  BILLING_PAGE_SIZE,
  currencyEntries,
  formatExactMicros,
  formatFxRate,
  totalRequests,
  type BillingEntry,
  type BillingReport,
  type BillingTotals,
} from "./billing-data"
import { recordPath } from "./detail"
import { FundingLabel } from "./funding"

export const UNALLOCATED_VALUE = "__unallocated__"

export function stateLabelKey(state: string) {
  switch (state) {
    case "settled": return "billing.state.settled" as const
    case "zero": return "billing.state.zero" as const
    case "not_billed": return "billing.state.not_billed" as const
    case "unpriced": return "billing.state.unpriced" as const
    case "unpriced_search_fee": return "billing.state.unpriced_search_fee" as const
    case "pending": return "billing.state.pending" as const
    case "running": return "billing.state.running" as const
    default: return "status.unknown" as const
  }
}

function stateTone(state: string) {
  switch (state) {
    case "unpriced":
    case "unpriced_search_fee":
    case "pending":
    case "running":
      return "text-warning"
    case "not_billed":
    case "zero":
      return "text-muted-foreground"
    default:
      return "text-foreground"
  }
}

function CurrencyLines({ settled, empty }: { settled: Record<string, number>; empty: string }) {
  const entries = currencyEntries(settled)
  if (!entries.length) return <span className="text-muted-foreground">{empty}</span>
  return (
    <div className="space-y-0.5 tabular-nums">
      {entries.map(([cur, micros]) => (
        <div key={cur} data-currency={cur}>{formatExactMicros(micros, cur)}</div>
      ))}
    </div>
  )
}

function PlanEstimate({ totals }: { totals: BillingTotals }) {
  const { t } = useI18n()
  if (!totals.subscription_zero_requests) return null
  const text = currencyEntries(totals.subscription_estimate_micros ?? {})
    .map(([code, micros]) => formatExactMicros(micros, code)).join(" + ")
  return <div className="mt-0.5 text-xs font-medium text-primary wrap-anywhere" title={t("vendors.fundEstimateBasis")}>
    {t("vendors.fundSubscriptionTotal", text || t("vendors.fundEstimateMissing"))}
  </div>
}

type StateCountPart = { state: string; text: string }

/** The requests without a charge, in words: not billed and known zero outside subscription coverage. */
function noChargeItems({ requests, subscription_zero_requests = 0 }: BillingTotals, t: ReturnType<typeof useI18n>["t"], locale: string): StateCountPart[] {
  const { not_billed = 0, zero = 0 } = requests
  const parts = [
    ["not_billed", "billing.notBilled", not_billed],
    ["zero", "billing.zero", zero - subscription_zero_requests],
  ] as const
  return parts.filter(([, , n]) => n > 0).map(([state, key, n]) => ({ state, text: t(key, n.toLocaleString(locale)) }))
}

function noChargeParts(totals: BillingTotals, t: ReturnType<typeof useI18n>["t"], locale: string): string[] {
  return noChargeItems(totals, t, locale).map((p) => p.text)
}

/** The requests left out of the settled total, in words, one part for each state that has any. */
function outsideTotalItems({ requests }: BillingTotals, t: ReturnType<typeof useI18n>["t"], locale: string): StateCountPart[] {
  const { unpriced = 0, pending = 0, running = 0 } = requests
  const parts = [
    ["unpriced", "billing.unpriced", unpriced],
    ["pending", "billing.pending", pending],
    ["running", "billing.running", running],
  ] as const
  return parts.filter(([, , n]) => n > 0).map(([state, key, n]) => ({ state, text: t(key, n.toLocaleString(locale)) }))
}

function outsideTotalParts(totals: BillingTotals, t: ReturnType<typeof useI18n>["t"], locale: string): string[] {
  return outsideTotalItems(totals, t, locale).map((p) => p.text)
}

function SummaryStateToggle({
  state,
  active,
  onSelect,
  children,
}: {
  state: string
  active: boolean
  onSelect?: (next: string) => void
  children: React.ReactNode
}) {
  const { t } = useI18n()
  return (
    <button
      type="button"
      data-billing-state={state}
      aria-pressed={active}
      aria-label={t("billing.filterState", t(stateLabelKey(state)))}
      onClick={() => onSelect?.(active ? "" : state)}
      className={cn(
        "cursor-pointer rounded-sm underline-offset-2 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
        active && "font-semibold underline",
      )}
    >
      {children}
    </button>
  )
}

function SummaryPartLine({
  labelKey,
  items,
  billingState,
  onSelectState,
  testId,
  className,
}: {
  labelKey: "billing.noCharge" | "billing.notInTotal"
  items: StateCountPart[]
  billingState: string
  onSelectState?: (next: string) => void
  testId: string
  className: string
}) {
  const { t } = useI18n()
  const [before, after = ""] = t(labelKey, "\0").split("\0")
  return (
    <p className={className} data-testid={testId}>
      {before}
      {items.map((item, idx) => (
        <React.Fragment key={item.state}>
          {idx > 0 && " · "}
          <SummaryStateToggle state={item.state} active={billingState === item.state} onSelect={onSelectState}>
            {item.text}
          </SummaryStateToggle>
        </React.Fragment>
      ))}
      {after}
    </p>
  )
}

export function BillingSummary({
  data,
  billingState = "",
  onSelectState,
}: {
  data: BillingReport
  billingState?: string
  onSelectState?: (next: string) => void
}) {
  const { t, locale } = useI18n()
  const { unpriced_search_fee: searchFee = 0 } = data.totals.requests
  const noCharge = noChargeItems(data.totals, t, locale)
  const outside = outsideTotalItems(data.totals, t, locale)
  return (
    <section className="rounded-lg border bg-card px-4 py-3.5 tabular-nums" data-testid="billing-summary">
      <p className="text-xs text-muted-foreground">{t("billing.settledTitle")}</p>
      <div className="mt-1 text-lg font-semibold" data-testid="billing-stat-settled">
        <CurrencyLines settled={data.totals.settled_micros} empty={t("billing.noSettled")} />
      </div>
      <PlanEstimate totals={data.totals} />
      <p className="mt-0.5 text-xs text-muted-foreground">
        {data.count === 1 ? t("billing.requestsOne") : t("billing.requestsTotal", data.count.toLocaleString(locale))}
      </p>
      {noCharge.length > 0 && (
        <SummaryPartLine
          labelKey="billing.noCharge"
          items={noCharge}
          billingState={billingState}
          onSelectState={onSelectState}
          testId="billing-no-charge"
          className="mt-1.5 text-xs text-muted-foreground"
        />
      )}
      {/* Their token amount is settled and in the total. Only the fee is missing. */}
      {searchFee > 0 && (
        <p className="mt-1.5 text-xs text-warning" data-testid="billing-search-fee">
          <SummaryStateToggle state="unpriced_search_fee" active={billingState === "unpriced_search_fee"} onSelect={onSelectState}>
            {searchFee === 1 ? t("billing.searchFeeOne") : t("billing.searchFeeTotal", searchFee.toLocaleString(locale))}
          </SummaryStateToggle>
        </p>
      )}
      {outside.length > 0 && (
        <SummaryPartLine
          labelKey="billing.notInTotal"
          items={outside}
          billingState={billingState}
          onSelectState={onSelectState}
          testId="billing-not-in-total"
          className="mt-1.5 text-xs text-warning"
        />
      )}
    </section>
  )
}

/** A service account by name. The list of names can be older than the account, so one that is
 * missing from it is shown by its ID, and never as deleted. */
function ServiceCaller({ id, name }: { id: string; name?: string }) {
  const { t } = useI18n()
  return name ? <ServiceAccountName id={id} account={{ name }} stacked />
    : <span>{callerText({ user: id, service_account: {} }, undefined, t)}</span>
}

export function BillingGroupsTable({
  rows,
  teamValue,
  displayGroup,
  onSelectGroup,
}: {
  rows: readonly [string, BillingTotals][]
  teamValue: string
  displayGroup: (id: string) => string
  onSelectGroup: (next: string) => void
}) {
  const { t, locale } = useI18n()
  return (
    <section className="space-y-2" data-testid="billing-groups-section">
      <Heading level={2}>{t("billing.byGroup")}</Heading>
      {/* Every column wraps, so nothing has to scroll here, and a focus ring at the edge is not cut. */}
      <div className="@container *:overflow-visible">
        <Table className="tabular-nums @max-4xl:block" data-testid="billing-groups-table">
          <TableHeader className="@max-4xl:sr-only">
            <TableRow>
              <TableHead>{t("billing.colGroup")}</TableHead>
              <TableHead className="text-right">{t("billing.colSettled")}</TableHead>
              <TableHead className="text-right">{t("billing.colRequests")}</TableHead>
              <TableHead>{t("billing.colBreakdown")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className="@max-4xl:block">
            {rows.map(([groupId, totalsRow]) => {
              const label = displayGroup(groupId)
              const isSelected = groupId === "" ? teamValue === UNALLOCATED_VALUE : teamValue === groupId
              const reqCount = totalRequests(totalsRow)
              const breakdown = [...noChargeParts(totalsRow, t, locale), ...outsideTotalParts(totalsRow, t, locale)]
              const searchFee = totalsRow.requests.unpriced_search_fee ?? 0
              if (searchFee > 0) breakdown.push(t("billing.searchFee", searchFee.toLocaleString(locale)))
              const toggle = () => onSelectGroup(isSelected ? "" : (groupId || UNALLOCATED_VALUE))
              return (
                <TableRow
                  key={groupId || UNALLOCATED_VALUE}
                  data-billing-group={groupId || UNALLOCATED_VALUE}
                  data-state={isSelected ? "selected" : undefined}
                  onClick={(e) => { if (opensRow(e)) toggle() }}
                  className={cn(
                    "cursor-pointer *:align-top *:whitespace-normal hover:bg-muted/60 @max-4xl:flex @max-4xl:flex-wrap @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-x-4 @max-4xl:gap-y-1 @max-4xl:py-2.5",
                    isSelected && "bg-primary/10 hover:bg-primary/10",
                  )}
                >
                  <TableCell className="@max-4xl:w-full @max-4xl:p-0">
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      aria-pressed={isSelected}
                      aria-label={t("billing.filterGroup", label)}
                      className="-mx-2 h-auto justify-start gap-1.5 px-2 py-0.5 text-left font-semibold whitespace-normal text-foreground @max-4xl:mx-0 @max-4xl:p-0"
                      onClick={toggle}
                    >
                      {isSelected ? <Check aria-hidden className="text-primary" /> : <ListFilter aria-hidden className="text-muted-foreground" />}
                      <span>{label}</span>
                    </Button>
                  </TableCell>
                  <TableCell className="text-right font-semibold @max-4xl:flex @max-4xl:w-full @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-4 @max-4xl:p-0">
                    <span className="shrink-0 text-xs font-normal text-muted-foreground @4xl:hidden">{t("billing.colSettled")}</span>
                    <div className="min-w-0">
                      <CurrencyLines settled={totalsRow.settled_micros} empty="—" />
                      <PlanEstimate totals={totalsRow} />
                    </div>
                  </TableCell>
                  <TableCell className="text-right @max-4xl:flex @max-4xl:w-full @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-4 @max-4xl:p-0 @max-4xl:text-xs">
                    <span className="shrink-0 text-muted-foreground @4xl:hidden">{t("billing.colRequests")}</span>
                    <span>{reqCount.toLocaleString(locale)}</span>
                  </TableCell>
                  <TableCell className={cn("@max-4xl:flex @max-4xl:w-full @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-4 @max-4xl:p-0 @max-4xl:text-xs", !breakdown.length && "@max-4xl:hidden")}>
                    <span className="shrink-0 text-muted-foreground @4xl:hidden">{t("billing.colBreakdown")}</span>
                    {breakdown.length > 0 ? (
                      <span className="text-xs text-muted-foreground @max-4xl:text-right">
                        {breakdown.map((part, idx) => (
                          <React.Fragment key={part}>
                            {idx > 0 && " · "}
                            <span className="whitespace-nowrap">{part}</span>
                          </React.Fragment>
                        ))}
                      </span>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
    </section>
  )
}

export function BillingRequestsTable({
  requests,
  count,
  page,
  names,
  services,
  displayGroup,
  onFilterTask,
  onOpenRequest,
  onPage,
}: {
  requests: readonly BillingEntry[]
  count: number
  page: number
  names: Map<string, string>
  services: ReadonlyMap<string, string>
  displayGroup: (id: string) => string
  onFilterTask: (runId: string) => void
  onOpenRequest: (requestId: string) => void
  onPage: (next: number) => void
}) {
  const { t, locale } = useI18n()
  const time = useTime()
  const listRef = React.useRef<HTMLDivElement>(null)
  const showsEstimate = requests.some(r => r.funding?.mode === "subscription_quota" && r.state === "zero")
  const amountLabel = t(showsEstimate ? "billing.colPlanAmount" : "billing.colAmount")

  return (
    <section ref={listRef} className="space-y-2" data-testid="billing-requests-section">
      <Heading level={2}>{t("billing.requestsCount", count.toLocaleString(locale))}</Heading>
      {/* Every column wraps, so nothing has to scroll here, and a focus ring at the edge is not cut. */}
      <div className="@container *:overflow-visible">
        <Table className="tabular-nums @max-4xl:block" data-testid="billing-requests-table">
          <TableHeader className="@max-4xl:sr-only">
            <TableRow>
              <TableHead>{t("traces.started", time.zoneNames(requests.map((r) => r.started_at)))}</TableHead>
              <TableHead>{t("billing.colCaller")}</TableHead>
              <TableHead>{t("billing.colGroup")}</TableHead>
              <TableHead>{t("billing.colTask")}</TableHead>
              <TableHead>{t("billing.colState")}</TableHead>
              <TableHead className="text-right">{amountLabel}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className="@max-4xl:block">
            {requests.map((r) => {
              const caller = r.principal_kind === "service"
                ? <ServiceCaller id={r.user_id} name={services.get(r.user_id)} />
                : <span>{names.get(r.user_id) || r.user_id}</span>
              const plan = r.funding?.mode === "subscription_quota" && r.state === "zero"
              const estimate = currencyEntries(r.subscription_estimate_micros ?? {})[0]
              const hasAmount = r.cost_micros !== undefined && !!r.currency
              const converted = hasAmount && r.native_cost_micros !== undefined && !!r.native_currency
                && (r.native_currency !== r.currency || (r.fx_rate_bps !== undefined && r.fx_rate_bps !== 10000))
              const flags = [
                r.admin_test && t("billing.flagTest"),
                r.quota_exempt && t("billing.flagExempt"),
              ].filter(Boolean) as string[]
              const stackedRow = "@max-4xl:flex @max-4xl:w-full @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-4 @max-4xl:p-0 @max-4xl:text-xs"
              return (
                <TableRow
                  key={r.request_id}
                  data-billing-request={r.request_id}
                  className="*:align-top *:whitespace-normal @max-4xl:flex @max-4xl:flex-wrap @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-x-4 @max-4xl:gap-y-1 @max-4xl:py-2.5"
                  onClick={(e) => { if (opensRow(e)) onOpenRequest(r.request_id) }}
                >
                  <TableCell className="text-muted-foreground @max-4xl:order-2 @max-4xl:p-0 @max-4xl:text-xs">
                    <Button
                      asChild
                      variant="link"
                      className="h-auto justify-start p-0 text-left font-normal whitespace-normal text-foreground"
                    >
                      <a
                        href={recordPath(r.request_id)}
                        data-row-main=""
                        data-row-title=""
                        data-request-id={r.request_id}
                        aria-haspopup="dialog"
                        onClick={(e) => {
                          if (!plainClick(e)) return
                          e.preventDefault()
                          onOpenRequest(r.request_id)
                        }}
                      >
                        <Time form="list" value={r.started_at} />
                      </a>
                    </Button>
                  </TableCell>
                  <TableCell className="@max-4xl:order-1 @max-4xl:p-0 @max-4xl:font-semibold">{caller}</TableCell>
                  <TableCell className={cn(stackedRow, "@max-4xl:order-3")}>
                    <span className="text-muted-foreground @4xl:hidden">{t("billing.colGroup")}</span>
                    <span>{displayGroup(r.team_id)}</span>
                  </TableCell>
                  <TableCell className={cn(stackedRow, "@max-4xl:order-4", !r.run_id && "@max-4xl:hidden")}>
                    <span className="text-muted-foreground @4xl:hidden">{t("billing.colTask")}</span>
                    {r.run_id ? (
                      <Button
                        type="button"
                        variant="link"
                        title={r.run_id}
                        aria-label={t("billing.filterTask", shortSessionId(r.run_id))}
                        className="h-auto p-0 font-mono text-xs text-primary"
                        onClick={() => onFilterTask(r.run_id!)}
                      >
                        {shortSessionId(r.run_id)}
                      </Button>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                  <TableCell className={cn(stackedRow, "@max-4xl:order-5")}>
                    <span className="text-muted-foreground @4xl:hidden">{t("billing.colState")}</span>
                    <div className="@max-4xl:text-right">
                      {r.funding && <FundingLabel source={r.funding} />}
                      {!plan && <div className={stateTone(r.state)}>{t(stateLabelKey(r.state))}</div>}
                      {flags.length > 0 && (
                        <div className="text-xs text-muted-foreground">{flags.join(" · ")}</div>
                      )}
                    </div>
                  </TableCell>
                  <TableCell className={cn("text-right", stackedRow, "@max-4xl:order-6")}>
                    <span className="text-muted-foreground @4xl:hidden">{amountLabel}</span>
                    {hasAmount ? (
                      <div className="text-right">
                        {plan ? <>
                          <div className="font-semibold" title={t("vendors.fundEstimateBasis")}>
                            {estimate ? t("vendors.fundEstimated", formatExactMicros(estimate[1], estimate[0])) : t("vendors.fundEstimateMissing")}
                          </div>
                          <div className="text-xs text-muted-foreground">{t("vendors.fundSettled", formatExactMicros(r.cost_micros!, r.currency!))}</div>
                        </> : <div className="font-semibold">{formatExactMicros(r.cost_micros!, r.currency!)}</div>}
                        {converted && (
                          <div className="text-xs text-muted-foreground" data-testid={`native-cost-${r.request_id}`}>
                            {t("billing.nativeConversion", formatExactMicros(r.native_cost_micros!, r.native_currency!), formatFxRate(r.fx_rate_bps ?? 10000))}
                          </div>
                        )}
                      </div>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
      <Pager
        page={page}
        total={count}
        size={BILLING_PAGE_SIZE}
        onPage={(value) => {
          onPage(value)
          listRef.current?.scrollIntoView()
        }}
      />
    </section>
  )
}
