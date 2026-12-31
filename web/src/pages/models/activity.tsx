import * as React from "react"

import { ListFilters } from "@/components/filters"
import { Heading } from "@/components/heading"
import { PeriodMenu } from "@/components/period-menu"
import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { callerText } from "@/components/service-account"
import { Toggle } from "@/components/ui/toggle"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { useTime } from "@/lib/time-zone"
import { causeKey, confirmedUSD, LINK } from "../overview/overview-data"
import { TraceSheet } from "../traces/detail"
import { Results } from "../traces/results"
import { activityNames, activityPeriod, activityURL, failedOnly, periodDays, recordsURL, validActivity, type Activity, type ModelSelection } from "./activity-data"
import { navigate } from "./changes"
import { spend } from "./data"
import { count, Facts } from "./facts"

type Report = { activity: Activity; selection: ModelSelection }

export function Trend({ activity: a, selection }: Report) {
  const { t } = useI18n()
  const time = useTime()
  const [mode, setMode] = React.useState("requests")
  const cost = mode === "cost"
  const bins = a.buckets.map(b => ({ ...b, value: cost ? confirmedUSD(b.cost, b.pending_cost_rows) : b.calls }))
  const peak = Math.max(...bins.map(b => b.value ?? 0)) || 1
  return <figure className="space-y-2 text-xs tabular-nums">
    <figcaption className="flex flex-wrap items-center justify-between gap-2">
      <span>{t(bins.length === 24 ? "models.activityHourly" : "models.activityDaily")} · {time.zoneNames([a.from, a.to])}
        {!cost && !!a.failed && <> · <span className="text-destructive">{t("models.activityFailed", count(a.failed))}</span></>}
      </span>
      <ToggleGroup type="single" value={mode} onValueChange={v => v && setMode(v)} aria-label={t("models.activityChart")}>
        <ToggleGroupItem value="requests">{t("models.activityRequests")}</ToggleGroupItem>
        <ToggleGroupItem value="cost">{t("usage.cost")}</ToggleGroupItem>
      </ToggleGroup>
    </figcaption>
    {/* On a phone the bars scroll, from the latest one on, and their dates with them. */}
    <div className="-mx-1 flex flex-row-reverse overflow-x-auto p-1">
      <div className="w-full space-y-2 max-sm:w-max max-sm:min-w-full max-sm:shrink-0">
        <div className="flex gap-1 border-b max-sm:gap-0.5">{bins.map(b => {
          const range = `${time.axis(Date.parse(b.time))} – ${time.axis(Date.parse(b.end))}`
          const label = cost ? [spend(b.cost), b.pending_cost_rows && t("models.pending", count(b.pending_cost_rows))].filter(Boolean).join(" · ")
            : t("models.activityBar", count(b.calls), count(b.failed))
          const failed = cost ? 0 : b.failed
          const value = b.value
          return <Tooltip key={b.time}>
            <TooltipTrigger asChild>
              <a className="flex h-20 min-w-0 grow items-end justify-center rounded-xs outline-hidden hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring max-sm:w-11 max-sm:shrink-0"
                aria-label={range + " · " + label} href={recordsURL(selection, { from: b.time, to: b.end })}>
                {value == null ? "—" : <svg aria-hidden preserveAspectRatio="none" viewBox={`0 0 10 ${peak}`} className="h-full w-full max-w-16">
                  <rect y={peak - value} width="10" height={value - failed} className="fill-primary" />
                  <rect y={peak - failed} width="10" height={failed} className="fill-destructive" />
                </svg>}
              </a>
            </TooltipTrigger>
            <TooltipContent><span>{range} · {label}</span></TooltipContent>
          </Tooltip>
        })}</div>
        <p className="flex justify-between gap-2 text-muted-foreground">
          <span>{time.axis(Date.parse(a.from))}</span>
          <span>{time.axis(Date.parse(a.to))}</span>
        </p>
      </div>
    </div>
  </figure>
}

const row = "flex min-h-8 items-center justify-between gap-3 py-1 wrap-anywhere tabular-nums underline-offset-4 hover:underline max-md:min-h-11"

function Breakdown({ activity: a, selection, names }: Report & { names: Map<string, string> }) {
  const { t } = useI18n()
  return <div className="grid gap-5 md:grid-cols-2">
    {!!a.causes.length && <section>
      <Heading level={3}>{t("models.activityFailures")}</Heading>
      {a.causes.map(c => <a key={c.cause} className={row} href={recordsURL(selection, a, { ...failedOnly(selection), cause: c.cause })}>
        <span>{t(causeKey(c.cause, true))}</span><span>{count(c.requests)}</span>
      </a>)}
    </section>}
    {!!a.members.length && <section>
      <Heading level={3}>{t("models.activityMembers")}</Heading>
      {a.members.map(m => <a key={m.user} className={row} href={recordsURL(selection, a, { user: m.user })}>
        <span>{callerText(m, names, t)}</span>
        <span className="shrink-0 text-right">{count(m.requests)} · {spend(m.cost)}
          {!!m.pending_cost_rows && <span className="block text-xs text-muted-foreground">{t("models.pending", count(m.pending_cost_rows))}</span>}
        </span>
      </a>)}
    </section>}
  </div>
}

function Recent({ activity: a, selection, names }: Report & { names: Map<string, string> }) {
  const { t } = useI18n()
  const [failed, setFailed] = React.useState(false)
  const [id, setId] = React.useState("")
  const trigger = React.useRef<HTMLElement | null>(null)
  const rows = failed ? a.failed_rows : a.rows
  return <section data-model-recent="">
    <div className="flex flex-wrap items-center justify-between gap-x-4">
      <Heading level={2}>{t("models.activityRecent")}</Heading>
      <div className="flex flex-wrap items-center gap-3">
        {!!a.failed && <Toggle pressed={failed} onPressedChange={setFailed}>{t("models.activityFailedOnly")}</Toggle>}
        <a className={LINK} href={recordsURL(selection, a, failed ? failedOnly(selection) : {})}>
          {t("models.activityView", count(failed ? a.failed : a.requests))}
        </a>
      </div>
    </div>
    <Results rows={rows} names={names} open={value => {
      trigger.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
      setId(value)
    }} />
    <TraceSheet id={id} rows={rows} names={names} select={setId} restore={() => trigger.current?.focus()} />
  </section>
}

// Start the ledger read alongside the directory. The period, its days and the account
// are part of its request URL, so a late reply cannot replace a newer one.
export function useActivityReport(model: string | null, params: URLSearchParams) {
  const period = activityPeriod(params.get("period"))
  const selection = { model: model ?? "", account: params.get("attempt_account") ?? "" }
  const { zone, today } = useTime()
  const day = today()
  const days = React.useMemo(() => periodDays(period, day, zone), [period, day, zone])
  const result = usePortal<Activity>(model ? activityURL(selection, period, days) : null, 0, validActivity)
  return { period, selection, result }
}

export function ModelActivity({ report, params, mixed, providers }: {
  report: ReturnType<typeof useActivityReport>; params: URLSearchParams; mixed?: boolean; providers: Map<string, string>
}) {
  const { t } = useI18n()
  const { period, selection, result } = report
  const { model, account } = selection
  const a = result.data
  const names = React.useMemo(() => activityNames(a), [a])
  const choices = new Map(providers)
  for (const { id, name } of a?.accounts ?? []) if (!choices.has(id)) choices.set(id, id === name ? t("status.unknown") : name)
  if (account && !choices.has(account)) choices.set(account, t("status.unknown"))
  const items = Array.from(choices)
  const select = (change: Record<string, string>) => navigate({ ...Object.fromEntries(params), model, ...change })
  return <div className="space-y-6" data-model-activity="">
    <ListFilters
      period={<PeriodMenu value={period} options={["24h", "7d", "30d"]} choose={p => select({ period: p })} />}
      fields={choices.size > 1 || account ? [{ id: "attempt_account", kind: "choice", label: t("models.activityProvider"), value: account,
        options: items.map(([value, label], i) => ({ value, label, note: items.some(([other, name]) => other !== value && name === label) ? String(i + 1) : undefined })) }] : []}
      change={(_, value) => select({ attempt_account: value })} clear={() => select({ attempt_account: "" })}
    />
    {account && <p className="text-xs text-muted-foreground">{t("models.activityScope")}</p>}
    {result.loading && <PortalLoading />}
    {result.error && <PortalErrorView error={result.error} retry={result.reload} />}
    {a && (!a.requests ? <PortalEmpty title={t("models.activityEmpty")} /> : <>
      <Facts activity={a} selection={selection} mixed={mixed} />
      <Trend activity={a} selection={selection} />
      <Breakdown activity={a} selection={selection} names={names} />
      <Recent activity={a} selection={selection} names={names} />
    </>)}
  </div>
}
