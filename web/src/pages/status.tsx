import * as React from "react"

import { CountFilter } from "@/components/filters"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalPage } from "@/components/portal"
import { neighbors, SidePanel, usePanelAddress, usePanelRows, type Panel } from "@/components/side-panel"
import { GuardrailNotice } from "@/components/guardrail-alert"
import { callerText, ServiceAccountName } from "@/components/service-account"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Time, ZoneNote } from "@/components/time"
import { useI18n } from "@/i18n"
import { clientName, clientPart } from "@/lib/client-name"
import { providerSummary } from "@/lib/pending"
import { countdown, exactDuration } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { useLastGood, usePortal } from "@/lib/portal"
import { causeKey, formatCount, LINK, recordsPath, type Account } from "./overview/overview-data"
import { LiveSessions } from "./sessions/control"
import { accountsPath, alertGroups, alertProvider, eventCostText, filtered, filters, tracePath, type Alert, type Filter, type RequestEvent, type Snapshot } from "./status/data"
import { PausedAccount } from "./status/paused-account"
import { HealthHistory } from "./status/history"
import { LiveStrip } from "./status/live-strip"
import { heldEvents, useStatusEvents } from "./status/poll"
import { ProviderHealth } from "./status/upstreams"
import type { HealthVerdict } from "./status/health"
import { AlertText, HealthLine } from "./status/verdict"
import { Outcome } from "./traces/detail"

const MAX_RECENT_EVENTS = 10

/** What keeps requests away from a provider now, those that members feel first. */
export function Alerts({ alerts, verdict }: { alerts: Alert[]; /** Carries whether a provider has all its models off. */ verdict?: HealthVerdict }) {
  const { t } = useI18n()
  const [tick, setTick] = React.useState<{ alerts: Alert[]; elapsed: number }>({ alerts, elapsed: 0 })
  const groups = React.useMemo(() => alertGroups(alerts), [alerts])
  const hasCountdown = alerts.some((a) => a.remaining_seconds > 0)

  React.useEffect(() => {
    if (!hasCountdown) return
    const started = Date.now()
    let timer: ReturnType<typeof setInterval> | undefined
    function update() {
      setTick({ alerts, elapsed: Math.max(0, Math.floor((Date.now() - started) / 1000)) })
    }
    function resume() {
      clearInterval(timer)
      if (!document.hidden) {
        update()
        timer = setInterval(update, 1000)
      }
    }
    resume()
    document.addEventListener("visibilitychange", resume)
    return () => {
      document.removeEventListener("visibilitychange", resume)
      clearInterval(timer)
    }
  }, [alerts, hasCountdown])

  const elapsed = tick.alerts === alerts ? tick.elapsed : 0

  if (!alerts.length) return null
  return (
    <section aria-label={t("status.health")} data-testid="status-alerts" className="text-sm">
      <div className="flex flex-wrap items-baseline gap-2">
        <Heading level={2}>{t("status.health")}</Heading>
        <span className="text-muted-foreground tabular-nums">{groups.length}</span>
      </div>
      <ul className="divide-y">
        {groups.map((group, i) => {
          const a = group[0]
          if (group.length > 1) {
            return <li key={`paused:${a.connection}`} className="py-3"><PausedAccount alerts={group} elapsed={elapsed} /></li>
          }
          const remaining = Math.max(0, a.remaining_seconds - elapsed)
          return (
            <li key={i} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 py-3 wrap-anywhere">
              <AlertText alert={a} provider={verdict?.providers.find(p => p.connection === a.connection)} left={a.remaining_seconds > 0 && <span className="tabular-nums" data-remaining={remaining}> · {t("status.remaining", countdown(remaining))}</span>} />
              <span className="flex flex-wrap items-center gap-x-4 gap-y-2">
                {/* A failed test can be the reason too. */}
                <a href={recordsPath({ status: "error", ...(a.model && { model: a.model }) })} data-testid="status-alert-traces" className={`${LINK} text-xs`}>{t("status.view_errors")}</a>
                <Button asChild variant="outline" size="sm"><a href={alertProvider(a)}>{t("status.troubleshoot")}</a></Button>
              </span>
            </li>
          )
        })}
      </ul>
    </section>
  )
}

export function EventList({ events: latest, panel }: Pick<Snapshot, "events"> & { panel?: Panel }) {
  const { t, locale } = useI18n()
  const [filter, setFilter] = React.useState<Filter>("all")
  const [local, setLocal] = React.useState("")
  const control = panel ?? { id: local, select: setLocal }
  // The list refreshes by itself. While a failure is open, it and its neighbors
  // stay as they were, also when a refresh was already on its way at the click.
  const [pinned, setPinned] = React.useState<RequestEvent[]>()
  const held = heldEvents(pinned, latest, control.id)
  if (held !== pinned) setPinned(held)
  const events = held ?? latest
  const matched = filtered(events, filter)
  const rows = matched.slice(0, MAX_RECENT_EVENTS)
  const ids = rows.map((row) => row.request_id)
  const current = events.find((row) => row.request_id === control.id)
  const opener = usePanelRows(ids, control)
  function open(id: string) {
    setPinned(events)
    control.select(id)
  }
  const cost = (e: RequestEvent) => eventCostText(e, t)
  const member = (e: RequestEvent) => e.user_name || (e.user ? t("request.former_member") : "")
  // A filter earns its row only when the events are of more than one kind.
  const kinds = new Set(events.map((e) => e.kind))
  const countFor = (key: Filter) => key === "all" ? events.length : events.filter((e) => e.kind === key).length
  return (
    <>
      {kinds.size > 1 && <CountFilter className="mb-3" value={filter} choose={setFilter} options={filters.map((id) => ({ id, label: t(`status.${id}`), count: formatCount(countFor(id), locale) }))} />}
      {!events.length ? null : !rows.length ? (
        <div className="flex flex-wrap items-center gap-3 py-4 text-sm">
          <span>{t("status.no_match")}</span>
          <Button variant="outline" onClick={() => setFilter("all")}>{t("status.reset")}</Button>
        </div>
      ) : (
        <>
        <ZoneNote at={rows.map((row) => row.time)} />
        <ul className="divide-y">
          {rows.map((row) => (
            <li key={row.request_id}>
              <Button variant="ghost" data-row-main="" data-request-id={row.request_id}
                className={`grid h-auto w-full grid-cols-12 gap-x-3 gap-y-1 rounded-none border-0 px-0 py-2.5 text-left font-normal whitespace-normal ${row === current ? "bg-sidebar-accent!" : ""}`}
                {...opener.row(row.request_id)} onClick={() => open(row.request_id)}>
                <span className="col-span-7 min-w-0 lg:col-span-4">
                  <span data-row-title="" className="block font-medium">{t(`status.${row.kind}`)}</span>
                  {/* Canceled is a result here, which the row says already. */}
                  {row.cause && row.cause !== "canceled" && <span className="block text-xs text-muted-foreground">{t(causeKey(row.cause, true))}</span>}
                  <Time form="list" value={row.time} className="text-muted-foreground text-xs tabular-nums" />
                </span>
                <span className="col-span-7 row-start-2 min-w-0 wrap-anywhere lg:col-span-4 lg:row-auto">
                  <span className="block font-mono text-xs">{row.model}</span>
                  <span className="text-muted-foreground block truncate text-xs">
                    {[row.service_account ? callerText(row, undefined, t) : member(row), clientPart(row.client, t)].filter(Boolean).join(" · ")}
                  </span>
                  <span title={row.request_id} className="text-muted-foreground block truncate font-mono text-xs">{row.request_id}</span>
                </span>
                <span className="col-span-5 col-start-8 row-start-1 text-right lg:col-span-2 lg:col-start-auto lg:row-auto">
                  <Outcome status={row.status} cause={row.cause} />
                </span>
                <span className="col-span-5 min-w-0 text-right wrap-anywhere tabular-nums lg:col-span-2">
                  {cost(row)}
                </span>
              </Button>
            </li>
          ))}
        </ul>
        </>
      )}
      <SidePanel panel={control} kind="record" title={t("status.details")}
        description={control.id} returnFocus={opener.find}
        navigation={neighbors(ids, control.id, t("status.prev"), t("status.next"))}>
        {!current ? <div data-awaits-list="">
          <PortalEmpty title={t("status.missing")} description={t("status.missingHint")}>
            <a className={LINK} href={tracePath(control.id)}>{t("status.trace")}</a>
          </PortalEmpty>
        </div> : <>
          <p className="mb-4 text-muted-foreground">{t("status.id")}<span className="block font-mono text-foreground select-all">{current.request_id}</span></p>
          <dl className="grid grid-cols-3 gap-3 border-y py-4">
            <dt className="text-muted-foreground">{t("status.when")}</dt><dd className="col-span-2 text-right tabular-nums"><Time value={current.time} /></dd>
            <dt className="text-muted-foreground">{t("status.event")}</dt><dd className="col-span-2 text-right">{t(`status.${current.kind}`)}</dd>
            <dt className="text-muted-foreground">{t("status.model")}</dt><dd className="col-span-2 text-right font-mono">{current.model || t("status.unknown")}</dd>
            {current.user && <><dt className="text-muted-foreground">{t("status.member")}</dt><dd className="col-span-2 text-right">
              {current.service_account ? <ServiceAccountName id={current.user} account={current.service_account} /> : member(current)}
            </dd></>}
            {current.client && <><dt className="text-muted-foreground">{t("status.client")}</dt><dd className="col-span-2 text-right">{clientName(current.client, t)}</dd></>}
            <dt className="text-muted-foreground">{t("status.result")}</dt><dd className="col-span-2 text-right"><Outcome status={current.status} cause={current.cause} /></dd>
            {current.cause && <><dt className="text-muted-foreground">{t("status.cause")}</dt><dd className="col-span-2 text-right">{t(causeKey(current.cause))}</dd></>}
            <dt className="text-muted-foreground">{t("status.bill")}</dt><dd className="col-span-2 text-right tabular-nums">{cost(current)}</dd>
          </dl>
          <Heading level={3} className="mt-5 mb-3">{t("status.attempts")}</Heading>
          {!current.attempts.length && <p className="text-muted-foreground">{t("status.no_attempts")}</p>}
          <ol className="divide-y">
            {current.attempts.map((a, i) => (
              <li key={i} className="flex items-baseline gap-3 py-3 tabular-nums">
                <span className="text-muted-foreground">{i + 1}</span>
                <div className="min-w-0 flex-1">{a.name || t("status.account")}
                  <div className="mt-1 text-xs"><Outcome status={a.status} /> {a.http_status ? `HTTP ${a.http_status}` : null}{a.failure_class ? ` · ${t(causeKey(a.failure_class, true))}` : null}</div>
                </div>
                <span>{exactDuration(a.latency_ms, locale, t)}</span>
              </li>
            ))}
          </ol>
          <a className={`${LINK} mt-5`} href={tracePath(current.request_id)}>{t("status.trace")}</a>
        </>}
      </SidePanel>
    </>
  )
}

type AccountsPayload = { connections: Account[] }
const validAccounts = (data?: AccountsPayload): data is AccountsPayload => Array.isArray(data?.connections)

type People = { people: { user: string; name: string }[] }
const validPeople = (data?: People): data is People => Array.isArray(data?.people)

export default function StatusPage() {
  const { t, locale } = useI18n()
  const time = useTime()
  const [attempt, setAttempt] = React.useState(0)
  const answer = useStatusEvents(attempt)
  const accounts = usePortal<AccountsPayload>(accountsPath, 0, validAccounts)
  const people = usePortal<People>("/admin/api/directory/names", 0, validPeople)
  const directory = useLastGood(people)
  const snapshot = answer?.snapshot
  const pending = answer?.attempt !== attempt
  const state = answer?.state === "ready" && !answer.snapshot.events.length ? "empty" : answer?.state ?? "loading"
  const refresh = () => {
    if (!pending) {
      setAttempt(n => n + 1)
      accounts.reload()
      people.reload()
    }
  }
  const scroller = React.useRef<HTMLDivElement>(null)
  const panel = usePanelAddress("request", { scroller, ready: !!snapshot })
  const button = React.useRef<HTMLButtonElement>(null)
  const focused = React.useRef<HTMLElement | null>(null)
  React.useLayoutEffect(() => {
    // A request can age out of the list, or a successful retry remove the
    // alert. Leave keyboard focus on a usable control in that case.
    if (focused.current && !focused.current.isConnected && document.activeElement === document.body) {
      button.current?.focus({ preventScroll: true })
    }
  }, [answer])

  const names = React.useMemo(() => new Map(directory?.people.map((p) => [p.user, p.name || p.user])), [directory])
  const accountNames = React.useMemo(() => {
    const map = new Map<string, string>()
    const byModel = new Map<string, Set<string>>()
    for (const conn of accounts.data?.connections ?? []) {
      map.set(conn.id, conn.name)
      for (const dep of conn.deployments ?? []) {
        map.set(dep.id, conn.name)
        const set = byModel.get(dep.public_model) ?? new Set<string>()
        set.add(conn.name)
        byModel.set(dep.public_model, set)
      }
    }
    for (const [model, names] of byModel) {
      if (!map.has(model) && names.size > 0) map.set(model, [...names].join(" / "))
    }
    return map
  }, [accounts.data])

  // The gateway decides every alert and its impact; the page only shows them.
  const allAlerts = snapshot?.alerts ?? []
  // "No problems" also needs the event list: an unread list is not a quiet day.
  const quiet = !!snapshot && !snapshot.events.length && answer?.state === "ready"
  const connList = accounts.data?.connections
  const { noProviders, noRoutes, untested } = providerSummary(snapshot?.health_verdict, connList)

  return (
    <PortalPage
      ref={scroller}
      testId="status-page"
      state={state}
      title={t("nav.status")}
      status={snapshot && <span className="tabular-nums">{t("status.updated", time.clock(snapshot.as_of))}</span>}
      refresh={{ ref: button, busy: pending, disabled: !answer, onClick: refresh }}
      onFocusCapture={e => { focused.current = e.target as HTMLElement }}
      onBlurCapture={e => { if (e.relatedTarget) focused.current = null }}
    >
      <div className="space-y-8">
        <GuardrailNotice alert={snapshot?.guardrail_alert} />
        {snapshot && <Alerts alerts={allAlerts} verdict={snapshot.health_verdict} />}
        {!allAlerts.length && <section data-testid="status-health-overview" className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-sm tabular-nums">
          {!snapshot ? (
            <span className="text-muted-foreground">{t("shell.loading")}</span>
          ) : noProviders ? (
            <>
              <StatusDot tone="muted" label={<span className="font-semibold">{t("overview.status.no_providers")}</span>} />
              <a href="/vendors/new" className={LINK}>{t("models.newAccount")}</a>
            </>
          ) : noRoutes ? (
            <>
              <StatusDot tone="muted" label={<span className="font-semibold">{t("overview.status.no_models")}</span>} />
              <a href="/vendors" className={LINK}>{t("overview.status.publish_models")}</a>
            </>
          ) : (
            <HealthLine verdict={snapshot.health_verdict} healthy={<StatusDot
              tone="ok"
              label={
                <span className="font-semibold">
                  {t(untested ? "setup.testedHealthy" : "status.healthy")}
                  {quiet && <span className="font-normal text-muted-foreground">{t("status.quiet")}</span>}
                </span>
              }
            />} />
          )}
          {untested && snapshot?.health_verdict?.state === "healthy" && <span>{t("setup.someUntested")}</span>}
        </section>}

        {!answer && (
          <div aria-busy="true" aria-label={t("shell.loading")} className="space-y-4">
            <Skeleton className="h-24" />
            <Skeleton className="h-20" />
          </div>
        )}
        {answer?.state === "error" && (
          <div role="alert" className="space-y-3 text-sm">
            <p>{snapshot ? t("status.stale", time.full(snapshot.as_of)) : t("status.failed")}</p>
            {answer.requestId && <p className="font-mono text-xs wrap-anywhere select-all">{t("shell.request_id", answer.requestId)}</p>}
            <Button data-testid="retry-events" aria-disabled={pending} onClick={refresh}>{t("shell.retry")}</Button>
          </div>
        )}
        <ProviderHealth verdict={snapshot?.health_verdict} />
        <LiveStrip refresh={attempt} />
        <LiveSessions scope="admin" refresh={attempt} names={names} compact />
        <HealthHistory refresh={attempt} accountNames={accountNames} />
        {snapshot && (
          <section>
            {snapshot.events.length > 0 && <div className="mb-3 flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
              <div className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                <Heading level={2}>{t("status.recent_events")}</Heading>
                <span className="text-xs text-muted-foreground">{t("status.recent_window_24h")}</span>
                {snapshot.events.length > MAX_RECENT_EVENTS && <span className="text-xs text-muted-foreground">
                  {t("status.recent_window", MAX_RECENT_EVENTS, snapshot.truncated ? `${formatCount(snapshot.events.length, locale)}+` : formatCount(snapshot.events.length, locale))}
                </span>}
              </div>
              <a className={`${LINK} text-xs`} href={recordsPath({})}>{t("status.open_traces")}</a>
            </div>}
            {snapshot.truncated && <p className="text-warning mb-3 text-xs">{t("status.cut", snapshot.events.length)}</p>}
            <EventList events={snapshot.events} panel={panel} />
          </section>
        )}
      </div>
    </PortalPage>
  )
}
