import { DemoSwitch } from "@/components/demo-notice"
import * as React from "react"
import { ArrowDown, ArrowUp, Copy } from "lucide-react"
import { CopyID, useCopyFeedback } from "@/components/copy-id"
import { BudgetRefusalInfo } from "@/components/budget-refusal"
import { Heading } from "@/components/heading"
import { Facts, type Fact } from "@/components/facts"
import { PortalEmpty, PortalErrorView, PortalLoading, StatStrip, type StatStripItem } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { SidePanel, type Panel } from "@/components/side-panel"
import { useIsNarrow } from "@/hooks/use-mobile"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { hasPortalKey, usePortal } from "@/lib/portal"
import { useI18n } from "@/i18n"
import { en, type MessageKey } from "@/i18n/en"
import { DayRow, Time, useNow } from "@/components/time"
import { exactDuration, formatDuration } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { formatPercent } from "../overview/overview-data"
import { clientName, clientPart } from "@/lib/client-name"
import { CostTable } from "./cost-table"
import { publicNames, record, requestCost, validRecent, type Entry, type Usage } from "./data"

type T = ReturnType<typeof useI18n>["t"]

export function CopyValue({ text, label, primary }: { text: string; label: string; primary?: boolean }) {
  const { t } = useI18n()
  const { state, copy } = useCopyFeedback()
  const feedback = state === "copied" ? "copied" : state === "failed" ? "copy_failed" : null
  return (
    <span className="inline-flex flex-wrap items-center">
      <Button type="button" variant={primary ? "default" : "outline"} onClick={() => copy(text)}><Copy />{label}</Button>
      <span role="status" className={feedback ? "ms-2 text-xs" : undefined}>{feedback && t(`usage.${feedback}`)}</span>
    </span>
  )
}

// A client that leaves is no fault, so it has no alarming color.
const canceled = (row: Entry) => row.reason === "canceled"
const dots = { ok: "bg-success", error: "bg-destructive", pending: "bg-chart-2", unknown: "bg-muted-foreground", unpriced: "bg-warning", denied: "bg-warning" }

// The outcome and, when the gateway names one, the reason in a few words.
function result(row: Entry, t: T): [string, string?] {
  if (canceled(row)) return [t("request.canceled")]
  const short = `reason.short.${row.reason}`
  return [t(row.result === "unpriced" ? "usage.denied" : `usage.${row.result}`), short in en ? t(short as keyof typeof en) : undefined]
}

function Result({ row }: { row: Entry }) {
  const { t } = useI18n()
  const [label, reason] = result(row, t)
  return <>
    <span className="inline-flex items-center gap-1.5"><span className={`size-1.5 shrink-0 rounded-full ${canceled(row) ? "bg-muted-foreground" : dots[row.result]}`} />{label}</span>
    {reason && <span className="block text-muted-foreground">{reason}</span>}
  </>
}

// The page where a member can act on the reason. Everything else needs an administrator.
function nextStep(row: Entry): { href: string; label: keyof typeof en } | undefined {
  const keyOnly = hasPortalKey()
  switch (row.reason) {
    case "key_budget_exceeded": return keyOnly ? undefined : {
      href: row.key_id ? "/keys?" + new URLSearchParams({ key: row.key_id }) : "/keys",
      label: "usage.open_keys",
    }
    case "budget_exceeded": return keyOnly ? undefined : { href: "/connect", label: "usage.open_limits" }
    case "session_paused": return keyOnly ? undefined : { href: "/usage?view=sessions", label: "usage.open_sessions" }
    case "not_entitled": return keyOnly ? undefined : { href: "/connect?" + new URLSearchParams({ model: row.model }), label: "usage.request_access" }
    case "unsupported_format": case "unsupported_input": case "video_input_disabled": case "content_refused": case "request_refused": case "context_too_long":
    case "route_cooling_down": case "temporarily_unavailable": case "provider_failed":
      return { href: "/connect", label: "usage.other_model" }
  }
}

// Reasons a member can settle alone, or that need nothing.
const alone = ["key_budget_exceeded", "session_paused", "not_entitled", "unsupported_format", "unsupported_input", "history_unavailable",
  "video_input_disabled", "video_link_unsupported", "video_type_unsupported", "video_too_large",
  "content_refused", "context_too_long", "policy_blocked", "upload_incomplete", "canceled"]
const needsAdmin = (row: Entry) => row.result !== "ok" && row.result !== "pending" &&
  // Signed in with a key, a member cannot request a model.
  (!alone.includes(row.reason ?? "") || (row.reason === "not_entitled" && hasPortalKey()))

const recordPath = (row: Entry) => "/traces?" + new URLSearchParams({ id: row.request_id })

// An administrator opens the record. A member copies a message that asks one to.
function Ask({ row, variant, admin }: { row: Entry; variant: "default" | "outline" | "link"; admin?: boolean }) {
  const { t } = useI18n()
  const time = useTime()
  const { state, copy } = useCopyFeedback()
  const copied = state === "copied" ? true : state === "failed" ? false : undefined
  const className = variant === "link" ? "px-0" : undefined
  if (admin) return <Button asChild variant={variant} className={className}><a href={recordPath(row)}>{t("usage.full_record")}</a></Button>
  // The administrator may read the time in another zone, so it carries its offset.
  const message = () => t("usage.ask_message", row.model || t("usage.other"), time.full(row.date), result(row, t).filter(Boolean).join(" · "))
    + "\n" + new URL(recordPath(row), window.location.origin).href
  return <>
    <Button type="button" variant={variant} className={className} title={t("usage.ask_help")} onClick={() => copy(message())}>{t("usage.ask")}</Button>
    <span role="status" className={copied === undefined ? "sr-only" : "order-last w-full text-xs text-muted-foreground"}>
      {copied === true && t("usage.ask_copied")}{copied === false && t("usage.copy_failed")}
    </span>
    {copied === false && <p className="order-last w-full rounded-lg bg-muted p-3 text-xs whitespace-pre-wrap select-all">{message()}</p>}
  </>
}

function Reason({ row, admin, embedded }: { row: Entry; admin?: boolean; embedded: boolean }) {
  const { t } = useI18n()
  // Inside a task session, its page is already open.
  const step = embedded && row.reason === "session_paused" ? undefined : nextStep(row)
  const ask = needsAdmin(row)
  // Only an administrator can raise a limit; the page only shows it.
  const askFirst = !step || row.reason === "budget_exceeded"
  const go = step && <Button asChild variant={ask && askFirst ? "outline" : "default"}><a href={step.href}>{t(step.label)}</a></Button>
  return <div className="mt-3 space-y-3" data-testid="request-reason">
    {row.budget_refusal ? <BudgetRefusalInfo value={row.budget_refusal} reason={result(row, t)[1]} /> : <p>
      {row.reason === "session_paused" ? t(hasPortalKey() ? "sessions.blocked_key" : "sessions.blocked") :
        row.reason === "key_budget_exceeded" && row.key ? t("usage.key_budget_exceeded_named", row.key) :
          `reason.${row.reason}` in en ? t(`reason.${row.reason}` as keyof typeof en) : row.result !== "ok" && t(`usage.${row.result}_help`)}
    </p>}
    {(step || ask) && <div className="flex flex-wrap items-center gap-2">
      {!askFirst && go}
      {ask && <Ask row={row} variant={askFirst ? "default" : "outline"} admin={admin} />}
      {askFirst && go}
    </div>}
  </div>
}

// What the verdict on the cost means here. Whether a provider was called is a
// fact of its own, and a cost can only still arrive while the request runs.
function chargeNote({ charge, sent, status }: Entry): MessageKey | null {
  if (charge === "not_billed") return sent === undefined ? "usage.charge_not_billed" : sent ? "usage.charge_not_billed_zero" : "usage.charge_not_sent"
  if (charge === "pending") return status === "pending" ? "usage.charge_running" : "usage.charge_pending"
  return charge === "unpriced" ? "usage.charge_unpriced" : null
}

// The member's view answers in the order of the administrator's record: the
// outcome and what to do, cost, time and tokens, where the request came from,
// how the cost adds up, then the identifier. It names no provider.
export function Details({ row, cost, embedded = false, admin }: {
  row: Entry; cost: string; embedded?: boolean; admin?: boolean
}) {
  const { t, locale } = useI18n()
  const [label, reason] = result(row, t)
  const chargeKey = chargeNote(row)
  const counted = row.result !== "denied" && row.result !== "unpriced"
  const stats: StatStripItem[] = [{ label: t("usage.cost"), value: cost, sub: chargeKey && t(chargeKey) }]
  if (Number.isFinite(row.latency_ms)) {
    const speed = [row.first_token_ms != null && t("usage.first_token", exactDuration(row.first_token_ms, locale, t)),
      row.output_tps != null && t("usage.speed", row.output_tps.toLocaleString(locale, { maximumFractionDigits: row.output_tps < 10 ? 1 : 0 })),
      row.stream === false && t("request.not_streaming"), row.tries && t("usage.tries", row.tries)].filter(Boolean)
    stats.push({ label: t("usage.latency"), value: exactDuration(row.latency_ms, locale, t), sub: speed.length > 0 && speed.map((text, i) => <p key={i}>{text}</p>) })
  }
  if (counted && row.tokens != null) stats.push({ label: t("usage.tokens"),
    value: `${row.input?.toLocaleString(locale) ?? "—"} / ${row.output?.toLocaleString(locale) ?? "—"}`,
    sub: <>
      <p>{t("usage.input_total")} / {t("usage.output")}</p>
      {!!row.hit && <p>{t("usage.cache")} {formatPercent(row.hit, locale)}</p>}
    </> })
  const origin: Fact[] = []
  if (row.client) origin.push({ label: t("usage.client"), value: clientName(row.client, t) })
  if (row.key) origin.push({ label: t("usage.key_label"), value: hasPortalKey() ? row.key
    : <Button asChild variant="link" className="-my-1.5 px-0"><a href={row.key_id ? "/keys?" + new URLSearchParams({ key: row.key_id }) : "/keys"}>{row.key}</a></Button> })
  const tone = row.result === "ok" ? "text-success" : row.result === "error" && !canceled(row) ? "text-destructive" : undefined
  return (
    <div key={row.request_id}>
      <Heading level={2} headline data-testid="request-headline"><span className={tone}>{label}</span>{!row.budget_refusal && reason && ` · ${reason}`}</Heading>
      <div className="mt-1 flex flex-wrap items-center gap-x-3 text-muted-foreground">
        {row.model && row.capability !== "tool:web-search" && !row.is_slot
          ? <Button asChild variant="link" className="-my-2 px-0"><a href={"/connect?" + new URLSearchParams({ model: row.model })}><code>{row.model}</code></a></Button>
          : <code className="text-foreground">{row.model || t("usage.other")}</code>}
        <Time value={row.time} className="whitespace-nowrap" />
      </div>
      {row.result !== "ok" && <Reason row={row} admin={admin} embedded={embedded} />}
      <StatStrip className={stats.length === 2 ? "mt-4 divide-x lg:grid-cols-2" : "mt-4"} items={stats} />
      <Facts testId="request-origin" title={t("usage.origin")} facts={origin} />
      {counted && !row.unbilled && <CostTable dims={row.dims ?? []} cost={cost} saved={row.cache_saved} />}
      <div className="mt-5 flex flex-wrap items-center gap-x-4 border-t pt-2 text-xs text-muted-foreground">
        <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2">{t("status.id")} <CopyID key={row.request_id} id={row.request_id} /></span>
        {!needsAdmin(row) && <Ask row={row} variant="link" admin={admin} />}
        <p className="w-full">{t("usage.id_help")}</p>
      </div>
    </div>
  )
}

// A link may point outside this page or its period. Ask only the member
// endpoint, and never display a different row from a stale or older server.
function LinkedRequest({ id, display, admin }: { id: string; display: ReturnType<typeof publicNames>; admin?: boolean }) {
  const { t } = useI18n()
  const exact = React.useCallback((data: Usage) => validRecent(data) &&
    (data.recent.length === 0 || (data.recent.length === 1 && data.recent[0].request_id === id)), [id])
  const read = usePortal<Usage>("/portal/api/usage?" + new URLSearchParams({ request_id: id }), 0, exact)
  if (read.loading) return <PortalLoading />
  if (!read.data) return <PortalErrorView error={read.error} retry={read.reload} />
  if (!read.data.recent.length) return <PortalEmpty title={t("usage.missing")} description={t("usage.check_link")} />
  const row = record(read.data.recent[0], display)
  return <Details row={row} admin={admin} cost={requestCost(row, t)} />
}

// One cell across the table, for each number of columns that it can show.
const fullRow = [{ columns: 2, className: "md:hidden" }, { columns: 3, className: "hidden md:table-cell lg:hidden" }, { columns: 7, className: "hidden lg:table-cell" }]

// The heading above the list names the zone of its days and times. `pending` is
// the number of rows still being read; the header keeps its place and its focus.
export function Requests({ rows, pending = 0, admin, sort = "time", dir = "desc", onSort, panel, display = publicNames(), waiting, mostExpensive, expensive }: {
  rows: Entry[]
  pending?: number
  admin?: boolean
  sort?: "time" | "cost" | "duration"
  dir?: "asc" | "desc"
  onSort?: (field: "time" | "cost" | "duration") => void
  panel?: Panel
  display?: ReturnType<typeof publicNames>
  waiting?: boolean
  mostExpensive?: Entry | null
  expensive?: React.RefObject<HTMLButtonElement | null>
}) {
  const { locale, t } = useI18n()
  const [local, setLocal] = React.useState("")
  const control = panel ?? { id: local, select: setLocal }
  const selected = rows.findIndex(r => r.request_id === control.id)
  const current = rows[selected] ?? (control.id === mostExpensive?.request_id ? mostExpensive : null)
  const openers = React.useRef(new Map<string, HTMLButtonElement>())
  const time = useTime()
  const now = useNow()
  function move(event: React.KeyboardEvent, at: number) {
    if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return
    event.preventDefault()
    const next = rows[at + (event.key === "ArrowUp" ? -1 : 1)]
    if (next) openers.current.get(next.request_id)?.focus()
  }
  const sortButton = (field: "time" | "cost" | "duration", label: string, className = "", testId = `sort-${field}`) => {
    const active = sort === field
    const icon = active ? (dir === "asc" ? <ArrowUp className="size-3.5" aria-hidden="true" /> : <ArrowDown className="size-3.5" aria-hidden="true" />) : null
    if (!onSort) return label
    return (
      <Button
        type="button"
        variant="ghost"
        size="sm"
        data-testid={testId}
        aria-current={active || undefined}
        aria-label={`${label} (${t(active && dir === "asc" ? "usage.sort_asc" : "usage.sort_desc")})`}
        onClick={() => onSort(field)}
        // Without padding the label stands on the edge of its column. Reaching past the edge made the table scroll.
        className={`h-auto gap-1 px-0 py-0.5 text-xs font-medium hover:bg-transparent ${className} ${active ? "text-foreground" : "text-muted-foreground"}`}
      >
        {label}{icon}
      </Button>
    )
  }
  const ariaSort = (field: "time" | "cost" | "duration") => sort === field ? (dir === "asc" ? "ascending" : "descending") : "none"
  const groupByDay = sort === "time"
  // Below 900 px the order by duration is in the first header.
  const narrow = useIsNarrow()
  return (
    <>
      {/* Isolated, so that the times on top of the rows stay below the page header. */}
      {(rows.length > 0 || pending > 0) && <div className="@container"><Table className="isolate table-fixed tabular-nums">
        <TableHeader><TableRow>
          <TableHead className="md:w-1/3" aria-sort={ariaSort(narrow && sort === "duration" ? "duration" : "time")}>
            <div className="flex flex-wrap items-center gap-x-2">
              <span>{t("usage.model")}</span>
              {sortButton("time", t("usage.sort_time"))}
              {/* The column with the durations needs more room. Its order does not. */}
              {onSort && sortButton("duration", t("usage.latency"), "lg:hidden", "sort-duration-narrow")}
            </div>
          </TableHead>
          {(["input_total", "output", "cache"] as const).map(k =>
            <TableHead key={k} className="hidden text-right lg:table-cell">{t(`usage.${k}`)}</TableHead>)}
          <TableHead className="hidden text-right lg:table-cell" aria-sort={narrow ? undefined : ariaSort("duration")}>
            {sortButton("duration", t("usage.latency"))}
          </TableHead>
          <TableHead className="hidden text-right md:table-cell">{t("usage.result_label")}</TableHead>
          <TableHead className="w-28 text-right" aria-sort={ariaSort("cost")}>
            {sortButton("cost", t("usage.cost"))}
          </TableHead>
        </TableRow></TableHeader>
        <TableBody>{Array.from({ length: pending }, (_, i) =>
          <TableRow key={i} className="hover:bg-transparent">{fullRow.map(({ columns, className }) =>
            <TableCell key={columns} colSpan={columns} className={`px-0 py-3 ${className}`}><Skeleton className="h-10" /></TableCell>)}</TableRow>)}
        {rows.map((r, i) => {
          const from = [clientPart(r.client, t), r.key].filter(Boolean)
          const duration = Number.isFinite(r.latency_ms) ? formatDuration(r.latency_ms, locale, t) : "—"
          return <React.Fragment key={r.request_id}>
          {groupByDay && (i === 0 || time.day(rows[i - 1].date) !== time.day(r.date)) && <DayRow at={[r.time]} now={now}
            spans={fullRow} />}
          <TableRow className={selected === i ? "relative bg-sidebar-accent!" : "relative"} data-request-id={r.request_id}
            data-state={selected === i ? "selected" : undefined}>
          <TableCell className="px-0 py-3">
            <div data-row-main="" className="grid grid-cols-1 justify-items-start gap-1">
              {/* The button covers the whole row; the time lies on top of it. */}
              <Button variant="link" data-open="" aria-haspopup="dialog" aria-label={t("usage.detail", r.request_id)}
                ref={button => { if (button) openers.current.set(r.request_id, button); else openers.current.delete(r.request_id) }}
                aria-expanded={selected === i}
                onKeyDown={e => move(e, i)} onClick={() => control.select(r.request_id)}
                className="h-auto max-w-full justify-start border-0 p-0 text-foreground after:absolute after:inset-0 hover:no-underline max-md:min-h-0!">
                <code data-row-title="" className="max-w-full truncate">{r.model || t("usage.other")}</code>
              </Button>
              <span className="flex max-w-full gap-1 text-xs text-muted-foreground">
                {/* Without the heading of its day, a time needs its date. */}
                <Time form={groupByDay ? "row" : "list"} value={r.time} className="z-10 shrink-0" />
                <span className={groupByDay ? "truncate" : "truncate @max-4xl:hidden"}>{from.map(s => "· " + s).join(" ")}</span>
              </span>
              {/* A date leaves no room beside it, except in a wide table. */}
              {!groupByDay && from.length > 0 && <span className="max-w-full truncate text-xs text-muted-foreground @4xl:hidden">{from.join(" · ")}</span>}
              <span className={`flex max-w-full flex-wrap gap-x-2 text-xs ${sort === "duration" ? "lg:hidden" : "md:hidden"}`}>
                <span className="contents md:hidden"><Result row={r} /></span>
                {sort === "duration" && <span className="text-muted-foreground">{duration}</span>}
              </span>
            </div>
          </TableCell>
          {[r.input?.toLocaleString(locale), r.output?.toLocaleString(locale), r.hit == null ? null : formatPercent(r.hit, locale)].map((value, j) =>
            <TableCell key={j} className="hidden text-right text-xs whitespace-normal lg:table-cell">{value ?? "—"}</TableCell>)}
          <TableCell className="hidden text-right text-xs whitespace-normal lg:table-cell">
            {duration}
            {r.first_token_ms != null && <span className="block text-muted-foreground">{t("usage.first_token", formatDuration(r.first_token_ms, locale, t))}</span>}
          </TableCell>
          <TableCell className="hidden text-right text-xs whitespace-normal md:table-cell"><Result row={r} /></TableCell>
          <TableCell className="text-right text-xs whitespace-normal">{requestCost(r, t)}</TableCell>
        </TableRow></React.Fragment>
        })}</TableBody>
      </Table></div>}
      <SidePanel beforeHeader={<DemoSwitch panel />} panel={control} kind="record" title={t("status.details")}
        description={current?.request_id ?? t("status.details")}
        returnFocus={id => panel?.trigger === "summary" && id === mostExpensive?.request_id ? expensive?.current : openers.current.get(id)}
        navigation={selected < 0 || rows.length < 2 ? undefined : {
          previous: rows[selected - 1]?.request_id,
          next: rows[selected + 1]?.request_id,
          previousLabel: t("traces.prev"),
          nextLabel: t("traces.next"),
        }}>
        {current ? <Details row={current} cost={requestCost(current, t)} admin={admin} /> :
          waiting ? <PortalLoading /> : <LinkedRequest id={control.id} display={display} admin={admin} />}
      </SidePanel>
    </>
  )
}
