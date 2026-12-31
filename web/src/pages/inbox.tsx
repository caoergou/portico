import { ProviderChanges, ReviewPanel, useProviderChanges, useReviewInbox } from "./provider-changes"
import * as React from "react"
import { ArrowRight, CheckCircle2 } from "lucide-react"

import { GuardrailAlert } from "@/components/guardrail-alert"
import { Heading } from "@/components/heading"
import { usePageLeave } from "@/lib/use-page-leave"
import { focusWriteError, PortalEmpty, PortalErrorView, PortalLoading, PortalPage } from "@/components/portal"
import { panelId, SidePanel, usePanelAddress } from "@/components/side-panel"
import { StatusDot } from "@/components/status-dot"
import { UserPicker } from "@/components/user-picker"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { useI18n } from "@/i18n"
import { namedZone, UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { money } from "@/lib/currency"
import { demoMessage, originMismatch, PortalError, portalJSON, responseError, portalFetch, usePortal } from "@/lib/portal"
import { withInboxReturn } from "@/lib/inbox-return"
import { memberPath } from "@/lib/routes"
import { signInURL } from "@/lib/session"
import { cn } from "@/lib/utils"
import { PENDING_URL, missingRateCodes, pendingCount, ratelessModels, unknownWatchKinds, unpricedModels, validPending, type Pending } from "@/lib/pending"
import { AccessRequests, DecidedRequests, DeclineDialog } from "./inbox/approvals"
import { MissingRate, unpricedEffect } from "./models/facts"
import { ApiError, postJSON } from "./overview/api"
import {
  capabilityLabel,
  failingRoutes,
  formatCount,
  groupLabel,
  LINK,
  PENDING_CHANGED,
  type AccessRequest,
  type Account,
  type Drift,
  type NearBudget,
  type Routes,
  type ServiceOwnerPending,
} from "./overview/overview-data"
import { formatPoolMicros, grantPath, groupPoolMeters, validBudgetPools, validServices, type BudgetPool, type PoolMeter, type Service, type ServiceDirectory } from "./people/data"
import { ServiceReviewInfo } from "./people/service-review"
import { activeServiceOwners } from "./people/service-writes"
import { routeState, StateDot } from "./status/verdict"

const REQUESTS_URL = "/admin/api/requests?status=pending"
const DRIFT_URL = "/admin/api/drift"
const ACCOUNTS_URL = "/admin/api/connections"
const ROUTES_URL = "/admin/api/channels"
const PEOPLE_URL = "/admin/api/people"
const SERVICES_URL = "/admin/api/service-accounts"
const OVERVIEW_URL = "/admin/api/overview"
const VENDOR_FILTER_URL = (id: string) => `/vendors?${new URLSearchParams({ connection: id })}`

type InboxPerson = {
  user: string
  name: string
  email?: string
  groups?: string[] | null
  admin?: boolean
  disabled?: string
}

type InboxDirectory = { connections: Account[] }
type InboxRequests = { requests: AccessRequest[] }
type InboxDrift = { drifted: Record<string, Omit<Drift, "key">> }
type InboxPeople = { people: InboxPerson[] }

type InboxOverview = {
  service_accounts_needing_owner?: ServiceOwnerPending[]
  budget?: { near_budget?: NearBudget[]; month_timezone?: string }
}

type Confirm = { kind: "drift"; key: string; pending?: string }


async function transferService({ id, revision }: Service, owner: string): Promise<void> {
  const res = await portalFetch(`/admin/api/service-accounts/${encodeURIComponent(id)}/transfer`, {
    method: "POST",
    credentials: "same-origin",
    headers: { Accept: "application/json", "Content-Type": "application/json" },
    body: JSON.stringify({ revision, owner }),
  })
  if (!res.ok) throw responseError(res)
  const result = await res.json().catch(() => null)
  if (result?.id !== id || result.owner !== owner || !Number.isSafeInteger(result.revision) || result.revision <= revision) throw responseError(res)
}

type TakeBack = { name: string; capability: string }
type Failure = { error: PortalError; newer: boolean; takeBack?: TakeBack }

// No answer, a broken one, or one from a proxy that lost the gateway: the change may be made.
const unclear = ({ status }: PortalError) => status < 300 || status === 502 || status === 504

function DecisionFailure({ failure: { error, newer, takeBack }, ref }: { failure: Failure; ref?: React.Ref<HTMLDivElement> }) {
  const { t } = useI18n()
  if (originMismatch(error)) return <PortalErrorView ref={ref} error={error} />
  const message = demoMessage(error.code)
    ?? (newer ? "inbox.drift_newer"
      : error.status === 400 || error.status === 404 ? "overview.pending.failed_changed"
      : unclear(error) ? (takeBack ? "inbox.takeBackUnclear" : "inbox.unclear")
      : "overview.pending.failed")
  const args = takeBack && message === "inbox.takeBackUnclear" ? [takeBack.name, takeBack.capability] : []
  return <div ref={ref} tabIndex={ref ? -1 : undefined} role="alert" className="rounded-lg border border-destructive/30 bg-destructive-soft px-4 py-3 text-sm text-destructive">
    <p>{t(message, ...args)}</p>
    {error.requestId && <p className="mt-1 font-mono text-xs">{t("shell.request_id", error.requestId)}</p>}
  </div>
}

type PoolAlert = { pool: BudgetPool; worst: PoolMeter }

function PoolAlertSection({ alerts }: { alerts: PoolAlert[] }) {
  const { t, locale } = useI18n()
  if (alerts.length === 0) return null
  const adminGroup = t("overview.flow.admin_group")
  return (
    <section data-testid="inbox-pools" className="space-y-5">
      <div className="space-y-1">
        <div className="flex items-baseline gap-2">
          <Heading level={2}>{t("inbox.section.pools")}</Heading>
          <span className={alerts.some((a) => a.worst.tone === "destructive") ? "text-xs font-semibold tabular-nums text-destructive" : "text-xs font-semibold tabular-nums text-warning"}>
            {formatCount(alerts.length, locale)}
          </span>
        </div>
        <p className="text-xs text-muted-foreground">{t("inbox.watch_hint")}</p>
      </div>
      <ul className="divide-y border-y">
        {alerts.map(({ pool, worst }) => (
          <li key={pool.group_id} className="flex flex-wrap items-center justify-between gap-3 py-3">
            <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
              <span className="font-semibold text-foreground">{pool.name || groupLabel(pool.group_id, adminGroup)}</span>
              <StatusDot
                tone={worst.tone === "destructive" ? "danger" : "warn"}
                className={worst.tone === "destructive" ? "text-xs text-destructive tabular-nums" : "text-xs text-warning tabular-nums"}
                label={`${t(`people.${worst.period}`)} · ${Math.round(worst.pct)}%`}
              />
              <span className="w-full text-xs text-muted-foreground tabular-nums">
                {formatPoolMicros(worst.usedMicros, pool.shared_pool_currency)} / {formatPoolMicros(worst.capMicros, pool.shared_pool_currency)}
              </span>
            </div>
            <Button asChild variant="outline">
              <a
                data-testid="inbox-jump-budget"
                href={withInboxReturn(`/people?groups&budget=${encodeURIComponent(pool.group_id)}&mode=pool`)}
              >
                {t("inbox.viewPools")}
                <ArrowRight />
              </a>
            </Button>
          </li>
        ))}
      </ul>
    </section>
  )
}

export default function InboxPage() {
  const { t, locale } = useI18n()
  const time = useTime()
  const requests = usePortal<InboxRequests>(REQUESTS_URL)
  const drift = usePortal<InboxDrift>(DRIFT_URL)
  const directory = usePortal<InboxDirectory>(ACCOUNTS_URL)
  const routes = usePortal<Routes>(ROUTES_URL)
  const people = usePortal<InboxPeople>(PEOPLE_URL)
  const services = usePortal<ServiceDirectory>(SERVICES_URL, 0, validServices)
  const overview = usePortal<InboxOverview>(OVERVIEW_URL)
  const pools = usePortal<{ pools: BudgetPool[] }>("/admin/api/budget-pools", 0, validBudgetPools)
  const pendingRead = usePortal<Pending>(PENDING_URL, 0, validPending)
  const pending = pendingRead.data
  const watching = pending?.watch.some(i => i.kind === "provider_change")
  const search = typeof window === "undefined" ? "" : window.location.search
  const linkedChange = panelId(search, "providerChange")
  // A specific notice wins, even while it loads. Remove the other field
  // before either panel creates the list entry for Back.
  React.useLayoutEffect(() => {
    const params = new URLSearchParams(search)
    if (!params.has("history") || !params.has("providerChange")) return
    const url = new URL(window.location.href)
    url.searchParams.delete(linkedChange ? "history" : "providerChange")
    window.history.replaceState(window.history.state, "", url)
  }, [search, linkedChange])
  const reviews = useProviderChanges(undefined, !!(linkedChange || watching ||
    pending?.actionable.some(i => i.kind === "provider_change") || pending?.unknown.includes("provider_change")))
  const [notice, say] = React.useState<{ text: string; approved?: AccessRequest; decided?: boolean; unchanged?: boolean } | null>(null)
  const setNotice = React.useCallback((text: string | null) => say(text ? { text } : null), [])
  const noticeBox = React.useRef<HTMLDivElement>(null)
  // The row of a decided request goes away with the focus.
  React.useEffect(() => { if (notice?.decided) noticeBox.current?.focus() }, [notice])
  const page = React.useRef<HTMLDivElement>(null)
  const content = React.useRef<HTMLElement>(null)
  const reviewInbox = useReviewInbox(reviews, pendingRead.reload, setNotice, page)
  const historyTrigger = React.useRef<HTMLButtonElement>(null)
  const driftTrigger = React.useRef<HTMLButtonElement | null>(null)
  const driftSubmitted = React.useRef(false)
  const historyPanel = usePanelAddress("history", { scroller: page, ready: !pendingRead.loading && !requests.loading && !drift.loading })
  const showHistory = !reviewInbox.panel.id && historyPanel.id === "1"
  const [historyLoaded, setHistoryLoaded] = React.useState(showHistory)
  if (showHistory && !historyLoaded) setHistoryLoaded(true)
  const history = usePortal<InboxRequests>(showHistory || historyLoaded ? "/admin/api/requests" : null)

  const coreReads = [requests, drift, directory, routes, pendingRead]
  const auxReads = [people, services, overview, pools]
  const allReads = showHistory || historyLoaded ? [...coreReads, ...auxReads, history] : [...coreReads, ...auxReads]
  const expired = allReads.some(({ error }) => error instanceof PortalError && error.status === 401)
  React.useEffect(() => {
    if (expired) window.location.replace(signInURL(window.location.pathname + window.location.search))
  }, [expired])

  const [confirm, setConfirm] = React.useState<Confirm | null>(null)
  const [noteDrafts, setNoteDrafts] = React.useState<Record<string, string>>({})
  const [declining, setDeclining] = React.useState<AccessRequest>()
  const declineTrigger = React.useRef<HTMLElement>(null)
  const [busy, setBusy] = React.useState(false)
  usePageLeave("inbox", busy && (confirm || declining) ? go => {
    if (window.confirm(t("people.leaveSaving"))) go()
  } : undefined, "dialog")
  const [failure, setFailure] = React.useState<Failure | null>(null)
  const [ownerDrafts, setOwnerDrafts] = React.useState<Record<string, string>>({})
  const [ownerError, setOwnerError] = React.useState<{ id: string; error: unknown } | null>(null)

  const peopleByUser = React.useMemo(
    () => new Map((people.data?.people ?? []).map((p) => [p.user, p])),
    [people.data],
  )

  const activeOwners = React.useMemo(
    () => activeServiceOwners(people.data?.people ?? []),
    [people.data],
  )

  const nameOf = (user: string) => peopleByUser.get(user)?.name || user

  const waiting = React.useMemo(
    () => requests.data?.requests.filter((r) => r.status === "pending") ?? null,
    [requests.data],
  )

  const accounts = directory.data?.connections ?? null

  const driftList = React.useMemo(
    () =>
      drift.data?.drifted
        ? Object.entries(drift.data.drifted).map(([key, value]) => ({ ...value, key }))
        : null,
    [drift.data],
  )

  const failing = React.useMemo(() => failingRoutes(routes.data), [routes.data])

  const unpriced = React.useMemo(() => unpricedModels(routes.data), [routes.data])
  const rateless = React.useMemo(() => ratelessModels(routes.data), [routes.data])
  const unpricedNames = React.useMemo(() => new Set(unpriced.map((m) => m.public_model)), [unpriced])
  // A model that is both unpriced and missing a rate is one actionable item in GET /admin/api/pending.
  const ratelessOnly = React.useMemo(() => rateless.filter((m) => !unpricedNames.has(m.public_model)), [rateless, unpricedNames])
  const ratesUnknown = routes.data?.missing_rate_unknown === true

  const ownersNeeded = React.useMemo(() => {
    const map = new Map<string, ServiceOwnerPending>()
    for (const item of overview.data?.service_accounts_needing_owner ?? []) {
      map.set(item.id, item)
    }
    for (const sa of services.data?.service_accounts ?? []) {
      // The overview may have seen an offboarding after the account list was read.
      if (sa.needs_owner && !sa.disabled) map.set(sa.id, { id: sa.id, name: sa.name, owner: sa.owner })
      else if (sa.disabled || (sa.owner && sa.owner !== map.get(sa.id)?.owner)) map.delete(sa.id)
    }
    return [...map.values()]
  }, [overview.data, services.data])

  const nearBudget = overview.data?.budget?.near_budget ?? []
  const monthZone = namedZone(overview.data?.budget?.month_timezone ?? UTC)

  const poolAlerts = React.useMemo(() => {
    const out: PoolAlert[] = []
    for (const pool of pools.data?.pools ?? []) {
      const meters = groupPoolMeters(pool)
      const hot = meters.filter((m) => m.tone !== "success").sort((a, b) => b.pct - a.pct)
      if (hot.length > 0) out.push({ pool, worst: hot[0] })
    }
    return out.sort((a, b) => b.worst.pct - a.worst.pct)
  }, [pools.data])

  const poolStatusByGroup = React.useMemo(() => {
    const map = new Map<string, { group_id: string; name: string; pct: number; tone: "success" | "warning" | "destructive" }>()
    for (const pool of pools.data?.pools ?? []) {
      const meters = groupPoolMeters(pool)
      if (!meters.length) continue
      const worst = meters.slice().sort((a, b) => b.pct - a.pct)[0]
      map.set(pool.group_id, { group_id: pool.group_id, name: pool.name || pool.group_id, pct: worst.pct, tone: worst.tone })
    }
    return map
  }, [pools.data])

  const historyItems = React.useMemo(
    () => (history.data?.requests ?? []).filter((r) => r.status !== "pending"),
    [history.data],
  )

  if (expired) return null

  const amount = (value: number, currency: string) =>
    money(value, currency || "USD")

  const guardrail = routes.data?.guardrail_alert
  const badgeCount = pendingCount(pendingRead.data)
  const pendingUnknown = (pendingRead.data !== undefined || !!pendingRead.error) && badgeCount === null
  const watchUnknown = unknownWatchKinds(pendingRead.data)
  const initialLoading = coreReads.every((r) => r.loading && !r.data && !r.error)
  const coreSettled = waiting !== null && driftList !== null && accounts !== null && routes.data !== undefined && pendingRead.data !== undefined
  const approvalCount = services.data?.requests?.length ??
    pendingRead.data?.actionable.filter(item => item.kind === "service_account_request").length ?? 0
  const auxSettled = !overview.loading && !services.loading && !pools.loading
  const hasAnyError = coreReads.some((r) => !!r.error)
  const isZero =
    coreSettled &&
    auxSettled &&
    !hasAnyError &&
    !watching && badgeCount === 0 &&
    watchUnknown.length === 0 &&
    !guardrail &&
    approvalCount === 0 &&
    waiting.length === 0 &&
    driftList.length === 0 &&
    failing.length === 0 &&
    unpriced.length === 0 &&
    ratelessOnly.length === 0 &&
    !ratesUnknown &&
    ownersNeeded.length === 0 &&
    nearBudget.length === 0 &&
    poolAlerts.length === 0

  function readAgain() {
    reviews.reload()
    for (const read of allReads) read.reload()
    window.dispatchEvent(new Event(PENDING_CHANGED))
  }

  function refreshAll() {
    setNotice(null)
    readAgain()
  }

  function startConfirm(next: Confirm) {
    driftSubmitted.current = false
    setConfirm(next)
    setFailure(null)
    setNotice(null)
  }

  function cancelConfirm() {
    driftSubmitted.current = false
    setConfirm(null)
    setFailure(null)
  }

  // The trigger or notice can go with its row; keep the focus in the Inbox.
  function restoreFocus(...targets: (HTMLElement | null | undefined)[]) {
    const target = targets.find((element) => element?.isConnected)
    if (target) return target.focus()
    if (content.current?.isConnected) content.current.focus({ preventScroll: true })
    else if (historyTrigger.current?.isConnected) historyTrigger.current.focus()
  }

  async function run(action: () => Promise<void>, versioned = false, takeBack?: TakeBack) {
    setBusy(true)
    setFailure(null)
    try {
      await action()
      setConfirm(null)
    } catch (err: unknown) {
      const error = err instanceof ApiError ? err : new ApiError(0, "")
      setFailure({ error, newer: versioned && error.status === 409, takeBack })
      // The lists say what is true now.
      if (unclear(error)) readAgain()
    } finally {
      setBusy(false)
    }
  }

  async function decide(request: AccessRequest, approve: boolean, note: string) {
    setNotice(null)
    await postJSON<Pick<AccessRequest, "id" | "status">>(`/admin/api/requests/${encodeURIComponent(request.id)}`, { approve, note },
      (r) => r?.id === request.id && r.status === (approve ? "approved" : "rejected"))
    setNoteDrafts((prev) => Object.fromEntries(Object.entries(prev).filter(([id]) => id !== request.id)))
    setDeclining(undefined)
    say({ text: t(approve ? "inbox.approvedNotice" : "inbox.rejectedNotice", nameOf(request.user), capabilityLabel(request.capability)), decided: true, approved: approve ? request : undefined })
    requests.reload()
    overview.reload()
    if (historyLoaded) history.reload()
    window.dispatchEvent(new Event(PENDING_CHANGED))
  }

  // The approval stays in the history. Only the access that it gave is removed, not what the
  // member had before or got from somebody else since.
  async function takeBack(request: AccessRequest) {
    const taken = await portalJSON<{ revoked: boolean }>(grantPath(request, request.id), { method: "DELETE", validate: (r) => r?.revoked === true })
      .catch((error: unknown) => { if (error instanceof ApiError && error.status === 404) return null; throw error })
    say({ text: t(taken ? "inbox.takenBackNotice" : "inbox.nothingTakenBack", nameOf(request.user), capabilityLabel(request.capability)), decided: true, unchanged: !taken })
  }

  async function assignServiceOwner(saId: string, owner: string) {
    const fullSa = services.data?.service_accounts.find((item) => item.id === saId)
    if (!fullSa || fullSa.disabled || !Number.isSafeInteger(fullSa.revision)
      || !ownersNeeded.some((sa) => sa.id === saId && sa.owner === fullSa.owner)
      || !activeOwners.some((a) => a.user === owner) || busy) return
    setNotice(null)
    setOwnerError(null)
    setFailure(null)
    setBusy(true)
    try {
      await transferService(fullSa, owner)
      setNotice(t("inbox.ownerAssignedNotice", fullSa.name, peopleByUser.get(owner)?.name || owner))
      services.reload()
      overview.reload()
      window.dispatchEvent(new Event(PENDING_CHANGED))
    } catch (error) {
      setOwnerError({ id: saId, error })
    } finally {
      setBusy(false)
    }
  }

  // It allows the version that is on the page. When that one is gone, portalFetch reads the list again.
  async function approveDrift(entry: Drift) {
    setNotice(null)
    const [server, ...tool] = entry.key.split("/") // the name of a tool can have a slash
    try {
      await postJSON(`/admin/api/drift/${encodeURIComponent(server)}/${encodeURIComponent(tool.join("/"))}`, { pending: entry.pending })
    } catch (err: unknown) {
      if (err instanceof ApiError && (err.status === 404 || err.status === 409)) setConfirm(null)
      throw err
    }
    drift.reload()
    overview.reload()
    window.dispatchEvent(new Event(PENDING_CHANGED))
  }

  const accountNames = new Map((accounts ?? []).map((a) => [a.id, a.name]))
  const visibleErrors = allReads.filter(
    (r) =>
      r.error && !(showHistory && r === history) &&
      !(
        r === services &&
        r.error instanceof PortalError &&
        (r.error.status === 403 || r.error.status === 404)
      ),
  )

  const historyButtonLabel = history.data !== undefined
    ? t("inbox.historyShow", formatCount(historyItems.length, locale))
    : t("inbox.historyShowIdle")

  const hasActionableGroup =
    !!guardrail ||
    pendingUnknown ||
    !!badgeCount ||
    approvalCount > 0 ||
    (waiting !== null && waiting.length > 0) ||
    failing.length > 0 ||
    unpriced.length > 0 ||
    ratelessOnly.length > 0
  const hasWatchGroup =
    watching ||
    watchUnknown.length > 0 ||
    (driftList !== null && driftList.length > 0) ||
    ownersNeeded.length > 0 ||
    nearBudget.length > 0

  const confirmingDrift = confirm?.kind === "drift"
    ? driftList?.find((e) => e.key === confirm.key && e.pending === confirm.pending)
    : undefined

  const driftSection = driftList && driftList.length > 0 && (
    <section data-testid="inbox-drift" className="space-y-3 border-t pt-4">
      <div className="flex items-baseline gap-2">
        <Heading level={3}>{t("inbox.section.drift")}</Heading>
        <span className="text-xs font-semibold tabular-nums text-warning">{formatCount(driftList.length, locale)}</span>
      </div>
      <ul className="divide-y border-y">
        {driftList.map((entry) => (
          <li key={entry.key} className="flex flex-col gap-3 py-3 md:flex-row md:items-start md:justify-between">
            <div className="min-w-0 flex-1 space-y-1">
              <code className="font-mono text-xs font-semibold text-foreground">{entry.key}</code>
              <p className="text-sm text-muted-foreground">{t("overview.pending.drift", entry.key)}</p>
            </div>
            <Button type="button" variant="outline" className="shrink-0" data-testid={`inbox-drift-allow-${entry.key}`}
              aria-haspopup="dialog" disabled={busy}
              onClick={(e) => { driftTrigger.current = e.currentTarget; startConfirm({ kind: "drift", key: entry.key, pending: entry.pending }) }}>
              {t("overview.pending.allow_version")}
            </Button>
          </li>
        ))}
      </ul>
    </section>
  )

  return (
    <PortalPage
      ref={page}
      testId="inbox-page"
      title={t("nav.inbox")}
      state={initialLoading ? "loading" : isZero ? "empty" : "ready"}
      refresh={{ busy: initialLoading, onClick: refreshAll }}
      actions={
        <Button ref={historyTrigger} type="button" variant="outline" aria-haspopup="dialog"
          aria-expanded={showHistory} onClick={() => historyPanel.select(showHistory ? "" : "1")}>
          {historyButtonLabel}
        </Button>
      }
    >
      <section ref={content} tabIndex={-1} aria-label={t("nav.inbox")} data-testid="inbox-content" className="flex flex-col gap-6 outline-none focus-visible:ring-2 focus-visible:ring-ring">
        <ReviewPanel inbox={reviewInbox} accounts={accounts} />
        {visibleErrors.map((read, idx) => (
          <PortalErrorView key={idx} error={read.error} retry={read.reload} message={read === drift ? t("inbox.drift_unread") : undefined} />
        ))}
        {ratesUnknown && <p role="status" data-testid="inbox-rates-unknown" className="text-sm text-warning">{t("inbox.rates_unknown")}</p>}

        {notice && (
          <div
            ref={noticeBox}
            role="status"
            tabIndex={-1}
            data-testid="inbox-notice"
            className={cn("flex flex-wrap items-center gap-x-3 gap-y-1 rounded-lg border px-4 py-2.5 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring",
              notice.unchanged ? "bg-muted" : "border-success/30 bg-success-soft text-success")}
          >
            <span className="inline-flex min-w-0 items-center gap-2 wrap-anywhere">{!notice.unchanged && <CheckCircle2 aria-hidden className="size-4 shrink-0" />}{notice.text}</span>
            {notice.approved && <Button type="button" variant="link" className="h-auto px-0" data-testid="inbox-take-back" disabled={busy}
              onClick={() => run(() => takeBack(notice.approved!), false, { name: nameOf(notice.approved!.user), capability: capabilityLabel(notice.approved!.capability) })}>{t("inbox.takeBack")}</Button>}
          </div>
        )}

        {failure && !confirmingDrift && !declining && <DecisionFailure failure={failure} />}

        {initialLoading && <PortalLoading />}

        {hasActionableGroup && (
          <div className="space-y-5" data-testid="inbox-actionable">
            <div className="space-y-1">
              <div className="flex items-baseline gap-2">
                <Heading level={2}>{t("inbox.group.actionable")}</Heading>
                {badgeCount !== null && <span data-testid="inbox-actionable-count" className="text-xs font-semibold tabular-nums text-muted-foreground">{formatCount(badgeCount, locale)}</span>}
              </div>
              <p className="text-xs text-muted-foreground">{t("inbox.actionable_hint")}</p>
            </div>
            {pendingUnknown && (
              <p role="status" data-testid="inbox-pending-unknown" className="text-sm text-warning">
                {t("inbox.banner_unknown")}
              </p>
            )}
            <GuardrailAlert alert={guardrail} />
            {approvalCount > 0 && (
              <a className={LINK + " flex items-center gap-2 border-t pt-4"} data-testid="inbox-sa-approvals"
                href={withInboxReturn("/people?services")}>
                {t("people.serviceApplications", approvalCount)}
                <ArrowRight aria-hidden className="size-4" />
              </a>
            )}
            {waiting && waiting.length > 0 && (
              <AccessRequests requests={waiting} people={peopleByUser} summaries={routes.data?.model_summaries} pools={poolStatusByGroup} busy={busy}
                approve={(request) => run(() => decide(request, true, ""))}
                decline={(request, trigger) => { declineTrigger.current = trigger; setFailure(null); setNotice(null); setDeclining(request) }} />
            )}

            <ProviderChanges inbox={reviewInbox} accounts={accounts} watch={false} />
            {failing.length > 0 && (
              <section data-testid="inbox-routes" className="space-y-3 border-t pt-4">
                <div className="flex items-baseline gap-2">
                  <Heading level={3}>{t("inbox.section.routes")}</Heading>
                  <span className="text-xs font-semibold tabular-nums text-warning">{formatCount(failing.length, locale)}</span>
                </div>
                <ul className="divide-y border-y">
                  {failing.map((route) => {
                    const status = routes.data?.channel_status?.[route.id]
                    const connectionId = status?.connection_id || route.connection_id || ""
                    const label = (connectionId && accountNames.get(connectionId)) || route.name || route.id
                    const modelName = route.public_model || route.model
                    const href = connectionId ? VENDOR_FILTER_URL(connectionId) : "/vendors"
                    return (
                      <li
                        key={route.id}
                        className="flex flex-wrap items-center justify-between gap-3 py-3"
                      >
                        <div className="flex min-w-0 flex-wrap items-center gap-3">
                          <span className="font-semibold text-foreground">{label}</span>
                          {modelName && <code className="font-mono text-xs text-muted-foreground">{modelName}</code>}
                          <span className="text-xs"><StateDot state={route.enabled ? routeState(status?.state) : "disabled"} /></span>
                        </div>
                        <Button asChild variant="outline">
                          <a href={withInboxReturn(href)}>
                            {t("inbox.check_vendor")}
                            <ArrowRight />
                          </a>
                        </Button>
                      </li>
                    )
                  })}
                </ul>
              </section>
            )}

            {unpriced.length > 0 && (
              <section data-testid="inbox-unpriced" className="space-y-3 border-t pt-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-baseline gap-2">
                    <Heading level={3}>{t("inbox.section.unpriced")}</Heading>
                    <span className="text-xs font-semibold tabular-nums text-warning">{formatCount(unpriced.length, locale)}</span>
                  </div>
                  <Button asChild variant="link" className="px-0"><a href={withInboxReturn("/models?show=unpriced")}>{t("inbox.show_unpriced")}</a></Button>
                </div>
                <ul className="divide-y border-y">
                  {unpriced.map((model) => {
                    return (
                      <li key={model.public_model} data-unpriced-model={model.public_model} className="flex flex-wrap items-center justify-between gap-3 py-3">
                        <div className="min-w-0 flex-1 basis-60 space-y-1">
                          <code className="font-mono text-sm font-semibold wrap-anywhere text-foreground">{model.public_model}</code>
                          <p className="text-xs text-warning">{unpricedEffect(t, model.unpriced_effect) || t("models.unpriced")}</p>
                          <MissingRate currency={missingRateCodes(model)} link={withInboxReturn("/settings")} />
                        </div>
                        <Button asChild variant="link" className="px-0"><a href={withInboxReturn("/models/" + encodeURIComponent(model.public_model))}>{t("models.setPrice")}</a></Button>
                      </li>
                    )
                  })}
                </ul>
              </section>
            )}

            {ratelessOnly.length > 0 && (
              <section data-testid="inbox-rates" className="space-y-3 border-t pt-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-baseline gap-2">
                    <Heading level={3}>{t("inbox.section.rates")}</Heading>
                    <span className="text-xs font-semibold tabular-nums text-warning">{formatCount(ratelessOnly.length, locale)}</span>
                  </div>
                  <Button asChild variant="link" className="px-0"><a href={withInboxReturn("/settings")}>{t("member.setRate")}</a></Button>
                </div>
                <ul className="divide-y border-y">
                  {ratelessOnly.map((model) => (
                    <li key={model.public_model} data-rateless-model={model.public_model} className="flex flex-wrap items-center justify-between gap-3 py-3">
                      <div className="min-w-0 flex-1 basis-60 space-y-1">
                        <code className="font-mono text-sm font-semibold wrap-anywhere text-foreground">{model.public_model}</code>
                        <MissingRate currency={missingRateCodes(model)} />
                      </div>
                      <Button asChild variant="link" className="px-0"><a href={withInboxReturn("/models/" + encodeURIComponent(model.public_model))}>{t("inbox.open_model")}</a></Button>
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </div>
        )}

        {poolAlerts.length > 0 && <PoolAlertSection alerts={poolAlerts} />}

        {hasWatchGroup && (
          <div className="space-y-5" data-testid="inbox-watch">
            <div className="space-y-1">
              <Heading level={2}>{t("inbox.group.watch")}</Heading>
              <p className="text-xs text-muted-foreground">{t("inbox.watch_hint")}</p>
            </div>
            {watchUnknown.length > 0 && (
              <p role="status" data-testid="inbox-watch-unknown" className="text-sm text-warning">
                {t("inbox.watch_unknown")}
              </p>
            )}
            <ProviderChanges inbox={reviewInbox} accounts={accounts} watch />
            {driftSection}

            {ownersNeeded.length > 0 && (
              <section data-testid="inbox-owners" className="space-y-3 border-t pt-4">
                <div className="flex flex-wrap items-baseline gap-x-2">
                  <Heading level={3}>{t("inbox.section.owners")}</Heading>
                  <span className="text-xs font-semibold tabular-nums text-muted-foreground">{formatCount(ownersNeeded.length, locale)}</span>
                  <a className={LINK + " ms-auto text-xs"} href={withInboxReturn("/people?services")}>{t("inbox.manageServices")}</a>
                </div>
                <p className="text-xs text-muted-foreground">{t("people.serviceTransfer")}</p>
                <ul className="divide-y border-y">
                  {ownersNeeded.map((sa) => {
                    const fullSa = services.data?.service_accounts.find((item) => item.id === sa.id)
                    const selectedOwner = ownerDrafts[sa.id] ?? ""
                    const conflict = ownerError?.id === sa.id && ownerError.error instanceof PortalError && ownerError.error.status === 409
                    const blocked = busy || conflict || !fullSa || fullSa.owner !== sa.owner || !Number.isSafeInteger(fullSa.revision)
                    return (
                      <li
                        key={sa.id}
                        className="flex flex-col gap-3 py-3 md:flex-row md:items-center md:justify-between"
                      >
                        <div className="min-w-0 space-y-1 wrap-anywhere">
                          <div className="flex flex-wrap items-center gap-x-3">
                            <span className="font-semibold text-foreground">{sa.name}</span>
                            <a className={LINK + " text-xs"} href={withInboxReturn("/people?" + new URLSearchParams({ services: sa.id }))}>
                              {t("people.serviceReview")}
                            </a>
                          </div>
                          <p className="text-xs text-muted-foreground">
                            {sa.owner ? t("people.owner", sa.owner) : t("inbox.owner_unset")}
                          </p>
                          {fullSa?.owner_unknown && <p className="text-xs text-warning">{t("people.serviceOwnerUnknown")}</p>}
                          {fullSa && <ServiceReviewInfo account={fullSa} reload={services.reload} />}
                          {ownerError?.id === sa.id && <PortalErrorView error={ownerError.error}
                            message={conflict ? t("people.serviceConflict") : undefined}
                            retry={() => { setOwnerError(null); services.reload(); overview.reload() }} />}
                        </div>
                        <div className="flex flex-wrap items-center gap-2">
                          <UserPicker
                            testId={`inbox-sa-owner-${sa.id}`}
                            ariaLabel={t("inbox.selectOwner")}
                            placeholder={t("inbox.selectOwner")}
                            searchPlaceholder={t("inbox.searchOwner")}
                            emptyText={t("inbox.noOwnerMatch")}
                            value={selectedOwner}
                            disabled={blocked || activeOwners.length === 0}
                            options={activeOwners.map((admin) => ({
                              value: admin.user,
                              label: admin.label,
                              searchText: admin.searchText,
                            }))}
                            onChange={(nextOwner) => {
                              setOwnerDrafts((prev) => ({ ...prev, [sa.id]: nextOwner }))
                            }}
                          />
                          <Button
                            type="button"
                            variant="outline"
                            data-testid={`inbox-sa-assign-${sa.id}`}
                            disabled={blocked || !activeOwners.some((a) => a.user === selectedOwner)}
                            onClick={() => assignServiceOwner(sa.id, selectedOwner)}
                          >
                            {t("inbox.assignNow")}
                          </Button>
                        </div>
                      </li>
                    )
                  })}
                </ul>
              </section>
            )}

            {nearBudget.length > 0 && (
              <section data-testid="inbox-budget" className="space-y-3 border-t pt-4">
                <div className="flex items-baseline gap-2">
                  <Heading level={3}>{t("inbox.section.budget")}</Heading>
                  <span className="text-xs font-semibold tabular-nums text-warning">{formatCount(nearBudget.length, locale)}</span>
                  {monthZone !== time.zoneName() && <span className="text-xs text-muted-foreground">{t("time.in_zone", t("people.thisMonth"), monthZone)}</span>}
                </div>
                <ul className="divide-y border-y">
                  {nearBudget.map((near) => {
                    const reached = near.limit > 0 && near.spent >= near.limit
                    return (
                      <li
                        key={`${near.user}:${near.currency}`}
                        className="flex flex-wrap items-center justify-between gap-3 py-3"
                      >
                        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                          <span className="font-semibold text-foreground">{near.name || near.user}</span>
                          <StatusDot
                            tone={reached ? "danger" : "warn"}
                            className={reached ? "text-xs text-destructive" : "text-xs text-warning"}
                            label={t(reached ? "people.at" : "people.near")}
                          />
                          <span className="w-full text-xs text-muted-foreground tabular-nums">
                            {t("overview.pending.budget", near.name || near.user, amount(near.spent, near.currency), amount(near.limit, near.currency))}
                          </span>
                        </div>
                        <Button asChild variant="outline">
                          <a href={withInboxReturn(memberPath(near.user))}>
                            {t("overview.pending.view_member")}
                            <ArrowRight />
                          </a>
                        </Button>
                      </li>
                    )
                  })}
                </ul>
              </section>
            )}
          </div>
        )}

        {isZero && (
          <PortalEmpty
            testId="inbox-zero"
            icon={<CheckCircle2 className="size-8 text-success" />}
            title={t("inbox.zero_title")}
            description={t("inbox.zero_desc")}
          />
        )}
      </section>

      <SidePanel panel={{ ...historyPanel, id: showHistory ? "1" : "" }} kind="task"
        title={<>{t("inbox.section.history")}{history.data !== undefined && <span className="ms-2 text-xs font-normal text-muted-foreground tabular-nums">{formatCount(historyItems.length, locale)}</span>}</>}
        description={t("nav.inbox")} returnFocus={() => historyTrigger.current}>
        {showHistory && (
          <div data-testid="inbox-history" className="wrap-anywhere">
            {history.loading ? (
              <PortalLoading />
            ) : history.error ? (
              <PortalErrorView error={history.error} retry={history.reload} />
            ) : historyItems.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("inbox.historyEmpty")}</p>
            ) : (
              <DecidedRequests requests={historyItems} people={peopleByUser} />
            )}
          </div>
        )}
      </SidePanel>

      <DeclineDialog request={declining} people={peopleByUser} busy={busy}
        note={declining ? noteDrafts[declining.id] ?? "" : ""}
        setNote={(note) => { if (declining) setNoteDrafts((prev) => ({ ...prev, [declining.id]: note })) }}
        failure={failure && <DecisionFailure failure={failure} ref={focusWriteError} />}
        decline={() => { if (declining) void run(() => decide(declining, false, (noteDrafts[declining.id] ?? "").trim())) }}
        close={() => { setDeclining(undefined); setFailure(null) }}
        afterClose={() => restoreFocus(noticeBox.current, declineTrigger.current)} />

      <Dialog open={!!confirmingDrift} onOpenChange={(open) => { if (!open && !busy) cancelConfirm() }}>
        {confirmingDrift && (
          <DialogContent data-testid="inbox-drift-dialog" showCloseButton={!busy} closeLabel={t("keys.close")}
            onCloseAutoFocus={(e) => { e.preventDefault(); if (driftSubmitted.current) restoreFocus(null); else restoreFocus(driftTrigger.current) }}>
            <DialogHeader>
              <DialogTitle>{t("overview.pending.confirm_drift")}</DialogTitle>
              <DialogDescription>{t("overview.pending.confirm_drift_body")}</DialogDescription>
            </DialogHeader>
            <dl className="space-y-3 wrap-anywhere">
              <div>
                <dt className="text-xs text-muted-foreground">{t("overview.pending.server")}</dt>
                <dd>{confirmingDrift.key.split("/", 1)[0]}</dd>
              </div>
              <div>
                <dt className="text-xs text-muted-foreground">{t("overview.pending.tool")}</dt>
                <dd>{confirmingDrift.key.slice(confirmingDrift.key.indexOf("/") + 1)}</dd>
              </div>
              {confirmingDrift.description && <div>
                <dt className="text-xs text-muted-foreground">{t("overview.pending.previous_description")}</dt>
                <dd>{confirmingDrift.description}</dd>
              </div>}
              <div>
                <dt className="text-xs text-muted-foreground">{t("overview.pending.new_description")}</dt>
                <dd>{confirmingDrift.pending_description || t("overview.pending.no_description")}</dd>
              </div>
            </dl>
            {(confirmingDrift.pending_description ?? "") === (confirmingDrift.description ?? "") && (
              <p className="text-xs text-warning">{t("inbox.drift_same_text")}</p>
            )}
            {failure && <DecisionFailure failure={failure} ref={focusWriteError} />}
            <DialogFooter className="flex-row justify-end">
              <Button type="button" variant="outline" disabled={busy} onClick={cancelConfirm}>{t("overview.pending.cancel")}</Button>
              <Button type="button" data-testid="inbox-drift-confirm" disabled={busy}
                onClick={() => { driftSubmitted.current = true; void run(() => approveDrift(confirmingDrift), true) }}>
                {t("overview.pending.allow_version")}
              </Button>
            </DialogFooter>
          </DialogContent>
        )}
      </Dialog>
    </PortalPage>
  )
}
