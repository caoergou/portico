import * as React from "react"

import { GuardrailNotice } from "@/components/guardrail-alert"
import { Heading } from "@/components/heading"
import { PeriodMenu } from "@/components/period-menu"
import { PortalErrorView, PortalPage } from "@/components/portal"
import { callerText, validServiceAccount } from "@/components/service-account"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { clientName } from "@/lib/client-name"
import { useTime } from "@/lib/time-zone"
import { displayCurrency } from "@/lib/currency"
import { hasPortalKey, PortalError, requestId, usePortal } from "@/lib/portal"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { signInURL } from "@/lib/session"
import { showStartup } from "./setup/data"
import { StartupGuide } from "./setup/guide"
import { MembersCard, SpendCard, StatusLine } from "./overview/cards"
import { FlowSankey, Running, TestsLink, Unsent, type Tests } from "./overview/flow-sankey"
import { overviewModels } from "./overview/model-colors"
import { validImpact } from "./status/data"
import { validVerdict } from "./status/health"
import { SpendChart } from "./overview/spend-chart"
import { dayText, utcToday } from "@/lib/time"
import { PENDING_URL, pendingCount, validPending, type Pending } from "@/lib/pending"
import {
  buildSankey,
  formatCount,
  limitsToday,
  memberMonths,
  nextReset,
  overviewGroupNames,
  PENDING_CHANGED,
  presetRange,
  PRESETS,
  rangeChoice,
  rangeFromSearch,
  rangeSearch,
  validBudget,
  validOverviewStatus,
  type FlowStats,
  type Measure,
  type Overview,
  type OverviewStatus,
  type Range,
  type Requester,
  type Sankey,
} from "./overview/overview-data"

const REQUESTERS = ["group", "user", "client"] as const
const MEASURES = ["calls", "usd"] as const
const STATUS_URL = "/admin/api/overview/status"

type Answer = { query: string; overview: Overview; flows: FlowStats }

// A background refresh keeps old data in both reads. Once one returns, its
// partner is still stale, so keep showing the last complete pair until both settle.
function rangeAnswer(previous: Answer | null, query: string, refreshing: boolean, overview?: Overview, flows?: FlowStats) {
  if (refreshing && previous) return previous
  if (!overview || !flows) return previous?.query === query ? null : previous
  if (previous?.query === query && previous.overview === overview && previous.flows === flows) return previous
  return { query, overview, flows }
}

// A missing series cannot be treated as a quiet period. Leave trend validation
// to SpendChart so that one malformed bucket does not hide other statistics.
const validOverview = (data: Overview) => Number.isFinite(data?.calls) && Array.isArray(data.by_person) &&
  Array.isArray(data.by_capability) && Array.isArray(data.by_group) &&
  Array.isArray(data.service_accounts_needing_owner) && validBudget(data.budget)
const validFlows = (data: FlowStats) => Array.isArray(data?.flows) && Array.isArray(data.accounts) &&
  data.flows.every((f) => validServiceAccount(f?.service_account)) && Array.isArray(data.failovers) && Array.isArray(data.alerts) && data.alerts.every(validImpact) &&
  (data.health_verdict === undefined || validVerdict(data.health_verdict))

function readError({ error, reload }: { error: Error | null; reload: () => void }, index: number) {
  return error && <PortalErrorView key={index} error={error} retry={reload} />
}

export default function OverviewPage({ hash }: { hash: string }) {
  const { t, locale } = useI18n()
  const { utc } = useTime()
  const [requester, setRequester] = React.useState<Requester>("group")
  const [measure, setMeasure] = React.useState<Measure>("calls")
  const [showAll, setShowAll] = React.useState(false)
  const [guideDone, setGuideDone] = React.useState<boolean>()

  const [turn, redraw] = React.useReducer((n: number) => n + 1, 0)
  React.useEffect(() => {
    const onPop = () => redraw()
    window.addEventListener("popstate", onPop)
    return () => window.removeEventListener("popstate", onPop)
  }, [])
  React.useEffect(() => {
    redraw()
  }, [hash])

  const today = utcToday(new Date())
  const range = rangeFromSearch(window.location.search, today)
  const choice = rangeChoice(range, today)
  const query = rangeSearch(range)

  React.useEffect(() => {
    if (window.location.search !== query) window.history.replaceState(null, "", window.location.pathname + query)
  }, [query])

  const setRange = (next: Range) => {
    const to = window.location.pathname + rangeSearch(next)
    if (to === window.location.pathname + window.location.search) return
    window.history.pushState(null, "", to)
    redraw()
  }

  // 仅前两个区间接口随日期切换刷新；轻量状态投影 /admin/api/overview/status 与 /admin/api/pending（与侧栏共享缓存键）。
  const overview = usePortal<Overview>(`/admin/api/overview${query}`, 0, validOverview)
  const flows = usePortal<FlowStats>(`/admin/api/stats/flows${query}`, 0, validFlows)
  const statusRead = usePortal<OverviewStatus>(STATUS_URL, 0, validOverviewStatus)
  const pendingRead = usePortal<Pending>(PENDING_URL, 0, validPending)
  const { reload: reloadStatus } = statusRead
  const { reload: reloadPending } = pendingRead
  // The summary that was here when the status last answered or a decision was made.
  const [ready, setReady] = React.useState<Answer | null>(null)
  const [older, setOlder] = React.useState<Overview>()
  const outdate = React.useEffectEvent(() => setOlder(ready?.overview))
  React.useEffect(() => {
    const onPendingChanged = () => { outdate(); reloadStatus(); reloadPending() }
    window.addEventListener?.(PENDING_CHANGED, onPendingChanged)
    return () => window.removeEventListener?.(PENDING_CHANGED, onPendingChanged)
  }, [reloadStatus, reloadPending])
  const expired = [overview, flows, statusRead, pendingRead].some(({ error }) => error instanceof PortalError && error.status === 401)
  React.useEffect(() => {
    if (expired) window.location.replace(signInURL(window.location.pathname + window.location.search))
  }, [expired])

  const error = overview.error ?? flows.error
    const refreshing = !!(overview.refreshing || flows.refreshing)
  const next = expired || error ? null : rangeAnswer(ready, query, refreshing, overview.data, flows.data)
  if (next !== ready) setReady(next)
  if (statusRead.data && next && older !== next.overview) setOlder(next.overview)

  // What was reached today is not a fact about tomorrow, also while nobody touches the page.
  const reset = nextReset(ready?.overview)
  React.useEffect(() => {
    if (reset === undefined) return
    const timer = setTimeout(redraw, Math.min(reset - Date.now() + 1000, 2 ** 31 - 1))
    return () => clearTimeout(timer)
  }, [reset, turn]) // A timer cannot wait for longer than 24 days, so each turn sets the next one.

  const accounts = statusRead.data?.accounts ?? null
  const people = statusRead.data?.people ?? null
  const groups = statusRead.data?.groups ?? null

  const sankey = React.useMemo(
    () =>
      ready
        ? buildSankey(ready.flows, ready.overview.by_person, requester, measure, {
            other: t("overview.flow.other"),
            noGroup: t("overview.flow.no_group"),
            groupUnknown: t("overview.flow.group_unknown"),
            unknownClient: t("overview.flow.unknown_client"),
            client: (name) => clientName(name, t),
            service: (user, service_account) => callerText({ user, service_account }, undefined, t),
            adminGroup: t("overview.flow.admin_group"),
            group: overviewGroupNames(groups, t("overview.flow.admin_group"), t("people.defaultGroup"),
              [t("overview.flow.other"), t("overview.flow.no_group"), t("overview.flow.group_unknown")],
              ready.flows.flows.filter((flow) => !flow.group_unknown).map((flow) => flow.group)),
            unattributed: t("overview.flow.unattributed"),
          })
        : null,
    [ready, requester, measure, groups, t],
  )

  const chartModels = React.useMemo(
    () => (ready ? overviewModels(ready.overview.daily ?? [], ready.flows.flows ?? []) : []),
    [ready],
  )

  function reloadRange() {
    overview.reload()
    flows.reload()
  }

  if (expired) return null

  // Only the status is read again after a decision. Once it has answered, an alert
  // that it leaves out is not taken from the older reads, nor when it cannot be read
  // any more. A summary that was read since then stands in for it.
  const summary = statusRead.data || ready?.overview === older ? undefined : ready
  const guardrailAlert = statusRead.data ? statusRead.data.guardrail_alert : summary?.overview.guardrail_alert ?? summary?.flows.guardrail_alert
  // The gateway's /admin/api/pending is the single count shared with the sidebar badge.
  const actionableCount = pendingCount(pendingRead.data)
  const inboxUnknown = (!pendingRead.loading || !!pendingRead.error) && actionableCount === null
  const inboxCount = actionableCount ?? 0

  const days = [...new Set([range.from, range.to])].map((day) => dayText(day, locale, "axis")).join(" – ")
  const guide = ready?.query === query && !hasPortalKey() && showStartup(range, today, guideDone)
    ? <StartupGuide finished={guideDone} onFinish={setGuideDone} />
    : null
  const tests = ready ? { count: ready.flows.probes, from: ready.overview.from, to: ready.overview.to } : undefined
  const hasCalls = !!(ready && ready.overview.calls > 0)

  return (
    <PortalPage
      testId="overview-page"
      title={t("nav.home")}
      status={ready && (ready.query !== query || refreshing) ? <span role="status">{t("shell.loading")}</span> : utc ? undefined : t("time.utc_days")}
      refresh={{ busy: refreshing || overview.loading || flows.loading, onClick: () => { reloadRange(); reloadStatus(); reloadPending() } }}
      actions={<PeriodMenu value={choice === "custom" ? "" : choice} options={PRESETS} choose={(preset) => setRange(presetRange(preset, today))}
        text={days} full={days} calendar={{ days: range, today, choose: setRange }} className="max-md:min-w-0" />}
    >
      <div className="flex flex-col gap-5">
        {!ready && !error && <OverviewSkeleton />}
        {error && (
          <Card>
            <CardContent className="flex flex-col items-start gap-3">
              <p className="text-sm font-semibold">{t("overview.error_title")}</p>
              <p className="text-muted-foreground text-sm">{error instanceof PortalError && error.status === 400 ? t("overview.error_range") : t("shell.error_next")}</p>
              {requestId(error) && <p className="text-muted-foreground font-mono text-xs">{t("shell.request_id", requestId(error))}</p>}
              <Button variant="outline" onClick={reloadRange}>
                {t("shell.retry")}
              </Button>
            </CardContent>
          </Card>
        )}
        {readError(statusRead, 0)}
        {!statusRead.error && readError(pendingRead, 1)}
        <GuardrailNotice alert={guardrailAlert} />
        {ready && sankey && (
          <>
            <StatusLine overview={ready.overview} flows={ready.flows} accounts={accounts} routes={statusRead.data} inboxCount={inboxCount} inboxUnknown={inboxUnknown} />
            {guide}
          </>
        )}
        {ready && sankey && (
          ready.overview.calls === 0 ? !guide && (
            <section className="py-12 text-center">
              <p className="text-sm font-semibold">{t("overview.empty_title")}</p>
              <p className="text-muted-foreground mt-1 text-sm">{t("overview.empty_next")}</p>
            </section>
          ) : (
            <>
              <div className="grid gap-6 lg:grid-cols-10">
                <SpendCard overview={ready.overview} flows={ready.flows} range={ready.overview} />
                <section className="space-y-3 lg:col-span-7">
                  <div>
                    <Heading level={2}>{t(ready.overview.bucket === "week" ? "overview.chart.weekly_title" : "overview.chart.title")} · {displayCurrency()}</Heading>
                    <p className="text-xs text-muted-foreground">{t("overview.chart.subtitle")}</p>
                  </div>
                  <SpendChart days={ready.overview.daily} bucket={ready.overview.bucket} models={chartModels} />
                </section>
              </div>
              {hasCalls && (
                <MembersCard
                  overview={ready.overview}
                  people={people}
                  months={memberMonths(ready.overview, limitsToday(ready.overview))}
                  monthZone={ready.overview.budget.month_timezone}
                  groups={groups}
                  showAll={showAll}
                  onShowAll={() => setShowAll(true)}
                />
              )}
              <RequestRoutes
                served={ready.flows.served_by ?? []}
                sankey={sankey}
                tests={tests}
                chart={
                  <>
                    <div className="flex flex-wrap gap-2">
                      <ToggleGroup
                        type="single"
                        variant="outline"
                        value={requester}
                        onValueChange={(value) => value && setRequester(value as Requester)}
                        onKeyDown={(event) => selectOnArrow(event.currentTarget, REQUESTERS, requester, event.key, setRequester)}
                        aria-label={t("overview.flow.requester_label")}
                      >
                        <ToggleGroupItem value="group">{t("overview.flow.by_group")}</ToggleGroupItem>
                        <ToggleGroupItem value="user">{t("overview.flow.by_user")}</ToggleGroupItem>
                        <ToggleGroupItem value="client">{t("overview.flow.by_client")}</ToggleGroupItem>
                      </ToggleGroup>
                      <ToggleGroup
                        type="single"
                        variant="outline"
                        value={measure}
                        onValueChange={(value) => value && setMeasure(value as Measure)}
                        onKeyDown={(event) => selectOnArrow(event.currentTarget, MEASURES, measure, event.key, setMeasure)}
                        aria-label={t("overview.flow.measure_label")}
                      >
                        <ToggleGroupItem value="calls">{t("overview.flow.measure_calls")}</ToggleGroupItem>
                        <ToggleGroupItem value="usd">{t("overview.flow.measure_usd")}</ToggleGroupItem>
                      </ToggleGroup>
                    </div>
                    <FlowSankey model={sankey} measure={measure} models={chartModels} outside={Math.max(0, ready.overview.calls - sankey.served - sankey.running - sankey.unsent.reduce((n, c) => n + c.calls, 0))}
                      tests={tests} />
                  </>
                }
                single={(name, calls) => t("overview.flow.single", name, formatCount(calls, locale))}
              />
            </>
          )
        )}
      </div>
    </PortalPage>
  )
}

// The chart is worth its space only when requests were spread over two or more
// providers. With one, a sentence says the same; requests that reached no
// provider, and administrators' tests, are named either way.
export function RequestRoutes({ served, sankey, tests, chart, single }: {
  served: { name: string; calls: number }[]
  sankey: Sankey
  tests?: Tests
  chart: React.ReactNode
  single: (name: string, calls: number) => string
}) {
  const { t } = useI18n()
  if (served.length >= 2) {
    return (
      <section data-testid="overview-routes" className="space-y-3">
        <div>
          <Heading level={2}>{t("overview.flow.title")}</Heading>
          <p className="text-xs text-muted-foreground">{t("overview.flow.subtitle")}</p>
        </div>
        {chart}
      </section>
    )
  }
  if (!served.length && !sankey.running && !sankey.unsent.length && !tests?.count) return null
  return (
    <section data-testid="overview-routes" className="space-y-1 text-sm text-muted-foreground">
      {served.length === 1 && <p>{single(served[0].name, served[0].calls)}</p>}
      <Running count={sankey.running} period={tests} />
      <Unsent unsent={sankey.unsent} period={tests ? { from: tests.from, to: tests.to } : undefined} />
      {!!tests?.count && <p><TestsLink tests={tests} /></p>}
    </section>
  )
}

function OverviewSkeleton() {
  const { t } = useI18n()
  return (
    <div className="flex flex-col gap-4" aria-busy="true" aria-label={t("shell.loading")}>
      <Skeleton className="h-8 w-64" />
      <div className="grid gap-4 lg:grid-cols-10">
        <Skeleton className="h-40 lg:col-span-3" />
        <Skeleton className="h-40 lg:col-span-7" />
      </div>
      <Skeleton className="h-80" />
      <Skeleton className="h-40" />
    </div>
  )
}
