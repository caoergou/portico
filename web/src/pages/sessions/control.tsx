import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { Pause as PauseIcon, Play } from "lucide-react"
import { Heading } from "@/components/heading"
import { Pager, PortalErrorView, PortalLoading } from "@/components/portal"
import { callerText } from "@/components/service-account"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Time, ZoneNote } from "@/components/time"
import { useI18n } from "@/i18n"
import { clientPart } from "@/lib/client-name"
import { useTime } from "@/lib/time-zone"
import { hasPortalKey, PortalError, portalJSON, requestId } from "@/lib/portal"
import { cleanSessionModel, livePath, shortSessionId, size, validLive, type LiveList, type Pause, type Scope, type Summary } from "./data"
import { Amount, Diagnostics } from "./timeline"
import { changePause, usePauseChanges, writable } from "./pause"

export function PauseDeadline({ row, scope = "admin" }: { row: Summary; scope?: Scope }) {
  const { t } = useI18n()
  const time = useTime()
  const until = row.pause?.paused_until
  if (!until) return null
  return (
    <StatusDot
      tone="warn"
      className="text-xs text-warning"
      label={
        <>
          {t("sessions.until", time.full(until))}
          {row.pause?.admin_paused && ` · ${t(scope === "portal" ? "sessions.policy_paused" : "sessions.admin_paused")}`}
          {row.pause?.reason && row.pause.reason !== "manual" && ` (${row.pause.reason})`}
        </>
      }
    />
  )
}

type Props = {
  row: Summary; scope: Scope; names?: Map<string, string>; save: (id: string, pause: Pause) => void; reload: () => void; checkExpiry?: boolean; focusOnRefresh: () => void
}

export function PauseControl({ row, scope, names, save, reload, checkExpiry, focusOnRefresh }: Props) {
  const { t } = useI18n()
  const time = useTime()
  const [target, setTarget] = React.useState<Summary>()
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const lock = React.useRef<AbortController | null>(null)
  const refreshOnClose = React.useRef(false)
  React.useEffect(() => () => lock.current?.abort(), [])
  const deadline = row.pause?.paused_until
  React.useEffect(() => {
    if (demoVersion || !checkExpiry || !deadline || target) return
    // The deadline schedules a read. Only a server response lifts the pause.
    const timer = window.setTimeout(reload, Math.max(30000, Date.parse(deadline) - Date.now() + 500))
    return () => window.clearTimeout(timer)
  }, [checkExpiry, deadline, reload, target])
  if (!writable(row)) return null
  // 受组织策略暂停的会话不允许成员在门户自行恢复，且不对成员暴露管理员内部术语。
  if (scope === "portal" && row.pause.paused_until && row.pause.admin_paused) {
    return (
      <div className="flex flex-col items-end gap-1 text-right">
        <PauseDeadline row={row} scope={scope} />
        <span className="text-xs text-muted-foreground">{t("sessions.policy_locked")}</span>
      </div>
    )
  }

  function toggle(open: boolean) {
    if (open && lock.current) return
    // A cancelled wait cannot tell us if the server already committed.
    refreshOnClose.current = !open && !!(lock.current || error)
    if (!open && lock.current) {
      lock.current.abort()
      setBusy(false)
    }
    // Confirm exactly the session and revision seen when the dialog opened.
    setTarget(open ? row : undefined)
    setError(undefined)
  }
  async function submit() {
    if (!target || lock.current || error) return
    const controller = new AbortController()
    lock.current = controller
    setBusy(true)
    try {
      const saved = await changePause(scope, target, AbortSignal.any([controller.signal, AbortSignal.timeout(15000)]))
      if (!controller.signal.aborted) {
        save(target.id, saved)
        setTarget(undefined)
      }
    } catch (failure) {
      if (!controller.signal.aborted) setError(failure)
    } finally {
      lock.current = null
      if (!controller.signal.aborted) setBusy(false)
    }
  }
  const resume = !!target?.pause?.paused_until
  const owner = scope === "admin" && target && callerText(target, names, t)
  return <div className="flex flex-wrap items-center justify-between gap-2">
    <PauseDeadline row={row} scope={scope} />
    <Dialog open={!!target} onOpenChange={toggle}>
      <DialogTrigger asChild><Button variant="outline" data-pause-id={row.id} className="border-muted-foreground dark:border-muted-foreground">
        {row.pause.paused_until ? <><Play />{t("sessions.resume")}</> : <><PauseIcon />{t("sessions.pause")}</>}
      </Button></DialogTrigger>
      {target && <DialogContent data-testid="session-confirm" showCloseButton={false}
        onCloseAutoFocus={event => {
          if (!refreshOnClose.current) return
          event.preventDefault()
          refreshOnClose.current = false
          focusOnRefresh()
          reload()
        }}
        className="wrap-anywhere">
        <DialogHeader className="gap-2 pr-0">
          <DialogTitle>{t(resume ? "sessions.resuming" : "sessions.pausing")} · {shortSessionId(target.id)}</DialogTitle>
          {/* What the change does is part of the description, so it is read out on open. */}
          <DialogDescription asChild><div className="flex flex-col items-start gap-2">
            <p>{[owner, clientPart(target.client, t), target.key_name, cleanSessionModel(target.model), t(`sessions.${target.source}`)].filter(Boolean).join(" · ")}</p>
            <p className="text-xs">{t("sessions.period", time.full(target.started_at), time.full(target.last_at))}</p>
            <PauseDeadline row={target} scope={scope} />
            <p className="mt-2 text-popover-foreground">{t(resume ? "sessions.resume_hint" : "sessions.warning")}</p>
          </div></DialogDescription>
        </DialogHeader>
        {error instanceof PortalError && error.status === 404 ? <div role="alert" className="text-destructive">
          <p>{t("sessions.unavailable")}</p>
          {requestId(error) && <p className="font-mono text-xs">{t("shell.request_id", requestId(error))}</p>}
        </div> : !!error && <PortalErrorView error={error} />}
        <DialogFooter>
          <DialogClose asChild><Button variant="outline" className="border-muted-foreground dark:border-muted-foreground">
            {t(busy ? "sessions.stop_waiting" : error ? "status.refresh" : "overview.pending.cancel")}
          </Button></DialogClose>
          {!error && <Button data-testid="confirm-change" disabled={busy} onClick={submit}>
            {t(busy ? "sessions.saving" : resume ? "sessions.resume" : "sessions.confirm")}
          </Button>}
        </DialogFooter>
      </DialogContent>}
    </Dialog>
  </div>
}

function idle() {
  return !document.hidden && !document.querySelector('[role="dialog"]')
}

// Keep rows mounted across background reads. Changing page or manually
// refreshing supersedes the whole generation, including outstanding reads.
function useLive(scope: Scope, refresh: number) {
  const [page, move] = React.useState(0)
  const [attempt, reload] = React.useReducer(n => n + 1, 0)
  const key = React.useMemo(() => ({ scope, page, refresh, attempt }), [scope, page, refresh, attempt])
  const [result, set] = React.useState<{ key: typeof key; data?: LiveList; error?: unknown }>()
  React.useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    let timer: number
    function schedule() {
      if (demoVersion) return
      timer = window.setTimeout(() => { if (idle()) void load(true); else schedule() }, 30000)
    }
    async function load(background: boolean) {
      try {
        const data = await portalJSON<LiveList>(livePath(key.scope, key.page), { signal, validate: validLive })
        if (signal.aborted) return
        if (!background || idle()) {
          // A whole page can age out between observations.
          if (!data.sessions.length && key.page) { move(0); return }
          set({ key, data })
        }
      } catch (error) {
        if (signal.aborted) return
        if (!background || idle()) { set({ key, error }); return }
      }
      schedule()
    }
    void load(false)
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [key])
  return { ...(result?.key === key ? result : {}), page, move, reload }
}

type LiveProps = { scope: Scope; refresh: number; onTotal?: (total: number | null) => void; onPauseChange?: () => void; compact?: boolean }
export function LiveSessions(props: LiveProps) {
  const portalKey = hasPortalKey()
  const { onTotal } = props
  React.useEffect(() => {
    if (portalKey) onTotal?.(null)
  }, [portalKey, onTotal])
  return portalKey ? null : <Observed {...props} />
}

function Observed({ scope, refresh, onTotal, onPauseChange, compact = false }: LiveProps) {
  const { t, locale } = useI18n()
  const { data, error, page, move, reload } = useLive(scope, refresh)
  const { latest, save } = usePauseChanges()
  const root = React.useRef<HTMLElement>(null)
  React.useEffect(() => {
    onTotal?.(data ? data.total : null)
  }, [data, onTotal])
  // A section without sessions says nothing; the status page states health once.
  if (data && !data.sessions.length) return null
  // The compact list on the status page appears only once it has sessions.
  if (compact && !data && !error) return null
  return <section ref={root} data-testid="live-sessions" tabIndex={-1}
    className="mb-5 scroll-mt-20 py-3 text-sm wrap-anywhere tabular-nums">
    {error ? <PortalErrorView error={error} retry={reload} /> : !data ? <PortalLoading /> :
      <div data-state="ready">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <Heading level={2}>{t("sessions.live", data.total.toLocaleString(locale))}</Heading>
          {compact && (
            <a href="/traces?view=sessions" className="inline-flex min-h-6 items-center text-xs text-primary underline-offset-4 hover:underline max-sm:min-h-11">
              {t("sessions.open_audit")}
            </a>
          )}
        </div>
        <p className="mt-1 text-xs text-muted-foreground">{t(demoVersion ? "sessions.observed_once" : "sessions.observed")} <ZoneNote at={data.sessions.map(r => r.last_at)} /></p>
        <ul className="mt-2 divide-y">
          {data.sessions.map(latest).map(row => {
            const owner = scope === "admin" && callerText(row, undefined, t)
            const modelLabel = cleanSessionModel(row.model)
            return <li key={row.id} data-live-id={row.id}
              className="grid grid-cols-1 items-center gap-3 py-3 md:grid-cols-3">
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <code className="font-mono font-semibold">{modelLabel || "—"}</code>
                  <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground">{shortSessionId(row.id)}</code>
                </div>
                <p className="text-xs text-muted-foreground">{[owner, clientPart(row.client, t), row.key_name, t(`sessions.${row.source}`)].filter(Boolean).join(" · ")}</p>
                <Time form="list" value={row.last_at} className="text-xs text-muted-foreground" />
              </div>
              {!compact ? (
                <div className="space-y-1 text-right">
                  <span className="text-xs text-muted-foreground">{t("sessions.known")}</span>
                  <Amount values={row.cost_microdollars} pending={row.pending_cost_rows} />
                  <p className="text-xs">{t("usage.calls")} {row.requests} · {t("sessions.inflight", row.in_flight)}</p>
                </div>
              ) : (
                <div className="text-xs text-muted-foreground md:text-right">
                  {t("usage.calls")} {row.requests} · {t("sessions.inflight", row.in_flight)}
                </div>
              )}
              {row.pause && <div className="md:justify-self-end">
                <PauseControl scope={scope} row={row} save={(id, pause) => { save(id, pause); onPauseChange?.() }} reload={reload} focusOnRefresh={() => root.current?.focus()} />
              </div>}
              {!compact && <Diagnostics row={row} />}
            </li>
          })}
        </ul>
        <Pager page={page} size={size} total={data.total} onPage={next => {
          move(next)
          root.current?.focus()
          root.current?.scrollIntoView({ block: "start" })
        }} />
      </div>}
  </section>
}
