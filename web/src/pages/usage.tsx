import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { ListFilters, type FilterField } from "@/components/filters"
import { PeriodMenu, type PeriodId } from "@/components/period-menu"
import { usePanelAddress } from "@/components/side-panel"
import { Heading } from "@/components/heading"
import { Pager, PortalEmpty, PortalErrorView, PortalLoading, PortalPage, PortalTabs, SearchBox, StatStrip, useSearchReset, type StatStripItem } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { ZoneNote } from "@/components/time"
import { useI18n } from "@/i18n"
import { clientName } from "@/lib/client-name"
import { money as formatCurrencyMoney } from "@/lib/currency"
import { addDays, dayStarts, dayText, hourTime, isDay, startOfDay, UTC, zoneNames } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { hasPortalKey, portalJSON, PortalError, useDebounced, useLastGood, usePortal } from "@/lib/portal"
import { readPref, writePref } from "@/lib/prefs"
import { cn } from "@/lib/utils"
import type { PageProps } from "./index"
import { spendingPaused, validLimits, type Limit } from "./connect/data"
import { validKeys, type Key } from "./keys/data"
import {
  costNotes, dailyPoint, groupedKeyOptions, knownTotal, publicNames, rangeDayBounds, ranges, record, requestCost, tightestLimits, validRecent,
  sortDirs, sortFields, type Catalog, type Filter, type Range, type SortBy, type SortDir, type Usage,
} from "./usage/data"
import { LiveSessions } from "./sessions/control"
import { backFromList, Sessions, sessionMode } from "./sessions/view"
import { Requests } from "./usage/requests"
import { StepDetails } from "./usage/step"
import { Trend } from "./usage/trend"

type Snapshot = { usage: Usage; at: Date; queryKey: string }
type State = { snapshot?: Snapshot; error?: unknown; attempt: number; queryKey?: string }
const AUTO = "tollarch-mr-auto", SIZE = 50
const initial: Filter = { range: "week", model: "", client: "", key: "", failed: false, estimated: false, query: "", sort: "time", dir: "desc", uncounted: undefined }
// The names that the address has used since before the shared periods.
const periods = { today: "today", week: "7d", days30: "30d", month: "month" } as const satisfies Record<Range, PeriodId>

function resolveUsageSearch(hash?: string): string {
  if (hash?.includes("?")) return hash.split("?")[1] ?? ""
  if (typeof window !== "undefined" && (!hash || window.location?.pathname === "/usage")) {
    return window.location?.search?.replace(/^\?/, "") ?? ""
  }
  return ""
}

export function parseUsageFilter(rawSearch: string): Filter {
  const params = new URLSearchParams(rawSearch.replace(/^\?/, ""))
  const rawRange = params.get("range")
  const validRange = ranges.find((r) => r === rawRange)
  const model = params.get("model") || ""
  const client = params.get("client") || ""
  const key = params.get("key") || ""
  const failedParam = params.get("failed")
  const statusParam = params.get("status")
  const failed = failedParam === "1" || failedParam === "true" || statusParam === "failed" || statusParam === "error"
  const query = params.get("q") || params.get("query") || params.get("id") || ""
  const sort = sortFields.find(s => s === params.get("sort"))
  const dir = sortDirs.find(d => d === params.get("dir"))
  const [from, to] = [params.get("from") ?? "", params.get("to") ?? ""]
  const uncounted = params.get("cost") === "uncounted" && Date.parse(from) < Date.parse(to) ? { from, to } : undefined
  const range: Range = validRange ?? (params.has("model") || params.has("id") || params.has("key") ? "month" : "week")
  return {
    range, model, client, key, failed, query,
    ...(sort ? { sort } : {}),
    ...(dir ? { dir } : {}),
    ...(uncounted ? { uncounted } : {}),
    ...(params.get("cost") === "estimated" ? { estimated: true } : {}),
  }
}

export function serializeUsageSearch(filter: Filter, currentSearch = ""): string {
  const next = new URLSearchParams(currentSearch.replace(/^\?/, ""))
  for (const k of ["range", "model", "client", "key", "failed", "status", "q", "query", "id", "sort", "dir", "page", "record", "cost", "from", "to"]) {
    next.delete(k)
  }
  if (filter.range !== "week" || filter.model || filter.key) next.set("range", filter.range)
  if (filter.model) next.set("model", filter.model)
  if (filter.client) next.set("client", filter.client)
  if (filter.key) next.set("key", filter.key)
  if (filter.failed) next.set("failed", "1")
  if (filter.query.trim()) next.set("q", filter.query.trim())
  if (filter.sort && filter.sort !== "time") next.set("sort", filter.sort)
  if (filter.dir && filter.dir !== "desc") next.set("dir", filter.dir)
  if (filter.uncounted) for (const [k, v] of Object.entries({ cost: "uncounted", ...filter.uncounted })) next.set(k, v)
  else if (filter.estimated) next.set("cost", "estimated")
  const qs = next.toString()
  return qs ? `?${qs}` : ""
}

export function buildUsageParams(filter: Filter, query: string, page: number, zone: string, bounds: { from: string; to: string }) {
  const params = new URLSearchParams()
  const fromISO = new Date(filter.uncounted?.from ?? startOfDay(bounds.from, zone)).toISOString()
  const toISO = new Date(filter.uncounted?.to ?? startOfDay(addDays(bounds.to, 1), zone)).toISOString()
  params.set("from", fromISO)
  params.set("to", toISO)
  for (const at of dayStarts(fromISO, toISO, zone)) params.append("day_start", at)
  if (filter.uncounted) params.set("cost", "uncounted")
  else if (filter.estimated) params.set("cost", "estimated")
  if (filter.range === "today" || filter.uncounted) params.set("hourly", "1") // the gateway uses days for longer periods
  params.set("limit", String(SIZE))
  params.set("offset", String(page * SIZE))
  params.set("sort", filter.sort ?? "time")
  params.set("dir", filter.dir ?? "desc")
  if (filter.model) params.set("model", filter.model)
  if (filter.client) params.set("client", filter.client)
  if (filter.key) params.set("key", filter.key)
  if (filter.failed) params.set("failed", "1")
  if (query) params.set("q", query)
  return params.toString()
}

// The totals, the chart and the choices belong to a selection, whatever page of
// its requests is listed and in whatever order.
export function selectionOf(queryString: string) {
  const params = new URLSearchParams(queryString)
  for (const k of ["sort", "dir", "limit", "offset"]) params.delete(k)
  return params.toString()
}

const validCatalog = (v: Catalog) => Array.isArray(v?.models)

/** Reads the requests of a query. While `paused` it reads nothing. `renew` runs before each refresh. */
function useHistory(auto: number, queryString: string, paused: boolean, renew: () => void) {
  const [attempt, retry] = React.useReducer((i: number) => i + 1, 1)
  const [state, update] = React.useState<State>({ attempt: 0 })
  const loading = !paused && (attempt !== state.attempt || queryString !== state.queryKey)
  React.useEffect(() => {
    if (!loading) return
    const controller = new AbortController(), signal = controller.signal
    portalJSON<Usage>("/portal/api/usage?" + queryString, { signal, validate: validRecent }).then(usage => {
      if (!signal.aborted) update({ attempt, queryKey: queryString, snapshot: { usage, at: new Date(), queryKey: queryString } })
    }, (error: unknown) => {
      if (signal.aborted) return
      const lost = error instanceof PortalError && [401, 403].includes(error.status)
      update(last => ({ attempt, queryKey: queryString, error, snapshot: lost ? undefined : last.snapshot }))
    })
    return () => controller.abort()
  }, [attempt, queryString, loading])
  const refresh = () => { renew(); retry() }
  const tick = React.useEffectEvent(() => { if (!document.hidden) refresh() })
  React.useEffect(() => {
    if (demoVersion || !auto || loading || paused) return
    const timer = window.setInterval(tick, auto * 1000)
    return () => window.clearInterval(timer)
  }, [auto, loading, paused])
  // An error of another query says nothing about this one.
  return { snapshot: state.snapshot, error: loading ? undefined : state.error, loading, refresh }
}

function usagePage(search: string) {
  const raw = new URLSearchParams(search).get("page") ?? ""
  const n = Number(raw)
  return /^\d+$/.test(raw) && n > 1 && Number.isSafeInteger((n - 1) * SIZE) ? n - 1 : 0
}

function History({ hash, rawSearch, admin }: { hash: string; rawSearch: string; admin?: boolean }) {
  const { locale, t } = useI18n()
  const time = useTime()
  const [auto, setAuto] = React.useState(() => [15, 30, 60].includes(Number(readPref(AUTO))) ? Number(readPref(AUTO)) : 0)
  const { active } = sessionMode(hash)
  const [live, reloadLive] = React.useReducer(n => n + 1, 0)
  const [sessionsRefresh, reloadSessions] = React.useReducer(n => n + 1, 0)
  const [liveBusy, setLiveBusy] = React.useState(false)
  const [sessionsBusy, setSessionsBusy] = React.useState(false)
  const [filter, setFilter] = React.useState<Filter>(() => parseUsageFilter(rawSearch))
  const [page, setPage] = React.useState(() => usagePage(rawSearch))
  // Every period ends today. A refresh or another filter finds out which day that is.
  const [now, setNow] = React.useState(() => new Date())
  const renew = () => setNow(new Date())
  const [seen, setSeen] = React.useState(rawSearch)
  if (seen !== rawSearch) {
    const next = parseUsageFilter(rawSearch)
    setSeen(rawSearch)
    setPage(usagePage(rawSearch))
    // A space typed at the end of the search is not in the address.
    setFilter(filter.query.trim() === next.query ? { ...next, query: filter.query } : next)
    renew()
  }
  const scroller = React.useRef<HTMLDivElement>(null)
  const expensive = React.useRef<HTMLButtonElement>(null)
  const query = useDebounced(filter.query.trim())
  // The month of one key is the month that the page of the keys counts.
  const keyMonth = filter.range === "month" && !!filter.key && !filter.uncounted
  const clock = keyMonth ? UTC : time.zone
  const bounds = React.useMemo(() => rangeDayBounds(filter.range, now, clock), [filter.range, now, clock])
  const queryString = React.useMemo(() => buildUsageParams(filter, query, page, clock, bounds), [filter, query, page, clock, bounds])
  // A personal-key session cannot list keys; the rows' own keys stand in.
  const listedKeys = usePortal<{ keys: Key[] }>(hasPortalKey() ? null : "/portal/api/keys", 0, validKeys)
  const limits = usePortal<{ limits: Limit[] }>(hasPortalKey() ? null : "/portal/api/me/limits", 0, validLimits)
  const shownLimits = useLastGood(limits)?.limits
  const monthlyLimits = tightestLimits(shownLimits)
  const pausedLimits = shownLimits?.filter(spendingPaused) ?? []
  const spendPaused = pausedLimits.length > 0
  const zeroDefault = spendPaused && pausedLimits.every(r => r.layer === "everyone")
  // The names of the models are read once. No page, order or filter changes them.
  const catalog = usePortal<Catalog>("/portal/api/models", 0, validCatalog)
  const { snapshot, error: failure, loading, refresh } = useHistory(auto, queryString, active, () => { renew(); limits.reload() })

  // What was read for another selection is never shown under this one, and
  // neither are the rows of another page or order.
  const typing = filter.query.trim() !== query
  const error = typing ? undefined : failure
  const current = !typing && !catalog.loading && snapshot && selectionOf(snapshot.queryKey) === selectionOf(queryString) ? snapshot.usage : undefined
  const listed = snapshot?.queryKey === queryString ? current : undefined
  const display = React.useMemo(() => publicNames(catalog.data, current?.slot_names, t("people.webSearch")), [catalog.data, current, t])
  const rows = React.useMemo(() => listed?.recent.map(r => record(r, display)) ?? [], [listed, display])
  const mostExpensive = React.useMemo(() => current?.most_expensive ? record(current.most_expensive, display) : null, [current, display])
  const summary = current?.summary
  const matched = current?.matched ?? current?.recent.length ?? 0
  const panel = usePanelAddress("record", { search: active ? "" : rawSearch, scroller, ready: !!listed })
  const lastPage = Math.max(0, Math.ceil(matched / SIZE) - 1)
  // A link may outlive its page, and so may a page when a new day has begun.
  // Correct it when the list is ready, leaving the selected request alone
  // until the reader returns to the list.
  if (seen === rawSearch && !active && !panel.id && listed && !loading && !error && page > lastPage) setPage(lastPage)
  React.useEffect(() => {
    if (active || panel.id || !window.history || usagePage(window.location.search) === page) return
    const url = new URL(window.location.href)
    if (page) url.searchParams.set("page", String(page + 1))
    else url.searchParams.delete("page")
    window.history.replaceState(window.history.state, "", url)
    window.dispatchEvent(new Event("popstate"))
  }, [active, panel.id, page])
  const buckets = React.useMemo(
    () => (current?.buckets ?? []).map(b => ({
      ...dailyPoint(b, display), tokens: b.tokens ?? null,
      // An hour has the reader's clock, also after a clock change.
      label: isDay(b.day) || !b.time ? b.day : hourTime(b.time, time.zone),
    })),
    [current, display, time.zone],
  )

  const change = (values: Partial<Filter>) => {
    const next = { ...filter, ...values }
    setPage(0)
    renew()
    setFilter(next)
    if (!window.history?.replaceState) return
    const pathname = window.location?.pathname && window.location.pathname !== "/" ? window.location.pathname : "/usage"
    const address = pathname + serializeUsageSearch(next, window.location?.search || "")
    if ((window.location?.pathname || "") + (window.location?.search || "") === address) return
    window.history.replaceState(window.history.state ?? null, "", address)
    // The shell holds the address too. Without this a record would open over an older list.
    window.dispatchEvent(new Event("popstate"))
  }
  const { searchRef, clear } = useSearchReset(() => change(initial))
  const choose = (range: Range) => change({ range, uncounted: undefined })
  const toggleSort = (field: SortBy) => {
    const currentSort = filter.sort ?? "time"
    const currentDir = filter.dir ?? "desc"
    const nextDir: SortDir = currentSort === field ? (currentDir === "desc" ? "asc" : "desc") : "desc"
    change({ sort: field, dir: nextDir })
  }
  const filtered = filter.range !== initial.range || !!(filter.model || filter.client || filter.key || filter.failed || filter.estimated || query || filter.uncounted)
  const totalCalls = summary?.calls ?? matched
  const totalFailed = summary?.unsuccessful ?? 0
  const state = error ? "error" : !current ? "loading" : totalCalls ? "ready" : "empty"

  const modelOptions = [...new Set([filter.model, ...(snapshot?.usage.choices?.models ?? rows.map(r => r.model))])].filter(Boolean).sort()
  const clientOptions = [...new Set([filter.client, ...(snapshot?.usage.choices?.clients ?? rows.map(r => r.client))])].filter(Boolean).sort()
  const seenKeys = snapshot?.usage.choices?.keys ?? rows.filter(r => r.key_id).map(r => ({ id: r.key_id!, name: r.key || r.key_id! }))
  const keyGroups = groupedKeyOptions(listedKeys.data?.keys, seenKeys, filter.key, t("usage.key_unnamed"))

  const statItems: StatStripItem[] = []
  if (summary) {
    const notes = costNotes(summary, t, locale)
    statItems.push(
      { label: t("usage.spent"), value: knownTotal(summary), sub: notes.length ? notes.map(note => <span key={note} className="block">{note}</span>) : undefined },
      { label: t("usage.calls"), value: totalCalls.toLocaleString(locale) },
      { label: t("usage.not_ok"), value: totalFailed.toLocaleString(locale) },
    )
  }
  const unranked = summary?.unranked_rows ?? 0
  if (mostExpensive || unranked > 0) {
    statItems.push({
      label: t("usage.most_expensive"),
      value: mostExpensive ? (
        <Button
          ref={expensive}
          type="button"
          variant="link"
          data-testid="most-expensive-jump"
          aria-label={t("usage.most_expensive_open")}
          // On a phone its touch area is higher than the line of the other values.
          className="h-auto p-0 text-inherit underline-offset-4 max-md:-my-2"
          aria-haspopup="dialog"
          onClick={() => panel.select(mostExpensive.request_id, "summary")}
        >
          {requestCost(mostExpensive, t)}
        </Button>
      ) : "—",
      sub: <>
        {mostExpensive && <p>{mostExpensive.model || t("usage.other")}</p>}
        {unranked > 0 && <p className="text-warning" data-testid="usage-unranked">{t("usage.excluded", unranked.toLocaleString(locale))}</p>}
      </>,
    })
  }

  function switchView(nextId: string) {
    const selected = active ? "tasks" : "requests"
    if (!nextId || nextId === selected) return
    if (typeof window === "undefined") return
    if (active && backFromList(window.history?.state ?? null) && window.history?.back) {
      window.history.back()
      return
    }
    const url = new URL(window.location.href)
    if (active) url.searchParams.delete("view")
    else url.searchParams.set("view", "sessions")
    if (active) window.history?.replaceState?.(null, "", url)
    else window.history?.pushState?.({ sessionList: true }, "", url)
    if (typeof window.dispatchEvent === "function") {
      window.dispatchEvent(typeof PopStateEvent === "function" ? new PopStateEvent("popstate") : new Event("popstate"))
    }
  }

  const custom = !active && !!filter.uncounted
  const periodControl = <PeriodMenu value={custom ? "" : periods[filter.range]} options={ranges.map(r => periods[r])}
    choose={id => { const range = ranges.find(r => periods[r] === id); if (range) choose(range) }} text={custom ? t("traces.custom") : undefined} />
  const options = (values: (string | undefined)[], label: (value: string) => string) => values.flatMap(value => value ? [{ value, label: label(value) }] : [])
  const fields: FilterField[] = [
    { id: "model", kind: "choice", label: t("usage.model"), value: filter.model, options: options(modelOptions, value => value), mono: true },
    { id: "client", kind: "choice", label: t("usage.client"), value: filter.client, options: options(clientOptions, value => clientName(value, t)) },
    // A key is chosen by its ID. A revoked one says so, and a name that several keys have has the start of the key.
    { id: "key", kind: "choice", label: t("usage.key"), value: filter.key, options: [...keyGroups.ungrouped, ...keyGroups.active].map(k => ({ value: k.id, label: k.label }))
      .concat(keyGroups.revoked.map(k => ({ value: k.id, label: k.label, note: t("usage.keys_revoked") }))) },
    { id: "failed", kind: "flag", label: t("usage.failed"), value: filter.failed ? "1" : "", on: t("usage.failed") },
  ]
  if (!filter.uncounted) fields.push({ id: "estimated", kind: "flag", label: t("usage.estimatedOnly"), value: filter.estimated ? "1" : "", on: t("usage.estimatedOnly") })
  const readSessions = () => { renew(); reloadLive(); reloadSessions() }

  return (
    <PortalPage ref={scroller} testId="usage-page" title={t("nav.usage")} refresh={active ? { busy: liveBusy || sessionsBusy, onClick: readSessions } : {
      busy: loading || limits.loading || catalog.loading || !!catalog.refreshing,
      onClick: () => { refresh(); catalog.reload(); reloadLive() },
      every: demoVersion ? undefined : { seconds: auto, choices: [15, 30, 60], change: n => { setAuto(n); writePref(AUTO, String(n)) } },
    }}>
      {!hasPortalKey() && (
        <PortalTabs
          tabs={[
            { id: "requests", label: t("sessions.requests") },
            { id: "tasks", label: t("sessions.tasks") },
          ]}
          active={active ? "tasks" : "requests"}
          onChange={switchView}
          label={t("sessions.view")}
        />
      )}
      {!active && (spendPaused || monthlyLimits.length > 0) && (
        // On a phone the page of the limits says it, and only a pause stands here too.
        <p className={cn("mb-5 flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground", !spendPaused && "max-md:hidden")} data-testid="usage-monthly-limit">
          <span>
            {zeroDefault ? t("connect.zeroDefault") : spendPaused ? t("connect.spending_paused") : t("usage.limit_left", monthlyLimits.map(l => {
              const limit = formatCurrencyMoney(l.limit / 1e6, l.currency)
              return l.remaining == null ? t("usage.limit_unknown", limit) : t("usage.limit_of", formatCurrencyMoney(l.remaining / 1e6, l.currency), limit)
            }).join(" · "))}
          </span>
          <a href="/connect" className="inline-flex items-center text-primary underline-offset-4 hover:underline">{t("usage.limit_link")}</a>
        </p>
      )}
      {active ? (
        <div className="space-y-4">
          <LiveSessions scope="portal" refresh={live} onPauseChange={reloadSessions} onBusy={setLiveBusy} />
          <Sessions
            scope="portal"
            period={rangeDayBounds(filter.range, now, time.zone)}
            periodControl={periodControl}
            refresh={sessionsRefresh}
            onPauseChange={reloadLive}
            onBusy={setSessionsBusy}
            inlineRequest={(step) => <StepDetails step={step} admin={admin} />}
          />
        </div>
      ) : (
        <section className="space-y-5 wrap-anywhere max-md:space-y-3" aria-busy={loading || state === "loading"} data-state={state}>
          <ListFilters period={periodControl} fields={fields}
            search={<SearchBox fill inputRef={searchRef} label={t("usage.search")} value={filter.query} onChange={query => change({ query })} />}
            change={(id, value) => change({ [id]: id === "failed" || id === "estimated" ? value === "1" : value })}
            clear={() => change({ model: "", client: "", key: "", failed: false, estimated: false })}
            plain={t("traces.showAny")} action={!listed ? t("traces.showAny") : matched === 1 ? t("traces.showOne") : t("traces.show", matched.toLocaleString(locale))} />
          {filter.uncounted && <p className="flex flex-wrap items-center gap-x-3 text-muted-foreground" data-testid="usage-uncounted">
            {t("usage.uncounted", time.minute(filter.uncounted.from), time.minute(filter.uncounted.to))}
            <Button variant="link" className="px-0" onClick={clear}>{t("usage.clear")}</Button>
          </p>}
          {listed && !!error && <p className="text-warning">{t("usage.stale")}</p>}
          {!!error && (listed || !current) && <PortalErrorView error={error} retry={refresh} />}
          {!!catalog.error && <PortalErrorView error={catalog.error} retry={catalog.reload} />}
          {!current && !error && <>
            <p role="status" className="text-muted-foreground">{t("usage.reading")}</p>
            <PortalLoading />
          </>}
          {keyMonth && (
            <p className="text-muted-foreground">
              {t("usage.key_month", dayText(bounds.from, locale, "heading"))}
            </p>
          )}
          {/* The days here are the reader's, so this month can start at another time than on the other pages. */}
          {filter.range === "month" && !keyMonth && !filter.uncounted && current?.month_start && Date.parse(current.month_start) !== startOfDay(bounds.from, clock) && (
            <p className="text-muted-foreground" data-testid="usage-limits-month">{t("usage.limits_month", time.minute(current.month_start))}</p>
          )}
          {current && (totalCalls ? <>
            {statItems.length > 0 && <StatStrip aboveList items={statItems} />}
            {buckets.length > 0 && <Trend buckets={buckets} zone={zoneNames((current.buckets ?? []).flatMap(b => b.time ?? []), clock)} />}
          </> : <PortalEmpty title={t("usage.empty")}>
            <p>{t(filtered ? "usage.empty_hint" : "usage.empty_period")}</p>
            {filtered && !filter.uncounted && <Button variant="outline" onClick={clear}>{t("usage.clear")}</Button>}
            <Button asChild><a href="/connect">{t("nav.connect")}</a></Button>
          </PortalEmpty>)}
          <div>
            {!!totalCalls && <Heading level={2}>{t("usage.recent")} <ZoneNote at={rows.map(r => r.date)} />
              {!listed && !error && <span role="status" className="text-xs font-normal text-muted-foreground"> · <span className="whitespace-nowrap">{t("usage.reading_page")}</span></span>}
            </Heading>}
            {!!totalCalls && !!error && !listed && <PortalErrorView error={error} retry={refresh} />}
            <Requests
              rows={rows}
              pending={totalCalls && !listed && !error ? Math.min(SIZE, Math.max(1, matched - page * SIZE)) : 0}
              admin={admin}
              sort={filter.sort ?? "time"}
              dir={filter.dir ?? "desc"}
              onSort={toggleSort}
              panel={panel}
              mostExpensive={mostExpensive}
              expensive={expensive}
              display={display}
              waiting={!listed && !error}
            />
            <Pager total={matched} size={SIZE} page={page} onPage={setPage} />
          </div>
        </section>
      )}
    </PortalPage>
  )
}

export default function UsagePage({ hash, admin }: Partial<PageProps>) {
  const rawSearch = resolveUsageSearch(hash)
  const effectiveHash = `#usage${rawSearch ? `?${rawSearch}` : ""}`
  return <History hash={effectiveHash} rawSearch={rawSearch} admin={admin} />
}
