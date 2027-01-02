import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { Download } from "lucide-react"

import { Pager, PortalEmpty, PortalErrorView, PortalLoading, PortalPage, PortalRefreshing } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { useI18n } from "@/i18n"
import { estimatedCharges } from "@/lib/charge"
import { pageValue, useListQuery } from "@/lib/list-query"
import { portalFetch, portalJSON, PortalError, responseError, SessionContext, usePortal } from "@/lib/portal"
import { addDays, dayBounds, dayOf, midnights, startOfDay, startsDay } from "@/lib/time"
import { useTime, useZoneChange } from "@/lib/time-zone"
import type { PageProps } from "./index"
import { presetRange } from "./overview/overview-data"
import { SessionSwitch, Sessions, sessionMode } from "./sessions/view"
import { BillingView } from "./traces/billing"
import { billingQueryPath, DEFAULT_BILLING_RANGE, type BillingEntry } from "./traces/billing-data"
import { auditPath, DEFAULT_TRACES_RANGE, namesPeriod, pageSize, period, queryModelFilter, selectedWindow, usesDefaultRange, validRequests, type RequestList, type Summary, type VolumeWindow } from "./traces/data"
import { CostReasons } from "./traces/cost-reasons"
import { TraceBody, TraceSheet } from "./traces/detail"
import { FilterBar } from "./traces/filter-bar"
import { moveDays } from "./traces/filters"
import { LeftOut } from "./traces/origin"
import { FundingSummary } from "./traces/funding"
import { Results } from "./traces/results"

type Directory = { people: { user: string; name: string }[]; service_accounts?: { id: string; name: string }[] }
const noServices: { id: string; name: string }[] = []
const validPeople = (data: Directory) => Array.isArray(data?.people)
  && data.people.every((p) => typeof p?.user === "string" && typeof p.name === "string")
  && (data.service_accounts === undefined || (Array.isArray(data.service_accounts) && data.service_accounts.every((s) => typeof s?.id === "string" && typeof s.name === "string")))

export function resolveTracesSearch(hash?: string): string {
  if (hash?.includes("?")) return hash.split("?")[1] ?? ""
  if (typeof window !== "undefined" && (!hash || window.location?.pathname === "/traces")) {
    return window.location?.search?.replace(/^\?/, "") ?? ""
  }
  return ""
}

type StepKey = "traces.stepDay" | "traces.stepDayOne" | "traces.stepHour" | "traces.stepHourOne" | "traces.stepMinute" | "traces.stepMinuteOne"
function bucketStep(bins: { time: number; end: number }[]): { value: number; key: StepKey } {
  if (!bins.length) return { value: 1, key: "traces.stepHourOne" }
  const ms = bins[0].end - bins[0].time
  if (ms >= 86400000) {
    const value = Math.round(ms / 86400000)
    return { value, key: value === 1 ? "traces.stepDayOne" : "traces.stepDay" }
  }
  if (ms >= 3600000) {
    const value = Math.round(ms / 3600000)
    return { value, key: value === 1 ? "traces.stepHourOne" : "traces.stepHour" }
  }
  const value = Math.max(1, Math.round(ms / 60000))
  return { value, key: value === 1 ? "traces.stepMinuteOne" : "traces.stepMinute" }
}

export function Volume({
  summary,
  activeWindow = null,
  onSelectWindow,
}: {
  summary: Summary
  activeWindow?: VolumeWindow | null
  onSelectWindow?: (window: VolumeWindow | null) => void
}) {
  const { t } = useI18n()
  const time = useTime()
  const describe = (b: Omit<Summary, "buckets">) => [
    t("traces.bucket", b.calls, b.failed, b.stopped ?? 0, b.unknown), estimatedCharges(b.estimated_requests, t),
  ].filter(Boolean).join(" · ")
  const bins = summary.buckets.map((b) => ({ ...b, time: Date.parse(b.time), end: Date.parse(b.end) }))
  if (!bins.length) return null
  const peak = Math.max(1, ...bins.map((b) => b.calls))
  // Where the day changes inside a bar. A bar of one whole day has no midnight inside,
  // except around a clock change. A bar of several days needs a line only when it
  // starts at another hour; its first midnight shows that.
  const size = bins[0].end - bins[0].time
  const nextDay = (at: number) => startOfDay(addDays(dayOf(at, time.zone), 1), time.zone)
  const nights = size < 86400000 ? midnights(bins[0].time, bins.at(-1)!.end, time.zone)
    : bins.filter((b) => size > 86400000 ? !startsDay(b.time, time.zone) : nextDay(b.time) < b.end).map((b) => nextDay(b.time))
  const span = (from: number, to: number) => `${time.axis(from)} – ${time.axis(to)} ${time.zoneNames([from, to])}`
  const step = bucketStep(bins)
  const stepLabel = t(step.key, step.value)
  const activePeriod = activeWindow ? span(activeWindow.start, activeWindow.end) : ""
  return (
    <figure aria-label={t("traces.volume")} className="space-y-2 py-4 text-xs text-muted-foreground tabular-nums">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <figcaption className="flex flex-wrap items-center gap-2">
          <span>{describe(summary)}</span>
          {activeWindow && (
            <span className="inline-flex items-center gap-1.5 rounded-md border border-primary/40 bg-primary/10 px-2 py-0.5 text-foreground">
              <span>{t("traces.volumeFilterActive", activePeriod)}</span>
              {onSelectWindow && (
                <button
                  type="button"
                  onClick={() => onSelectWindow(null)}
                  className="font-semibold underline-offset-2 hover:underline focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden"
                >
                  {t("traces.volumeClear")}
                </button>
              )}
            </span>
          )}
        </figcaption>
        <span className="text-muted-foreground">{t("traces.volumePeak", peak, stepLabel)}</span>
      </div>
      {/* On a phone the bars scroll inside the chart, starting at the latest one. */}
      <div className="flex flex-row-reverse overflow-x-auto p-0.5">
      <div className="flex w-full justify-between gap-1 border-b max-sm:w-max max-sm:min-w-full max-sm:shrink-0 max-sm:gap-0.5">
        {bins.map((b) => {
          const stopped = b.stopped ?? 0
          const ok = Math.max(0, b.calls - b.failed - stopped - b.unknown)
          const period = span(b.time, b.end)
          const summary = describe(b)
          const label = `${period} · ${summary}`
          const selected = !!activeWindow && activeWindow.start === b.time && activeWindow.end === b.end
          // Showing tests can change the width of the bars, so the period may be part of one or cover several.
          const dimmed = !!activeWindow && (b.end <= activeWindow.start || b.time >= activeWindow.end)
          return (
            <Tooltip key={b.time}>
              <TooltipTrigger asChild>
                <button
                  type="button"
                  aria-label={label}
                  aria-pressed={selected}
                  onClick={() => onSelectWindow?.(selected ? null : { start: b.time, end: b.end })}
                  className={`flex h-10 min-w-0 max-w-10 grow cursor-pointer max-sm:w-11 max-sm:max-w-none max-sm:shrink-0 items-end rounded-xs transition-opacity hover:bg-muted/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden ${selected ? "bg-muted/60 ring-2 ring-primary" : ""} ${dimmed ? "opacity-40" : ""}`}
                >
                  <svg aria-hidden="true" preserveAspectRatio="none" viewBox={`0 0 10 ${peak}`} className="block h-full w-full">
                    <rect x="0" y="0" width="10" height={peak} className="fill-transparent" />
                    {ok > 0 && <rect x="0" y={peak - b.calls} width="10" height={ok} className="fill-success" />}
                    {stopped > 0 && <rect x="0" y={peak - b.failed - b.unknown - stopped} width="10" height={stopped} className="fill-warning" />}
                    {b.unknown > 0 && <rect x="0" y={peak - b.failed - b.unknown} width="10" height={b.unknown} className="fill-chart-2" />}
                    {b.failed > 0 && <rect x="0" y={peak - b.failed} width="10" height={b.failed} className="fill-destructive" />}
                    {nights.filter((at) => at >= b.time && at < b.end).map((at) => {
                      const x = 10 * (at - b.time) / (b.end - b.time)
                      return <line key={at} data-midnight={time.day(at)} x1={x} x2={x} y1="0" y2={peak} vectorEffect="non-scaling-stroke" strokeDasharray="3 2" className="stroke-foreground" />
                    })}
                  </svg>
                </button>
              </TooltipTrigger>
              <TooltipContent side="top" sideOffset={6} className="flex-col items-start gap-0.5 tabular-nums">
                <span className="font-semibold">{period}</span>
                <span>{summary}</span>
              </TooltipContent>
            </Tooltip>
          )
        })}
      </div>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span>{time.axis(bins[0].time)}</span>
        <span className="inline-flex flex-wrap items-center gap-3 text-xs max-sm:order-last max-sm:w-full">
          <span className="inline-flex items-center gap-1"><span className="size-2 rounded-xs bg-success" />{t("traces.legendOk")}</span>
          <span className="inline-flex items-center gap-1"><span className="size-2 rounded-xs bg-destructive" />{t("traces.legendFailed")}</span>
          {!!summary.stopped && <span className="inline-flex items-center gap-1"><span className="size-2 rounded-xs bg-warning" />{t("traces.legendStopped")}</span>}
          {summary.unknown > 0 && <span className="inline-flex items-center gap-1"><span className="size-2 rounded-xs bg-chart-2" />{t("traces.legendRunning")}</span>}
          {nights.length > 0 && <span className="inline-flex items-center gap-1"><span className="h-3 border-s border-dashed border-foreground" />{t("traces.midnight")}</span>}
        </span>
        <span>{time.axis(bins.at(-1)!.end)} {time.zoneNames([bins[0].time, bins.at(-1)!.end])}</span>
      </div>
    </figure>
  )
}

// The path without the page, the chart window and, optionally, the search
// or timezone-derived default bounds.
function selection(path: string | null, search = false, implicitRange = false) {
  if (!path) return path
  const [base, query] = path.split("?")
  const params = new URLSearchParams(query)
  for (const key of ["offset", "since", "until", "day_start", ...(search ? ["q"] : []), ...(implicitRange ? ["from", "to"] : [])]) params.delete(key)
  return base + "?" + params
}

// Keep the current result mounted while polling, turning a page, picking a bar
// or typing a search. A manual refresh holds only the same request.
export function useRecent(path: string | null, paused: boolean, list: React.RefObject<HTMLElement | null>, sessions = false, implicitRange = false) {
  const [version, reload] = React.useReducer((n) => n + 1, 0)
  const session = React.useContext(SessionContext)
  const key = React.useMemo(() => ({ path, version, sessions, session, implicitRange }), [path, version, sessions, session, implicitRange])
  const previous = React.useRef(key)
  const [result, set] = React.useState<{ key: typeof key; data?: RequestList; error?: unknown }>()
  const canPoll = React.useEffectEvent(() => !paused && !document.hidden && !list.current?.contains(document.activeElement))
  React.useEffect(() => {
    // Returning from sessions opens the list. Correcting an invalid date is still a filter edit.
    const last = previous.current
    const bothImplicit = last.implicitRange && key.implicitRange
    const filterChanged = !last.sessions && last.version === key.version && selection(last.path, false, bothImplicit) !== selection(key.path, false, bothImplicit)
    previous.current = key
    const target = key.path
    if (key.sessions || !target) return
    const controller = new AbortController()
    const signal = controller.signal
    let timer: number | undefined
    if (filterChanged) timer = window.setTimeout(load, 200)
    // Strict Mode cleans up the first effect before this microtask runs.
    else queueMicrotask(() => { if (!signal.aborted) void load() })
    function poll() {
      if (canPoll()) void load()
      else timer = window.setTimeout(poll, 15000)
    }
    async function load() {
      try {
        const data = await portalJSON<RequestList>(target!, { signal, validate: validRequests })
        if (signal.aborted) return
        set({ key, data })
        if (!demoVersion) timer = window.setTimeout(poll, 15000)
      } catch (error) {
        if (!signal.aborted) set({ key, error })
      }
    }
    return () => { window.clearTimeout(timer); controller.abort() }
  }, [key])
  const sameSession = !!result && result.key.session === session
  const current = result?.key === key ? result : undefined
  const sameImplicit = !!result?.key.implicitRange && implicitRange
  const held = !current && sameSession && !sessions && !!path && !!result?.data
    && (result.key.path === path || (result.key.version === version && selection(result.key.path, true, sameImplicit) === selection(path, true, sameImplicit)))
  return {
    data: held ? result.data : current?.data, error: current?.error, choices: sameSession ? result.data?.choices : undefined,
    // The reasons stay while the next answer loads, so that choosing one does not take it away.
    reasons: sameSession ? result.data?.cost_reasons : undefined,
    loading: !current && !held, updating: held, reload,
  }
}

export function useTraceReturn(id: string, listed: string, ready: boolean,
  scroller: React.RefObject<HTMLDivElement | null>) {
  const opener = React.useRef<HTMLElement | null>(null)
  const pending = React.useRef<{ top: number; of: string; id: string; waiting?: boolean }>(undefined)
  // Read the detail entry when it opens. A list response can arrive while Back
  // has already switched history.state to the list, before the address updates.
  React.useLayoutEffect(() => {
    if (!id) return
    const state = window.history?.state
    pending.current = state?.traceScroll === undefined ? undefined :
      { top: state.traceScroll, of: state.traceList ?? listed, id }
  }, [id, listed])

  React.useLayoutEffect(() => {
    const entry = pending.current
    if (id || !entry) return
    if (entry.of !== listed) {
      pending.current = undefined
      return
    }
    if (!ready) {
      entry.waiting = true
      return
    }
    pending.current = undefined
    // The panel may have returned focus to the opener while a refresh
    // kept old rows mounted. Leave an operator who moved elsewhere alone.
    const active = document.activeElement
    if (entry.waiting && active && active !== document.body && active !== opener.current &&
        !active.closest('[data-slot="sheet-content"][data-state="closed"]')) return
    const page = scroller.current
    if (!page) return
    page.scrollTo?.({ top: entry.top })
    // An exact ID submitted from the search box is a keyboard shortcut.
    // Leave focus there for the next lookup if the input is still mounted.
    if (opener.current?.isConnected && opener.current.matches('input[type="search"]')) return
    // After reload the original opener is gone. Arrow keys can also have
    // moved to another record since the panel opened.
    const row = Array.from(page.querySelectorAll<HTMLElement>("[data-request-id]"))
      .find(el => el.dataset.requestId === entry.id)
    if (row) {
      opener.current = row
      const bounds = page.getBoundingClientRect()
      const top = page.querySelector("header")?.getBoundingClientRect().bottom ?? bounds.top
      const link = row.getBoundingClientRect()
      if (link.top < top || link.bottom > bounds.bottom) row.scrollIntoView({ block: "center", inline: "nearest" })
      row.focus({ preventScroll: true })
    }
  }, [id, listed, ready, scroller])
  return {
    remember: () => { opener.current = document.activeElement as HTMLElement },
    restore: () => opener.current?.focus({ preventScroll: true }),
  }
}

export default function Traces({ hash }: Partial<PageProps>) {
  const { t } = useI18n()
  const { params: q, search: effectiveSearch, page, write } = useListQuery("/traces", resolveTracesSearch(hash))
  const id = q.get("id") || ""
  q.delete("id")
  const listed = q.toString()
  const urlQ = q.get("q") || ""
  const [searchInput, setSearchInput] = React.useState<{ base: string; value: string }>()
  const search = searchInput && searchInput.base === urlQ ? searchInput.value : urlQ
  const bucketWindow = selectedWindow(q)
  const scroller = React.useRef<HTMLDivElement>(null)
  const returning = React.useRef(false)
  const [exporting, setExporting] = React.useState(false)
  const [sessionsTurn, readSessions] = React.useReducer((n: number) => n + 1, 0)
  const [sessionsBusy, setSessionsBusy] = React.useState(false)
  const [billingBusy, setBillingBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [billingTurn, readBilling] = React.useReducer((n: number) => n + 1, 0)
  const [billingRows, setBillingRows] = React.useState<BillingEntry[]>([])
  const list = React.useRef<HTMLDivElement>(null)
  const time = useTime()
  const { zone } = time
  const today = time.today()
  const defaultBounds = React.useMemo(() => dayBounds(presetRange(DEFAULT_TRACES_RANGE, today), zone), [today, zone])
  const billingDefaultBounds = React.useMemo(() => dayBounds(presetRange(DEFAULT_BILLING_RANGE, today), zone), [today, zone])
  const implicitRange = usesDefaultRange(q)
  const effectiveHash = `#traces${effectiveSearch ? `?${effectiveSearch}` : ""}`
  const { active } = sessionMode(effectiveHash)
  const billing = !active && q.get("view") === "billing"
  const detailPeriod = billing ? { range: DEFAULT_BILLING_RANGE, ...billingDefaultBounds } : { range: DEFAULT_TRACES_RANGE, ...defaultBounds }
  const scoped = q.get("user") || q.get("funding") || q.get("subscription") || queryModelFilter(q)
  const path = billing ? null : auditPath(q, false, page, bucketWindow, startOfDay(today, zone), defaultBounds)
  const billingCsvPath = billing ? billingQueryPath(q, { defaultBounds: billingDefaultBounds, csv: true }) : null
  const recent = useRecent(path, !!id, list, active || billing, implicitRange)
  const people = usePortal<Directory>("/admin/api/directory/names", 0, validPeople)
  const [savedPeople, setSavedPeople] = React.useState<Directory>()
  if (people.data && people.data !== savedPeople) {
    setSavedPeople(people.data)
  }
  const directory = people.data ?? savedPeople
  const names = React.useMemo(
    () => new Map(directory?.people.map((p) => [p.user, p.name || p.user])),
    [directory],
  )
  const rows = recent.data?.rows ?? []
  const matched = recent.data?.matched ?? 0
  // Records can leave the selection while its last page is open.
  const lastPage = Math.max(0, Math.ceil(matched / pageSize) - 1)
  React.useEffect(() => {
    if (recent.data && !recent.updating && page > lastPage) write({ page: pageValue(lastPage) })
  }, [lastPage, page, recent.data, recent.updating, write])
  const { remember, restore } = useTraceReturn(id, listed, !!recent.data && !recent.updating, scroller)
  React.useEffect(() => { returning.current = false }, [id])
  const ipRefused = recent.error instanceof PortalError && recent.error.param === "ip"
  // While its field is open, the refusal stands there.
  const [ipShown, setIpShown] = React.useState(false)

  const { reload } = recent
  // keepBar is for Show and Hide: the number of tests beside them is about the selected bar.
  function change(values: Record<string, string>, { keepBar = false } = {}) {
    // A link with only a bar is about all dates, and stays so without the bar.
    write({ page: "", ...(!keepBar && { since: "", until: "", ...(bucketWindow && !namesPeriod(q) && { range: "all" }) }), ...values })
  }
  function selectWindow(win: VolumeWindow | null) {
    if (!win) return change({ since: "", until: "" })
    // The default moves on with the days, so the address of a bar keeps the period around it.
    change({ ...(implicitRange && { range: DEFAULT_TRACES_RANGE, ...defaultBounds }), since: new Date(win.start).toISOString(), until: new Date(win.end).toISOString() })
  }
  // A selected day stays the same day on the other clock.
  // The sessions and billing tabs keep their own zone handlers.
  useZoneChange((before) => {
    const moved = moveDays(q, Date.now(), before, zone)
    if (moved) return change(moved)
    // Without a start the bars begin at the reader's midnight, so the picked one is gone.
    if (period(q)?.from === undefined) selectWindow(null)
  }, !active && !billing)
  function open(next: string) {
    if (!id && next) {
      remember()
      write({ id: next, ...(implicitRange && !active && detailPeriod) }, {
        traceScroll: scroller.current?.scrollTop ?? 0, traceList: listed,
      })
    } else if (!next && window.history?.state?.traceScroll !== undefined) {
      // Going back takes a moment. A second Close in it would leave the page.
      if (!returning.current) window.history.back()
      returning.current = true
    } else {
      // Move inside the sheet or close a direct link, without leaving the page.
      write({ id: next })
    }
  }
  async function download() {
    const csv = billing ? billingCsvPath : auditPath(q, true, 0, bucketWindow, undefined, defaultBounds)
    if (!csv || exporting) return
    setExporting(true)
    setError(undefined)
    try {
      const res = await portalFetch(csv)
      if (!res.ok || !res.headers.get("content-type")?.includes("text/csv")) throw responseError(res)
      const a = document.createElement("a")
      a.href = URL.createObjectURL(await res.blob())
      a.download = res.headers.get("content-disposition")?.match(/filename="([-\w]+\.csv)"/)?.[1] || (billing ? "tollarch-focus-usage.csv" : "tollarch-requests.csv")
      a.click()
      window.setTimeout(() => URL.revokeObjectURL(a.href), 1000)
    } catch (e) { setError(e) } finally { setExporting(false) }
  }
  return <PortalPage ref={scroller} title={t("nav.traces")} testId="traces-page"
    refresh={active ? { busy: people.loading || sessionsBusy, onClick: () => { people.reload(); readSessions() } } : billing ? { busy: people.loading || billingBusy, onClick: () => { people.reload(); readBilling() } }
      : { busy: recent.updating, onClick: () => { reload(); people.reload() } }}
    actions={!active && <Button variant="outline" title={t(billing ? "billing.csvScope" : "traces.scope")} disabled={!(billing ? billingCsvPath : path) || exporting} onClick={download}><Download />{t("traces.csv")}</Button>}>
    <TooltipProvider delayDuration={0}>
      <SessionSwitch active={active} billing={billing} showBilling
        scopedPeriod={!active && implicitRange && scoped ? detailPeriod : undefined} />
      {active ? <Sessions scope="admin" refresh={sessionsTurn} names={names} onBusy={setSessionsBusy} inlineRequest={(step) => <TraceBody id={step.request_id} names={names} />} /> : billing ? <>
      {error != null && <PortalErrorView error={error} retry={download} />}
      {people.error ? <PortalErrorView error={people.error} retry={people.reload} />
        : people.data && !people.data.service_accounts && <PortalErrorView error={undefined} message={t("billing.servicesUnread")} retry={people.reload} />}
      <BillingView
        query={q}
        page={page}
        names={names}
        services={directory?.service_accounts ?? noServices}
        defaultBounds={billingDefaultBounds}
        refresh={billingTurn}
        onRows={setBillingRows}
        onBusy={setBillingBusy}
        write={write}
        open={open}
      />
      <TraceSheet id={id} rows={billingRows} names={names} select={open} restore={restore} />
      </> : <>
      {error != null && <PortalErrorView error={error} retry={download} />}
      <div className="mb-3">
        <FilterBar
          query={q}
          names={names}
          services={directory?.service_accounts}
          choices={recent.choices}
          search={search}
          ip={{ checking: !!path && !!q.get("ip") && recent.loading, refused: ipRefused, retry: q.get("ip") && recent.error && !ipRefused ? reload : undefined, shown: setIpShown }}
          matched={recent.data && !recent.updating ? matched : undefined}
          onSearch={(value) => {
            const trimmed = value.trim()
            setSearchInput({ base: trimmed, value })
            // A space at the end is not a new search: keep the page and the bar.
            if (trimmed !== urlQ) change({ q: trimmed })
          }}
          onSubmitExact={open}
          update={change}
        />
      </div>
      {people.error && <PortalErrorView error={people.error} retry={people.reload} />}
      {recent.data?.search_incomplete && <PortalErrorView error={undefined} message={t("traces.searchIncomplete")} retry={reload} />}
      {path && !recent.error && <LeftOut origin={q.get("origin") ?? ""} data={recent.data} bar={!!bucketWindow} show={(origin) => change({ origin }, { keepBar: true })} />}
      {path && !recent.error && <CostReasons reasons={recent.reasons} cost={q.get("cost") ?? ""} busy={recent.loading} choose={(cost) => change({ cost })} />}
      <div ref={list}>
        {!path ? <p role="alert" className="text-destructive">{t("traces.invalidDates")}</p> : recent.loading ? <PortalLoading />
          : ipRefused ? !ipShown && <p role="alert" className="py-3 text-destructive">{t("traces.ipInvalid")}</p>
          : recent.error ? <PortalErrorView error={recent.error} retry={reload} /> : <>
            <section data-state={recent.data?.summary.calls ? "ready" : "empty"} aria-busy={recent.updating}
              className="relative aria-busy:opacity-60">
              {recent.updating && <PortalRefreshing />}
              {!!recent.data?.summary.calls && <Volume summary={recent.data.summary} activeWindow={bucketWindow}
                onSelectWindow={selectWindow} />}
              <FundingSummary subscriptionEstimate={recent.data?.subscription_estimate} matched={matched} items={recent.data?.funding ?? []} selected={q.get("funding") ?? ""}
                subscription={q.get("subscription") ?? ""}
                select={(funding, clear) => change({ funding, ...(clear && { subscription: "" }) }, { keepBar: true })} />
              {!matched ? <PortalEmpty title={t(q.size || search ? "traces.emptyFiltered" : "traces.empty")} /> : <>
                <Results rows={rows} names={names} open={open} />
                <Pager page={page} total={matched} size={pageSize} onPage={(value) => { write({ page: pageValue(value) }); list.current?.scrollIntoView() }} />
              </>}
            </section>
          </>}
      </div>
      <TraceSheet id={id} rows={rows} names={names} select={open} restore={restore} />
      </>}
    </TooltipProvider>
  </PortalPage>
}
