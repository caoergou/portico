import { period, selectedWindow, type DefaultBounds } from "../traces/data"
import { DemoSwitch } from "@/components/demo-notice"
import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { ArrowLeft, ChevronRight, X } from "lucide-react"

import { Heading } from "@/components/heading"
import { callerText } from "@/components/service-account"
import { PeriodMenu } from "@/components/period-menu"
import { Pager, PortalEmpty, PortalErrorView, PortalLoading, PortalTabs } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { NativeSelect } from "@/components/ui/native-select"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Toggle } from "@/components/ui/toggle"
import { useI18n } from "@/i18n"
import { Time, useNow, ZoneNote } from "@/components/time"
import { clientPart } from "@/lib/client-name"
import { hasPortalKey, usePortal } from "@/lib/portal"
import { dayOf, dayText, isDay, startOfDay } from "@/lib/time"
import { useTime, useZoneChange } from "@/lib/time-zone"
import { useReadBusy, useRefresh } from "@/lib/use-refresh"
import { presetRange, PRESETS, rangeChoice } from "../overview/overview-data"
import { cleanSessionModel, ratio, sessionPath, shortSessionId, size, validDetail, validList,
  type Detail, type Filter, type List, type Scope, type Step, type Summary } from "./data"
import { PauseControl, PauseDeadline } from "./control"
import { usePauseChanges, withPause } from "./pause"
import { completeSteps } from "./steps"
import { Amount, Timeline } from "./timeline"
import { earlier } from "./comparison"
import { CompareRuns } from "./compare-runs"

export function sessionMode(hash: string) {
  const q = new URLSearchParams(hash.split("?")[1])
  const active = !hasPortalKey() && q.get("view") === "sessions"
  if (active) q.delete("view")
  return { active, requestKey: q.toString() }
}

// After reloading a nested step its history entry still points to another
// session screen. Replace the URL instead of popping one drawer at a time.
export function backFromList(state: { sessionList?: boolean; sessionView?: { selection?: unknown } } | null) {
  return !!state?.sessionList && !state.sessionView?.selection
}

export function backFromBilling(state: { billingFromRequests?: string } | null, targetHref: string) {
  return typeof state?.billingFromRequests === "string" && state.billingFromRequests === targetHref
}

export function SessionSwitch({ active, billing = false, showBilling = false, scopedPeriod }: {
  active: boolean; billing?: boolean; showBilling?: boolean; scopedPeriod?: DefaultBounds & { range: string }
}) {
  const { t } = useI18n()
  if (hasPortalKey()) return null
  const tabs = [
    { id: "requests", label: t("sessions.requests") },
    { id: "tasks", label: t("sessions.tasks") },
    ...(showBilling ? [{ id: "billing", label: t("billing.tab") }] : []),
  ]
  const selected = billing ? "billing" : active ? "tasks" : "requests"
  function change(value: string) {
    if (!value || value === selected) return
    if (value === "requests" && active && !billing && backFromList(history.state)) return history.back()
    const url = new URL(window.location.href)
    // The two views have different defaults. Keep a caller or source drill-down on the same dates.
    if (scopedPeriod && (value === "billing" || (billing && value === "requests"))) {
      for (const [key, bound] of Object.entries(scopedPeriod)) url.searchParams.set(key, bound)
    }
    if (value === "billing") {
      // A histogram bar may straddle a period boundary. The billing page
      // and its FOCUS export need the exact selection, including its hours.
      const bar = selectedWindow(url.searchParams)
      const bounds = period(url.searchParams)
      if (bar && bounds) {
        url.searchParams.set("from", new Date(Math.max(bar.start, bounds.from ?? bar.start)).toISOString())
        url.searchParams.set("to", new Date(Math.min(bar.end, bounds.to ?? bar.end)).toISOString())
        url.searchParams.delete("range")
      }
    }
    if (billing || value === "billing") {
      for (const key of ["billing_group_id", "unallocated", "run_id", "billing_state", "tests", "page", "id", "since", "until"]) url.searchParams.delete(key)
    }
    if (value === "requests") {
      url.searchParams.delete("view")
      if (billing && backFromBilling(history.state, url.href)) return history.back()
    } else {
      url.searchParams.set("view", value === "tasks" ? "sessions" : "billing")
    }
    let nextState: Record<string, unknown> | null = null
    if (selected === "requests" && value === "tasks") {
      nextState = { sessionList: true }
    } else if (selected === "requests" && value === "billing") {
      const returnUrl = new URL(url)
      returnUrl.searchParams.delete("view")
      nextState = { billingFromRequests: returnUrl.href }
    }
    history[value === "requests" ? "replaceState" : "pushState"](nextState, "", url)
    window.dispatchEvent(new PopStateEvent("popstate"))
  }
  return (
    <PortalTabs
      label={t("sessions.view")}
      active={selected}
      onChange={change}
      tabs={tabs}
    />
  )
}

type RequestSheet = (step: Step, close: () => void, restore: () => void, summary: Summary) => React.ReactNode
type InlineStepView = (step: Step, back: () => void, summary: Summary) => React.ReactNode
type Props = {
  scope: Scope
  names?: Map<string, string>
  request?: RequestSheet
  inlineRequest?: InlineStepView
  period?: { from: string; to: string }
  /** The control of that period, when the page has one of its own. */
  periodControl?: React.ReactNode
  /** Counts up when the list is to be read again. */
  refresh?: number
  /** Called while the list is reading, for the refresh button of the page. */
  onBusy?: (busy: boolean) => void
  /** Called after pausing or resuming a session inside the drawer. */
  onPauseChange?: () => void
}
type Selection = { id: string; step?: string; comparePage?: number; previous?: string }
type SessionHistoryState = {
  sessionList?: boolean
  sessionView?: { selection?: Selection }
  stepFromTimeline?: boolean
} | null
type Jump = (selection: Selection, replace?: boolean) => void
type View = { filter: Filter; page: number; selection?: Selection }

function Results({ rows, names, scope, open }: Pick<Props, "names" | "scope"> & {
  rows: Summary[]; open: (id: string) => void
}) {
  const { locale, t } = useI18n()
  const time = useTime()
  return <Table className="table-fixed">
    <TableHeader><TableRow>
      <TableHead>{t("usage.model")}</TableHead>
      <TableHead className="hidden w-24 text-right md:table-cell">{t("usage.calls")}</TableHead>
      <TableHead className="hidden w-24 text-right md:table-cell">{t("usage.cache")}</TableHead>
      <TableHead className="hidden w-48 text-right lg:table-cell">{t("sessions.active", time.zoneNames(rows.map(r => r.last_at)))}</TableHead>
      <TableHead className="w-36 text-right lg:w-44">{t("sessions.known")}</TableHead>
    </TableRow></TableHeader>
    <TableBody>{rows.map(r => {
      const person = names && callerText(r, names, t)
      const modelLabel = cleanSessionModel(r.model)
      return <TableRow key={r.id} className="relative">
        <TableCell className="p-0">
          <Button data-row-main="" data-session-id={r.id} aria-haspopup="dialog" variant="ghost" onClick={() => open(r.id)}
            className="grid h-auto w-full grid-cols-1 justify-items-start gap-1 rounded-none border-0 px-0 py-3 text-left whitespace-normal after:absolute after:inset-0 hover:bg-transparent dark:hover:bg-transparent">
            <span className="flex max-w-full flex-wrap items-center gap-2">
              <code data-row-title="" className="max-w-full truncate">{modelLabel || "—"}</code>
              <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs font-normal text-muted-foreground">{shortSessionId(r.id)}</code>
            </span>
            <span className="text-xs font-normal text-muted-foreground">{[person, clientPart(r.client, t), r.key_name, t(`sessions.${r.source}`)].filter(Boolean).join(" · ")}</span>
            <span className="text-xs font-normal text-muted-foreground lg:sr-only"><Time form="list" value={r.last_at} /></span>
            <PauseDeadline row={r} scope={scope} />
          </Button>
        </TableCell>
        <TableCell className="hidden text-right md:table-cell">{r.requests}</TableCell>
        <TableCell className="hidden text-right md:table-cell">{ratio(r, locale)}</TableCell>
        <TableCell className="hidden text-right text-xs text-muted-foreground lg:table-cell">{time.list(r.last_at)}</TableCell>
        <TableCell className="text-right whitespace-normal">
          <div className="flex items-center justify-end gap-1"><div>
            <Amount values={r.cost_microdollars} pending={r.pending_cost_rows} estimated={r.estimated_requests} /></div>
            <ChevronRight aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" /></div>
          <div className="mt-1 text-xs text-muted-foreground md:hidden">
            {t("usage.calls")} {r.requests} · {t("usage.cache")} {ratio(r, locale)}
          </div>
        </TableCell>
      </TableRow>
    })}</TableBody>
  </Table>
}

const close = () => history.back()

function useTimeline(path: string | null, row: Summary) {
  const validate = React.useCallback((data: Detail) => validDetail(data, row)
    && new Set(data.steps.map(s => s.request_id)).size === data.steps.length, [row])
  const { data: response, loading, error, reload } = usePortal<Detail>(path, 0, validate)
  const first = path ? response : undefined
  const [all, setAll] = React.useState<{ first: Detail; data?: Detail; error?: Error }>()
  const more = first && first.steps.length < first.total
  React.useEffect(() => {
    if (!path || !more || !first) return
    const controller = new AbortController()
    const { signal } = controller
    completeSteps(path, first, signal).then(
      data => { if (!signal.aborted) setAll({ first, data }) },
      error => { if (!signal.aborted) setAll({ first, error }) },
    )
    return () => controller.abort()
  }, [first, more, path])
  if (!more) return { data: first, loading, error, reload }
  return all?.first === first ? { ...all, loading: false, reload } : { data: undefined, loading: true, error, reload }
}

function Drawer({ scope, names, request, inlineRequest, onPauseChange, row, filter, jump, selection, restore, changes }: Props & {
  changes: ReturnType<typeof usePauseChanges>
  row: Summary; filter: Filter; jump: Jump; selection: Selection; restore: () => void
}) {
  const { t } = useI18n()
  const { zone, axis } = useTime()
  const content = React.useRef<HTMLDivElement>(null)
  const { data, loading, error, reload } = useTimeline(sessionPath(scope, filter, 0, zone, row.id, 100), row)
  const compare = selection.comparePage !== undefined && row.source !== "inferred"
  const confirmed = { ...filter, infer: false }
  const listPath = compare && sessionPath(scope, confirmed, selection.comparePage ?? 0, zone)
  const validRuns = React.useCallback((items: List) => validList(items, false)
    && items.sessions.every(s => earlier(s, row)), [row])
  const runs = usePortal<List>(listPath ? listPath + "&previous_for=" + encodeURIComponent(row.id) : null, 0, validRuns)
  const selected = runs.data?.sessions.find(s => s.id === selection.previous)
  const previous = useTimeline(selected ? sessionPath(scope, confirmed, 0, zone, selected.id, 100) : null, selected ?? row)
  const prior = data && previous.data && earlier(previous.data.session, data.session) ? previous.data : undefined
  const fromPrior = prior?.steps.find(s => s.request_id === selection.step)
  const step = fromPrior ?? data?.steps.find(s => s.request_id === selection.step)
  const open = (s: Step) => jump({ ...selection, step: s.request_id })
  const back = React.useRef<HTMLButtonElement>(null)
  React.useEffect(() => {
    if (!step || !back.current) return
    if (content.current) content.current.scrollTop = 0
    back.current.focus()
  }, [step])
  // A conflict or expiry check may advance the revision in this drawer.
  // Carry it back to the list without remounting the open request.
  const { save } = changes
  const observed = data?.session.pause
  React.useEffect(() => {
    if (observed && row.pause && observed.revision > row.pause.revision) save(row.id, observed)
  }, [observed, row, save])
  const summary = fromPrior && prior ? prior.session : changes.latest(withPause(data?.session ?? row, row.pause))
  const backToTimeline = () => {
    if (history.state?.stepFromTimeline) history.back()
    else jump({ ...selection, step: undefined }, true)
  }
  return <Sheet open onOpenChange={open => { if (!open) close() }}>
    <SheetContent data-testid="timeline" showCloseButton={false} className="w-full! gap-0 wrap-anywhere tabular-nums md:max-w-3xl!"
      onCloseAutoFocus={e => { e.preventDefault(); restore() }}>
      <DemoSwitch panel />
      <SheetHeader className="gap-1 border-b pr-16">
        <div className="flex flex-wrap items-center justify-between gap-x-3">
          <SheetTitle>{t(compare && !step ? "compare.title" : "sessions.timeline")} · {shortSessionId(summary.id)}</SheetTitle>
          {data && !compare && summary.pause && (summary.active || summary.pause.paused_until) &&
            <PauseControl scope={scope} names={names} row={summary} checkExpiry={!step} focusOnRefresh={() => content.current?.focus()} save={(id, pause) => { save(id, pause); onPauseChange?.() }} reload={reload} />}
        </div>
        <SheetDescription>{[names && callerText(summary, names, t), clientPart(summary.client, t), summary.key_name, !compare && cleanSessionModel(summary.model),
          !compare && t(`sessions.${summary.source}`)].filter(Boolean).join(" · ")}</SheetDescription>
        <SheetClose asChild><Button variant="ghost" size="icon" className="absolute top-3 right-3"
          aria-label={t("status.close")}><X /></Button></SheetClose>
      </SheetHeader>
      <div ref={content} tabIndex={-1} className="min-h-0 overflow-y-auto p-4" aria-live="polite">
        {step && inlineRequest && (
          <div>
            <Button
              ref={back}
              type="button"
              variant="ghost"
              size="sm"
              className="-ms-2 mb-3 text-muted-foreground"
              onClick={backToTimeline}
            >
              <ArrowLeft />{t(compare ? "compare.back" : "sessions.backToTimeline")}
            </Button>
            {inlineRequest(step, backToTimeline, summary)}
          </div>
        )}
        {loading ? <PortalLoading /> : error ? <PortalErrorView error={error} retry={reload} />
          : !data?.steps.length ? <PortalEmpty title={t("sessions.no_steps")}>
            <Button variant="outline" onClick={reload}>{t("status.refresh")}</Button>
          </PortalEmpty> : <>
            {row.source !== "inferred" && <div hidden={!!step} className="mb-3 flow-root">
              <Button variant={compare ? "ghost" : "outline"} size={compare ? "icon" : "sm"} data-testid="compare-start"
                className={compare ? "float-left" : undefined} title={compare ? t("compare.close") : undefined}
                aria-expanded={compare} onClick={() => jump(compare ? { id: row.id } : { id: row.id, comparePage: 0 }, true)}>
                {compare ? <><ArrowLeft /><span className="sr-only">{t("compare.close")}</span></> : t("compare.start")}
              </Button>
              {compare && (runs.loading ? <PortalLoading /> : runs.error ? <PortalErrorView error={runs.error} retry={runs.reload} />
                : !runs.data?.sessions.length ? <PortalEmpty title={t("compare.empty")}>
                  {!!selection.comparePage && <Button variant="outline" onClick={() => jump({ id: row.id, comparePage: 0 }, true)}>{t("portal.previous")}</Button>}
                </PortalEmpty> : <>
                  <label className="ml-12 block">
                    <span className="sr-only">{t("compare.pick")}</span>
                    <NativeSelect className="block w-full text-foreground" data-testid="compare-run" value={selected?.id ?? ""}
                      onChange={e => jump({ ...selection, previous: e.target.value }, true)}>
                      <option value="">{t("compare.choose")}</option>
                      {runs.data.sessions.map(s => <option key={s.id} value={s.id}>
                        {[axis(s.started_at), shortSessionId(s.id), s.key_name !== row.key_name && s.key_name, s.client !== row.client && clientPart(s.client, t)].filter(Boolean).join(" · ")}
                      </option>)}
                    </NativeSelect>
                  </label>
                  <Pager page={selection.comparePage ?? 0} total={runs.data.total} size={size}
                    onPage={comparePage => jump({ id: row.id, comparePage }, true)} />
                  {previous.loading ? <PortalLoading /> : previous.error ? <PortalErrorView error={previous.error} retry={previous.reload} />
                    : previous.data && <CompareRuns key={previous.data.session.id} previous={previous.data} current={data} hidden={!!step} open={open} />}
                </>)}
            </div>}
            <Timeline data={data} start={0} open={open} hidden={!!(step && inlineRequest) || compare} />
          </>}
      </div>
      {step && !inlineRequest && request && request(step, close, () => {
        document.querySelector<HTMLButtonElement>(`[data-step-id="${CSS.escape(step.request_id)}"]`)?.focus()
      }, summary)}
    </SheetContent>
  </Sheet>
}

// Keep identifiers out of the address bar. Only resolve history entries
// against the current list and page of steps, never as a lookup authority.
const thisMonth = (now: number, zone: string) => presetRange("month", dayOf(now, zone))
function currentView(zone: string): View {
  const state = typeof history === "undefined" ? null : history.state
  if (state?.demoTask && state.sessionView && demoVersion) return state.sessionView
  if (state?.sessionView && state.originTime === performance.timeOrigin) return state.sessionView
  return { filter: { ...thisMonth(Date.now(), zone), infer: false }, page: 0 }
}

export function sessionState(previous: SessionHistoryState, next: View, replace = false) {
  const prevSel = previous?.sessionView?.selection
  const nextSel = next.selection
  // 记录本步是否从时间线压栈进入，返回时直接退栈，避免历史里出现连续两条时间线。
  const pushedFromTimeline = !replace
    && !!prevSel?.id && !prevSel.step
    && !!nextSel?.step && nextSel.id === prevSel.id
  const keptFromTimeline = replace
    && !!previous?.stepFromTimeline
    && !!nextSel?.step && nextSel.id === prevSel?.id && nextSel.step === prevSel?.step
  // A filter replacement must not turn a nested entry into a list root.
  return {
    ...previous,
    sessionList: !nextSel && backFromList(previous),
    sessionView: next,
    stepFromTimeline: pushedFromTimeline || keptFromTimeline,
    originTime: performance.timeOrigin,
  }
}

export function Sessions(props: Props) {
  const { t, locale } = useI18n()
  const { zone, zoneNames } = useTime()
  const [{ filter, page, selection }, select] = React.useState(() => currentView(zone))
  const effectiveFilter = props.period ? { ...filter, from: props.period.from, to: props.period.to } : filter
  const results = React.useRef<HTMLDivElement>(null)
  const changes = usePauseChanges()
  const path = sessionPath(props.scope, effectiveFilter, page, zone)
  const validate = React.useCallback((data: List) => validList(data, effectiveFilter.infer), [effectiveFilter.infer])
  const { data, loading, error, reload } = usePortal<List>(path, 200, validate)
  useRefresh(props.refresh, reload)
  useReadBusy(props.onBusy, loading)
  const today = dayOf(useNow(), zone)
  const days = { from: effectiveFilter.from, to: effectiveFilter.to }
  const choice = rangeChoice(days, today)
  const daysText = [...new Set([days.from, days.to])].map(day => isDay(day) ? dayText(day, locale, "axis") : "—").join(" – ")
  const selected = data?.sessions.find(r => r.id === selection?.id)
  React.useEffect(() => {
    const pop = () => select(currentView(zone))
    window.addEventListener("popstate", pop)
    return () => window.removeEventListener("popstate", pop)
  }, [zone])
  function navigate(next: View, replace: boolean) {
    const state = sessionState(history.state, next, replace)
    history[replace ? "replaceState" : "pushState"](state, "")
    select(next)
  }
  function jump(next: Selection, replace = false) {
    navigate({ filter, page, selection: next }, replace)
  }
  function update(patch: Partial<Filter>) {
    navigate({ filter: { ...filter, ...patch }, page: 0 }, true)
  }
  // A picked day stays that day on the other clock. A period of the menu, such as "Today", follows today.
  useZoneChange((before) => {
    if (props.period) return
    const now = Date.now(), picked = rangeChoice({ from: filter.from, to: filter.to }, dayOf(now, before))
    if (picked !== "custom") update(presetRange(picked, dayOf(now, zone)))
  })
  function move(next: number) {
    navigate({ filter, page: next }, true)
    results.current?.focus()
    results.current?.scrollIntoView({ block: "start" })
  }
  return <section data-testid="sessions" className="space-y-3 wrap-anywhere tabular-nums">
    <div className="flex flex-wrap items-center gap-2">
      {props.periodControl ?? <PeriodMenu value={choice === "custom" ? "" : choice} options={PRESETS} choose={preset => update(presetRange(preset, today))}
        text={daysText} full={`${t("sessions.period", days.from, days.to)} · ${zoneNames([days.from, days.to].filter(isDay).map(day => startOfDay(day, zone)))}`}
        calendar={{ days, today, choose: update }} />}
      <Toggle data-testid="infer" variant="outline" className="border-muted-foreground"
        pressed={effectiveFilter.infer} onPressedChange={infer => update({ infer })}>{t("sessions.infer")}</Toggle>
    </div>
    {filter.infer && <p className="text-xs text-muted-foreground">{t("sessions.hint")}</p>}
    <div ref={results} tabIndex={-1} className="scroll-mt-20" aria-live="polite">
      {!path ? <p role="alert" className="text-destructive">{t("traces.dates")}</p> : loading ? <PortalLoading />
        : error ? <PortalErrorView error={error} retry={reload} />
        : !data?.sessions.length ? <PortalEmpty title={t("sessions.empty")}>
          {page > 0 && <Button variant="outline" onClick={() => move(page - 1)}>{t("portal.previous")}</Button>}
        </PortalEmpty> : <section data-state="ready">
          <div className="flex flex-wrap items-baseline gap-x-3 py-2">
            <Heading level={2}>{t("sessions.count", data.total.toLocaleString(locale))}</Heading>
            {/* The column header names the zone from the desktop width on. */}
            <span className="lg:hidden"><ZoneNote at={data.sessions.map(r => r.last_at)} /></span>
          </div>
          <Results rows={data.sessions.map(changes.latest)} names={props.names} scope={props.scope} open={id => jump({ id })} />
          <Pager page={page} total={data.total} size={size} onPage={move} />
        </section>}
    </div>
    {selected && selection && <Drawer {...props} changes={changes} row={selected} filter={effectiveFilter} selection={selection} jump={jump}
      restore={() => document.querySelector<HTMLButtonElement>(`[data-session-id="${CSS.escape(selected.id)}"]`)?.focus()} />}
  </section>
}
