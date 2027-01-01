import { useEffect, useRef, useState } from "react"
import { ChevronRight, Info, X } from "lucide-react"
import { CountFilter } from "@/components/filters"
import { Heading } from "@/components/heading"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { Button } from "@/components/ui/button"
import { Time, ZoneNote } from "@/components/time"
import { Pager } from "@/components/portal"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { NativeSelect } from "@/components/ui/native-select"
import { useIsMobile } from "@/hooks/use-mobile"
import { en } from "@/i18n/en"
import { useI18n } from "@/i18n"
import { estimatedCharges } from "@/lib/charge"
import { clientPart } from "@/lib/client-name"
import { formatDuration } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { cn } from "@/lib/utils"
import { formatMoney, formatUnitMoney, inDisplay, toDisplay, unitMoney } from "@/lib/currency"
import { formatPercent } from "../overview/overview-data"
import { bars, indexSteps, normalizedCost, peak, ranked, runs, type IndexedStep, type Metric, type Order } from "./steps"
import { Outcome, statusText } from "../traces/detail"
import { shownStatus } from "../traces/data"
import { amount, charge, ratio, size, type Amounts, type ContextCliff, type Detail, type Step, type Summary } from "./data"

// Division can move a fractional converted amount across a rounding boundary.
// Use the same precision as the ranking for both the step and its small total.
function costLabel(micro: number, code: string, format = formatUnitMoney) {
  const value = normalizedCost(micro) / 1e6
  // At the limit of floating-point range only the less-than label is reliable.
  if (micro > 0 && value === 0) return formatMoney(Number.MIN_VALUE, code)
  return format(normalizedCost(value), code)
}

export function Amount({ values, pending, estimated }: { values: Amounts; pending: number; estimated?: number }) {
  const { t } = useI18n()
  // Micro-units convert like whole units; amounts without a rate keep their currency.
  const items = Object.entries(inDisplay(values ?? {}))
  return <>
    {items.length ? items.map(([code, value]) => {
      // Keep at least the precision of the step label for tiny totals.
      const tiny = value > 0 && value < 1000
      const micro = tiny ? value : Math.round(value)
      const exact = tiny ? costLabel(micro, code) : amount(micro, code)
      const shown = tiny ? costLabel(micro, code, formatMoney) : formatMoney(micro / 1e6, code)
      return <div key={code} title={exact !== shown ? exact : undefined}>{shown}</div>
    }) : "—"}
    {!!estimated && <div className="text-xs font-normal text-muted-foreground">{estimatedCharges(estimated, t)}</div>}
    {pending > 0 && <div className="text-xs text-warning">{t("sessions.pending", pending)}</div>}
  </>
}

function Diagnostic({ label, detail, health, cliff }: {
  label: string; detail: string; health?: Summary["cache_health"]; cliff?: ContextCliff["status"]
}) {
  const [open, show] = useState(false)
  const warning = cliff || health === "degraded"
  return <Tooltip open={open} onOpenChange={show}>
    {/* Radix opens on focus and hover. Keep the same evidence available on tap. */}
    <TooltipTrigger asChild onClick={event => { event.preventDefault(); show(true) }}>
      <Button
        type="button"
        variant="ghost"
        className={cn(
          "h-auto min-h-9 max-w-full gap-1 px-0 py-1 text-xs font-normal whitespace-normal hover:bg-transparent",
          warning ? "text-warning hover:text-warning" : "text-muted-foreground hover:text-foreground",
        )}
        data-cache-health={health}
        data-context-cliff={cliff}
        aria-description={detail}
      >
        <span>{label}</span>
        <Info className="size-3.5 shrink-0" aria-hidden="true" />
      </Button>
    </TooltipTrigger>
    <TooltipContent className="max-w-64 wrap-anywhere" collisionPadding={12}>{detail}</TooltipContent>
  </Tooltip>
}

function Threshold({ cliff }: { cliff: ContextCliff }) {
  const { locale, t } = useI18n()
  return <Diagnostic cliff={cliff.status} label={t(`sessions.${cliff.status}`)}
    detail={t("sessions.threshold", cliff.input_tokens.toLocaleString(locale),
      cliff.threshold_tokens.toLocaleString(locale), cliff.model)} />
}

export function Diagnostics({ row: r }: { row: Summary }) {
  const { locale, t } = useI18n()
  const { total_turns: total, sample_coverage: coverage, cache_health: health } = r
  if (!health && !r.context_cliff) return null
  const model = r.diagnostic_model || r.context_cliff?.model || "—"
  return <div className="col-span-full flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
    {health && total !== undefined && <>
      <Diagnostic health={health} label={t(`sessions.${r.cache_health_reason ?? health}`)}
        detail={t("sessions.cacheHint", r.cache_input_reports, total, model)} />
      <span>{t("sessions.paired", r.cache_input_reports, total, coverage == null ? "—" : formatPercent(coverage, locale))}</span>
      <span>{t("usage.cache")} {ratio(r, locale)}</span>
    </>}
    {r.context_cliff && <Threshold cliff={r.context_cliff} />}
  </div>
}

type T = ReturnType<typeof useI18n>["t"]

function Totals({ row: r, failed }: { row: Summary; failed: number }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const health = r.cache_health
  const issue = t(`sessions.${r.cache_health_reason ?? "degraded"}`)
  const sameDay = time.day(r.started_at) === time.day(r.last_at)
  const end = sameDay ? time.row(r.last_at) : time.list(r.last_at)
  return <>
    <div className="flex flex-wrap gap-x-3 text-xs text-muted-foreground">
      <span>{t("sessions.period", time.list(r.started_at), end)}</span>
      <ZoneNote at={[r.started_at, r.last_at]} />
      <span>{t("timeline.duration", formatDuration(Date.parse(r.last_at) - Date.parse(r.started_at), locale, t))}</span>
    </div>
    <dl className="my-3 grid grid-cols-3 gap-2 text-xs wrap-anywhere">
      <div><dt>{t("sessions.known")}</dt>
        <dd className="text-base font-semibold"><Amount values={r.cost_microdollars} pending={r.pending_cost_rows} estimated={r.estimated_requests} /></dd>
        {r.unpriced_rows > 0 && <dd className="text-warning">{t("sessions.unpriced", r.unpriced_rows)}</dd>}
      </div>
      <div><dt>{t("usage.calls")}</dt><dd className="text-base font-semibold">{r.requests.toLocaleString(locale)}</dd>
        {failed > 0 && <dd className="text-destructive">{t("timeline.failed", failed)}</dd>}
      </div>
      <div><dt>{t("timeline.saved")}</dt>
        <dd className="text-base font-semibold"><Amount values={r.cache_savings_microdollars} pending={r.cache_savings_pending} /></dd>
        {r.cache_input_fraction !== null && <dd>{t("timeline.cached", ratio(r, locale))}</dd>}
      </div>
    </dl>
    <div className="flex flex-wrap items-center gap-x-4 text-xs">
      {r.denied > 0 && <span>{t("status.denied")} · {r.denied}</span>}
      {r.retries > 0 && <span>{t("sessions.retries")} · {r.retries}</span>}
      {r.failovers > 0 && <span>{t("sessions.failovers")} · {r.failovers}</span>}
      {health === "insufficient" && <Diagnostic health={health} label={t("timeline.coverage", r.cache_input_reports, r.requests)}
        detail={t("sessions.cacheHint", r.cache_input_reports, r.requests, r.diagnostic_model || r.context_cliff?.model || "—")} />}
      {health === "degraded" && <span className="text-warning">{r.cache_warning_since ? t("timeline.since", issue, r.cache_warning_since) : issue}</span>}
      {!health && r.cache_input_reports < r.cache_reports && <span>{t("sessions.samples", r.cache_input_reports, r.cache_reports)}</span>}
      {r.context_cliff && <Threshold cliff={r.context_cliff} />}
    </div>
  </>
}

function price(step: Step, t: T) {
  return charge(step, t, (micro, code) => {
    // Convert before dividing so tied steps also agree at a rounding boundary.
    const [shown, converted] = toDisplay(micro, code)
    // Keep the usual two-decimal conversion above one whole unit.
    if (converted >= 1e6) return unitMoney(micro / 1e6, code)
    return costLabel(converted, shown)
  })
}

function Chart({ rows, session, metric, change, select }: {
  rows: IndexedStep[]; session: Summary; metric: Metric; change: (mode: Metric) => void; select: (row: IndexedStep) => void
}) {
  const { t, locale } = useI18n()
  const groups = bars(rows, metric, useIsMobile() ? 6 : 24)
  const { high, step } = peak(rows, metric)
  const cost = metric === "cost"
  const omitted = cost ? rows.filter(r => r.cost === undefined).length : 0
  // Confirmed totals can include partial charges for steps not in the ranking.
  const total = cost ? rows.reduce((sum, row) => sum + (row.cost ?? 0), 0) : session.latency_ms
  const value = (r: IndexedStep) => t("timeline.step", r.number, cost ? price(r.step, t) : formatDuration(r.time, locale, t))
  const basis = omitted ? "timeline.comparable" : cost ? "timeline.totalCost" : "timeline.total"
  const share = total > 0 && high <= total ? t(basis, formatPercent(high / total, locale)) : ""
  return <div className="my-2 space-y-1 text-xs">
    <div className="flex items-center justify-between gap-2">
      <Heading level={3}>{t("timeline.chart")}</Heading>
      <ToggleGroup type="single" variant="outline" value={metric} aria-label={t("timeline.metric")}
        onValueChange={v => { if (v === "cost" || v === "time") change(v) }}>
        <ToggleGroupItem value="cost">{t("timeline.cost")}</ToggleGroupItem>
        <ToggleGroupItem value="time">{t("timeline.time")}</ToggleGroupItem>
      </ToggleGroup>
    </div>
    {!cost && <p>{t("sessions.elapsed")} · {formatDuration(session.latency_ms, locale, t)}
      {session.ttft_p50_ms !== null && <> · {t("sessions.first")} · {formatDuration(session.ttft_p50_ms, locale, t)}</>}</p>}
    <div className="flex items-end border-b">
      {groups.map(({ from, to, target, failures }) => {
        const failed = failures > 0
        const height = high ? Math.max(2, Math.round((target[metric] ?? 0) * 46 / high)) : 2
        const label = [
          from !== to && t("timeline.range", from, to),
          from !== to && failed && t("timeline.failed", failures),
          value(target), statusText(shownStatus(target.step.status, target.step.reason), t),
        ].filter(Boolean).join(" · ")
        return <Button key={from} variant="ghost" className="h-auto min-w-0 flex-1 flex-col justify-end gap-0 px-0.5 py-0"
          aria-label={label} title={label} onClick={() => select(target)} data-bar={target.number}>
          {failed && <X className="text-destructive" aria-hidden />}
          <svg aria-hidden viewBox="0 0 16 46" preserveAspectRatio="none" className="h-12! w-full! max-w-9">
            <rect x="0" y={46 - height} width="16" height={height}
              className={target === step ? "fill-primary" : failed ? "fill-destructive" : "fill-muted-foreground"} />
          </svg>
        </Button>
      })}
    </div>
    {step && <Button variant="link" className="h-auto max-w-full px-0 text-xs whitespace-normal" onClick={() => select(step)}>
      {[value(step), share].filter(Boolean).join(" · ")}
    </Button>}
    {groups.length < rows.length && <p className="text-muted-foreground">{t("timeline.group")}</p>}
    {omitted > 0 && <p className="text-warning">{t("timeline.excluded", omitted)}</p>}
  </div>
}

function Facts({ row, session }: { row: IndexedStep; session: Summary }) {
  const { t, locale } = useI18n()
  const { step: s } = row
  const key = `reason.short.${s.reason}`
  const hit = s.input_tokens && s.cache_read_tokens !== undefined ? t("timeline.hit", formatPercent(s.cache_read_tokens / s.input_tokens, locale)) : ""
  return <span className="min-w-0 flex-1 max-md:basis-full">
    {s.status !== "ok" && <span className={row.failed ? "font-semibold text-destructive" : ""}>
      <Outcome status={s.status} cause={s.reason} />
      {row.failed && key in en && " · " + t(key as keyof typeof en)}
    </span>}
    {s.input_tokens !== undefined && <> {t("timeline.input", s.input_tokens.toLocaleString(locale))}{hit && " (" + hit + ")"}</>}
    {s.output_tokens !== undefined && <>{s.input_tokens === undefined ? " " : " / "}{t("timeline.output", s.output_tokens.toLocaleString(locale))}</>}
    {s.model !== session.model && <code> {s.model}</code>}
    {s.client && s.client !== session.client && <> · {clientPart(s.client, t)}</>}
    {s.retries > 0 && <> · {t("sessions.retries")} {s.retries}</>}
    {s.failovers > 0 && <span className="font-semibold text-warning"> · {t("sessions.failovers")} {s.failovers}</span>}
  </span>
}

type TimelineProps = { data: Detail; start: number; open: (step: Step) => void; hidden?: boolean }

export function Timeline({ data, start, open, hidden = false }: TimelineProps) {
  const { t, locale } = useI18n()
  const [page, move] = useState(Math.floor(start / size))
  const [metric, change] = useState<Metric>("cost")
  const [order, sort] = useState<Order>("order")
  const [failedOnly, filter] = useState(false)
  const [expanded, expand] = useState(new Set<number>())
  const list = useRef<HTMLOListElement>(null)
  const restore = useRef<number | null>(null)
  useEffect(() => {
    if (!hidden && restore.current !== null) {
      list.current?.querySelector<HTMLButtonElement>(`[data-number="${restore.current}"]`)?.focus()
      restore.current = null
    }
  }, [hidden])
  const rows = indexSteps(data.steps)
  const failed = rows.filter(r => r.failed).length
  const ordered = ranked(rows, order, failedOnly)
  const visible = ordered.slice(page * size, (page + 1) * size)
  const highest = peak(rows, "cost").step
  function show(row: IndexedStep) {
    restore.current = row.number
    open(row.step)
  }
  function select(row: IndexedStep) {
    const start = Math.floor((row.number - 1) / size) * size
    const group = runs(rows.slice(start, start + size), new Set()).find(g => g.includes(row))
    if (group) expand(new Set(expanded).add(group[0].number))
    sort("order")
    filter(false)
    move(start / size)
    show(row)
  }
  return <section hidden={hidden} data-state="ready">
    <Totals row={data.session} failed={failed} />
    <Chart rows={rows} session={data.session} metric={metric} change={change} select={select} />
    <div className="flex flex-wrap items-center justify-between gap-2 border-b py-2">
      <Heading level={3}>{t("sessions.steps", data.total)}</Heading>
      {failed > 0 && <CountFilter value={failedOnly ? "failed" : "all"} choose={v => { filter(v === "failed"); move(0) }}
        options={[{ id: "all", label: t("status.all"), count: String(rows.length) }, { id: "failed", label: t("status.error"), count: String(failed) }]} />}
      <NativeSelect value={order} aria-label={t("timeline.sort")} onChange={e => { sort(e.target.value as Order); move(0) }}>
        <option value="order">{t("timeline.order")}</option>
        <option value="cost">{t("timeline.byCost")}</option>
        <option value="time">{t("timeline.byTime")}</option>
      </NativeSelect>
    </div>
    <ol ref={list} tabIndex={-1} className="divide-y">
      {runs(visible, expanded).map(group => {
        const [row] = group
        const { number, step: s } = row
        const last = group.at(-1)!.number
        const grouped = last !== number
        return <li key={s.request_id}>
          <div className="flex items-center gap-2">
            <div className="flex shrink-0 flex-col text-xs text-muted-foreground md:flex-row md:gap-2">
              <span className="md:w-10">{grouped ? number + "–" + last : number}</span>
              <Time value={s.at} form="row" />
            </div>
            <Button variant="ghost" className="h-auto min-h-10 min-w-0 flex-1 flex-wrap justify-start gap-x-2 gap-y-1 rounded-none px-0 py-2 text-left text-xs font-normal whitespace-normal"
              data-step-id={s.request_id} data-number={number} data-failed={row.failed} data-highest={row === highest}
              data-failover={s.failovers > 0} onClick={() => grouped ? expand(new Set(expanded).add(number)) : show(row)}>
              <span className="sr-only">{t("timeline.step", number, s.model)}</span>
              <Facts row={row} session={data.session} />
              {grouped ? <span className="text-primary">{t("timeline.expand", number, last)}</span> : <>
                <span className="text-muted-foreground">{formatDuration(s.latency_ms, locale, t)}</span>
                <span className="font-semibold md:min-w-24 md:text-right">{price(s, t)}</span>
              </>}
              <ChevronRight />
            </Button>
          </div>
          {s.context_cliff && <Threshold cliff={s.context_cliff} />}
        </li>
      })}
    </ol>
    <Pager page={page} total={ordered.length} size={size} onPage={next => { move(next); list.current?.focus(); list.current?.scrollIntoView() }} />
  </section>
}
