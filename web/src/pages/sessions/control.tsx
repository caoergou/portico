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
import { useReadBusy } from "@/lib/use-refresh"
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

/** Who works in a session: for an administrator the person and the client, for a member, who is all of them, the client. */
export const sessionTitle = (row: Summary, scope: Scope, names: ReadonlyMap<string, string> | undefined, t: ReturnType<typeof useI18n>["t"]) =>
  [scope === "admin" && callerText(row, names, t), clientPart(row.client, t)].filter(Boolean).join(" · ")

/** A member cannot lift a pause that a rule of the organization set, and reads no words of the administrator. */
const policyLocked = (row: Summary, scope: Scope) => scope === "portal" && !!row.pause?.paused_until && !!row.pause.admin_paused

type Props = {
  /** The row of a list says itself until when the session is paused. */
  inList?: boolean
  row: Summary; scope: Scope; names?: Map<string, string>; save: (id: string, pause: Pause) => void; reload: () => void; checkExpiry?: boolean; focusOnRefresh: () => void
}

export function PauseControl({ row, scope, names, save, reload, checkExpiry, focusOnRefresh, inList }: Props) {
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
  if (policyLocked(row, scope)) {
    return (
      <div className="flex flex-col items-start gap-1">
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
  const paused = !!row.pause.paused_until
  return <div className="flex flex-wrap items-center gap-2">
    {!inList && <PauseDeadline row={row} scope={scope} />}
    <Dialog open={!!target} onOpenChange={toggle}>
      {/* The short word is on the button, and what stops is in its name and in the question. */}
      <DialogTrigger asChild><Button variant="outline" size="sm" data-pause-id={row.id} title={t(paused ? "sessions.resume" : "sessions.pause")}
        aria-label={[t(paused ? "sessions.resume" : "sessions.pause"), sessionTitle(row, scope, names, t) || cleanSessionModel(row.model), shortSessionId(row.id)].filter(Boolean).join(" · ")}>
        {paused ? <><Play />{t("sessions.resume_short")}</> : <><PauseIcon />{t("sessions.pause_short")}</>}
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
  return { ...(result?.key === key ? result : {}), page, move, reload, loading: result?.key !== key }
}

type LiveProps = { scope: Scope; refresh: number; names?: Map<string, string>; onTotal?: (total: number | null) => void; onPauseChange?: () => void; compact?: boolean; onBusy?: (busy: boolean) => void }
export function LiveSessions(props: LiveProps) {
  const portalKey = hasPortalKey()
  const { onTotal } = props
  React.useEffect(() => {
    if (portalKey) onTotal?.(null)
  }, [portalKey, onTotal])
  return portalKey ? null : <Observed {...props} />
}

function Observed({ scope, refresh, names, onTotal, onPauseChange, compact = false, onBusy }: LiveProps) {
  const { t, locale } = useI18n()
  const { data, error, loading, page, move, reload } = useLive(scope, refresh)
  useReadBusy(onBusy, loading)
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
            const model = cleanSessionModel(row.model) || "—"
            const title = sessionTitle(row, scope, names, t)
            const locked = policyLocked(row, scope)
            const control = row.pause && <PauseControl scope={scope} names={names} row={row} inList reload={reload} focusOnRefresh={() => root.current?.focus()}
              save={(id, pause) => { save(id, pause); onPauseChange?.() }} />
            return <li key={row.id} data-live-id={row.id} className="space-y-3 py-3">
              <div className="flex items-start justify-between gap-x-4">
                <div className="min-w-0 space-y-0.5 text-xs text-muted-foreground">
                  <p data-row-title="" className="text-sm font-semibold text-foreground">{title || <code className="font-mono">{model}</code>}</p>
                  <p>
                    {title && <><code className="font-mono">{model}</code> · </>}
                    {row.key_name && `${row.key_name} · `}<code className="font-mono">{shortSessionId(row.id)}</code>
                  </p>
                  <p>
                    <Time form="list" value={row.last_at} /> · {t("usage.calls")} {row.requests}
                    {row.in_flight > 0 && ` · ${t("sessions.inflight", row.in_flight)}`}
                  </p>
                  {!compact && <div className="flex items-baseline gap-2">{t("sessions.known")}
                    <div className="text-foreground"><Amount values={row.cost_microdollars} pending={row.pending_cost_rows} estimated={row.estimated_requests} /></div></div>}
                  {locked ? control : <PauseDeadline row={row} scope={scope} />}
                </div>
                {!locked && <div className="shrink-0">{control}</div>}
              </div>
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
