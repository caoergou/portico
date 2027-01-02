import { useCallback, useEffect, useRef, useState } from "react"
import { KeyRound } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading, PortalPage } from "@/components/portal"
import { usePanelAddress } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { namedZone, UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { displayCurrency, formatMoney } from "@/lib/currency"
import { hasPortalKey, usePortal } from "@/lib/portal"
import { readPref, writePref } from "@/lib/prefs"
import { cn } from "@/lib/utils"
import { validKeys, type Key } from "./keys/data"
import { blocksRequests, welcome, keysPathFor, requestableModels, sortedLimits, spendingPaused, validAccount, validDirectory, validLimits, type Account, type Directory, type Limit, type MemberRequest } from "./connect/data"
import { Limits, usedShown } from "./connect/limits"
import { Models } from "./connect/models"
import { Welcome } from "./connect/summary"
import { LeaveQuestion, useLeaveQuestion } from "./settings/leave"
import { knownTotal, spent, sumBills, validDaily, type Daily } from "./usage/data"

type LiveSessionSummary = {
  id: string
  model?: string
  pause?: { paused_until?: string; admin_paused?: boolean; reason?: string }
}

export default function ConnectPage({ hash }: { hash: string }) {
  const { t } = useI18n()
  const time = useTime()
  const keyOnly = hasPortalKey()
  const me = usePortal<Account>("/portal/api/me", 0, validAccount)
  const limits = usePortal<{ limits: Limit[] }>(keyOnly ? null : "/portal/api/me/limits", 0, validLimits)
  const models = usePortal<Directory>("/portal/api/models", 0, validDirectory)
  const [trial, setTrial] = useState(false)
  const trialLabel = t("connect.try")
  const question = useLeaveQuestion(trial ? [trialLabel] : [], "connect")
  const { ask: askToLeave } = question
  const askTrial = useCallback((go: () => void) => askToLeave(go, [trialLabel]), [askToLeave, trialLabel])
  const scroller = useRef<HTMLDivElement>(null)
  const panel = usePanelAddress("details", { scroller, ready: !!models.data, ask: trial ? askTrial : undefined })
  const daily = usePortal<Daily & { has_external_request?: boolean }>("/portal/api/usage/daily", 0, validDaily)
  const verdict = welcome(daily.data?.has_external_request)
  const user = me.data?.principal.user
  const preference = "tollarch-member-welcome:" + user
  const [dismissed, dismiss] = useState("")
  const first = user && verdict === "first" && dismissed !== user && !["verified", "usage"].includes(readPref(preference))
  const keys = usePortal<{ keys: Key[] }>(first && !keyOnly ? "/portal/api/keys" : null, 0, validKeys)
  const checklist = first && (keyOnly || keys.data)
  useEffect(() => {
    if (user && verdict === "verified") writePref(preference, "verified")
  }, [user, verdict, preference])
  const reloadDaily = daily.reload
  useEffect(() => {
    if (!checklist) return
    window.addEventListener("focus", reloadDaily)
    return () => window.removeEventListener("focus", reloadDaily)
  }, [checklist, reloadDaily])
  const liveSessions = usePortal<{ sessions: LiveSessionSummary[] }>(keyOnly ? null : "/portal/api/sessions/live?limit=50&offset=0", 0)
  const rawRequestable = requestableModels(me.data?.capabilities)
  const myRequests = usePortal<{ requests: MemberRequest[] }>(!keyOnly && rawRequestable.length > 0 ? "/portal/api/requests" : null, 0)
  const [inlineSubmitted, setInlineSubmitted] = useState<Record<string, { reason: string; created: string }>>({})
  const requestList = Array.isArray(myRequests.data?.requests) ? myRequests.data.requests : undefined
  const requestable = rawRequestable.map(c => {
    const local = inlineSubmitted[c.id]
    if (local) return { ...c, request: { status: "pending", reason: local.reason, created: local.created } }
    const fromApi = requestList?.find(r => r.status === "pending" && r.capability === c.id)
    if (fromApi && c.request?.status !== "pending") {
      return { ...c, request: { status: "pending", reason: fromApi.reason ?? "", created: fromApi.created ?? "" } }
    }
    return c
  })
  const onInlineRequested = (capabilityId: string, reason: string) => {
    setInlineSubmitted(prev => ({ ...prev, [capabilityId]: { reason, created: new Date().toISOString() } }))
    me.reload()
    myRequests.reload()
  }
  const onRun = () => { models.reload(); daily.reload(); if (!keyOnly) { limits.reload(); liveSessions.reload() } }
  const state = models.error ? "error" : models.loading ? "loading" : models.data?.models.length || requestable.length ? "ready" : "empty"
  // Keep tool-specific bookmarks that lead to setup on Personal keys.
  const keysPath = keysPathFor(hash)
  const exhausted = !keyOnly && !limits.loading && !limits.error && !!limits.data?.limits.some(blocksRequests)
  const paused = (Array.isArray(liveSessions.data?.sessions) ? liveSessions.data.sessions : [])
    .filter(s => !!s.pause?.paused_until && Number.isFinite(Date.parse(s.pause.paused_until)))
  const pausedLimits = limits.data?.limits.filter(spendingPaused) ?? []
  const spendPaused = exhausted && pausedLimits.length > 0
  const zeroDefault = spendPaused && pausedLimits.every(r => r.layer === "everyone")
  const hasAlert = exhausted || paused.length > 0
  const canResumePaused = paused.some(s => !s.pause?.admin_paused)
  const personalBill = daily.data ? sumBills(daily.data.by_capability) : null
  const zeroSpend = formatMoney(0, displayCurrency())
  const monthZone = namedZone(daily.data?.month_timezone ?? UTC)
  // The card of an own monthly limit can say the same already: the amount, and
  // how many costs are missing in it. A paused limit has no amount, and one with
  // a reserve shows more than was spent.
  const missingCosts = personalBill ? personalBill.pending_cost_rows + (personalBill.unpriced_rows ?? 0) : 0
  const inCard = !!personalBill && !!limits.data?.limits.some(r =>
    r.period === "monthly" && r.layer !== "group_pool" && r.layer !== "key" && !spendingPaused(r) && r.spent != null && r.held === 0 &&
    (r.unpriced_requests ?? 0) >= missingCosts && usedShown(r) === knownTotal(personalBill))
  const cards = limits.data ? sortedLimits(limits.data.limits).length : 0
  const personalSummary = daily.data && personalBill ? (
    <span className={cn("ms-auto inline-flex min-w-0 items-center gap-2 text-xs text-muted-foreground tabular-nums",
      !inCard ? "max-md:basis-full max-md:justify-between" : cards > 1 && "max-md:ms-0")}>
      {!inCard && <span>
        {personalBill.calls > 0
          ? t("connect.personal_month_spend", monthZone, spent(personalBill, { pending: t("usage.pending"), unpriced: t("usage.unpriced") }, zeroSpend))
          : t("connect.no_spend", monthZone)}
      </span>}
      <Button asChild variant="link" className="shrink-0 px-0 text-xs max-md:text-sm"><a href="/usage">{t("connect.view_usage_short")}</a></Button>
    </span>
  ) : undefined
  return (
    <PortalPage ref={scroller} title={t("nav.connect")} testId="connect-page"
      refresh={!checklist && { busy: models.loading || limits.loading, onClick: () => { onRun(); me.reload(); myRequests.reload() } }}
      actions={!checklist && keysPath !== "/keys" && (
        <Button asChild variant="outline"><a href={keysPath}><KeyRound />{t("nav.member-tools")}</a></Button>
      )}>
      <div className="space-y-8 wrap-anywhere" data-state={state}>
        {me.error && <PortalErrorView error={me.error} retry={me.reload} />}
        {user && checklist && <Welcome keys={keys.data?.keys} current={me.data?.principal.key_name} onSkip={() => {
          writePref(preference, "usage")
          dismiss(user)
          document.getElementById("my-models")?.focus()
        }} />}
        {hasAlert && (
          <div
            role="alert"
            data-testid="connect-alert-banner"
            className={exhausted
              ? "rounded-md border border-destructive/40 border-l-2 border-l-destructive bg-destructive-soft px-3.5 py-2.5 text-sm"
              : "rounded-md border border-warning/40 border-l-2 border-l-warning bg-warning-soft px-3.5 py-2.5 text-sm"}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p className={exhausted ? "font-semibold text-destructive" : "font-semibold text-warning"}>
                {t(zeroDefault ? "connect.zeroDefaultTitle" : spendPaused ? "connect.pausedTitle" : exhausted ? "connect.alert_exhausted_title" : "connect.paused_banner_title")}
              </p>
              {canResumePaused && (
                <a className="text-xs font-medium text-primary underline-offset-4 hover:underline" href="/usage?view=sessions">
                  {t("connect.view_sessions")}
                </a>
              )}
            </div>
            <div className="mt-1 space-y-0.5 text-xs text-muted-foreground">
              {exhausted && <p>{t("connect.pool_exhausted_body")}</p>}
              {paused.length > 0 && (
                <ul className="space-y-0.5">
                  {paused.map(s => {
                    const untilText = time.minute(s.pause!.paused_until!)
                    return (
                      <li key={s.id} data-paused-session={s.id} data-admin-paused={s.pause?.admin_paused ? "true" : undefined}>
                        {t("connect.alert_paused_inline", s.model || "—", untilText)}
                        {s.pause?.admin_paused && ` · ${t("sessions.policy_paused")}`}
                      </li>
                    )
                  })}
                </ul>
              )}
            </div>
          </div>
        )}
        <Limits {...limits} keyOnly={keyOnly} summary={personalSummary} monthStart={daily.data?.month_start} />
        <section id="my-models" className="scroll-mt-32 space-y-3" tabIndex={-1}>
          <Heading level={2}>{t("connect.models")}</Heading>
          {models.loading && <PortalLoading />}
          {models.error && <PortalErrorView error={models.error} retry={models.reload} />}
          {models.data && (
            <Models
              directory={models.data}
              initial={new URLSearchParams(hash.split("?")[1]).get("model") ?? ""}
              capabilities={me.data?.capabilities}
              requests={requestList}
              onRequested={onInlineRequested}
              onRun={onRun}
              panel={panel}
              onTrial={setTrial}
            />
          )}
        </section>
      </div>
      <LeaveQuestion {...question} message={trial ? { title: t("keys.discardInput"), description: t("connect.losePrompt") } : undefined} />
    </PortalPage>
  )
}
