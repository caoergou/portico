import { demoVersion } from "@/lib/demo-version"
import * as React from "react"

import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { countdown } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { usePortal } from "@/lib/portal"
import { ApiError, readJSON } from "./api"
import { Stat } from "./cards"
import { hasCoolingPlugin, liveAccounts, type Catalog, type LiveDirectory } from "./live-accounts"
import { formatCount, formatPercent, isCredentialErrorState, isLiveHour, liveReading, LIVE_BUCKETS, recordsPath, type LiveStats } from "./overview-data"

const LIVE_URL = "/admin/api/stats/upstreams?window=1h&bucket=1m"
const REFRESH_MS = 30_000
const HEIGHT = 36

type State =
  | { kind: "loading" }
  | { kind: "unavailable" | "forbidden" }
  | { kind: "error"; requestId: string }
  | { kind: "ready"; data: LiveStats; received: number }

type Snapshot = { data: LiveStats; received: number; directory: LiveDirectory }

function AccountAlerts({ data, received, directory }: Snapshot) {
  const { t } = useI18n()
  const time = useTime()
  const catalog = usePortal<Catalog>(hasCoolingPlugin(data) ? "/portal/api/me" : null)
  const alerts = React.useMemo(() => liveAccounts(data, received, directory, catalog.data), [data, received, directory, catalog.data])
  const ticking = alerts.some(row => !!row.seconds)
  const [now, setNow] = React.useState(received)
  React.useEffect(() => {
    if (!ticking) return
    let timer: ReturnType<typeof setInterval> | undefined
    function resume() {
      clearInterval(timer)
      if (!document.hidden) {
        setNow(Date.now())
        timer = setInterval(() => setNow(Date.now()), 1000)
      }
    }
    resume()
    document.addEventListener("visibilitychange", resume)
    return () => {
      document.removeEventListener("visibilitychange", resume)
      clearInterval(timer)
    }
  }, [ticking])
  if (!alerts.length) return null
  return (
    <ul className="divide-y text-sm">
      {alerts.map(row => (
        <li key={row.id} className="flex flex-wrap items-baseline justify-between gap-2 py-2 wrap-anywhere">
          <span>{row.name}</span>
          <span className={isCredentialErrorState(row.state) || row.state === "failed" ? "tabular-nums text-destructive" : "tabular-nums text-warning"}>
            {row.until !== null ? t("overview.live.cooldown", time.clock(row.until)) :
              isCredentialErrorState(row.state) ? t("overview.state.credential_error") :
              row.state === "cooldown" ? t("status.cooldown") :
              row.state === "credential_paused" ? t("status.credential_paused") :
              row.state === "disabled" ? t("overview.state.disabled") :
              row.state === "failed" ? t("status.error") : t("overview.state.unknown")}
            {row.seconds !== null && <span data-cooldown={row.seconds}> · {countdown(row.seconds - Math.max(0, Math.floor((now - received) / 1000)))}</span>}
          </span>
        </li>
      ))}
    </ul>
  )
}

// The last hour, minute by minute. It reads the live endpoint on its own and
// keeps reading it, so the page above it never waits for the strip.
export function LiveStrip({
  showAlerts = true,
  independentRange = false,
  refresh,
  ...directory
}: LiveDirectory & { showAlerts?: boolean; independentRange?: boolean; /** Counts up when the page is refreshed. */ refresh?: number }) {
  const { t, locale } = useI18n()
  const [state, setState] = React.useState<State>({ kind: "loading" })
  const [attempt, setAttempt] = React.useState(0)
  const [hovered, setHovered] = React.useState<number | null>(null)
  const time = useTime()

  React.useEffect(() => {
    let current: AbortController | undefined
    let timer: ReturnType<typeof setTimeout> | undefined
    let stopped = false
    let failures = 0
    const load = async () => {
      if ((!demoVersion && document.hidden) || stopped || current) return
      const ctrl = new AbortController()
      current = ctrl
      try {
        const data = await readJSON<LiveStats>(LIVE_URL, ctrl.signal)
        if (ctrl.signal.aborted) return
        if (!isLiveHour(data)) throw new Error("live stats are not an hour of minutes")
        setState({ kind: "ready", data, received: Date.now() })
        failures = 0
      } catch (err: unknown) {
        if (ctrl.signal.aborted) return
        if (err instanceof ApiError && (err.status === 403 || err.status === 404)) {
          stopped = true
          setState({ kind: err.status === 403 ? "forbidden" : "unavailable" })
          return
        }
        failures += 1
        setState({ kind: "error", requestId: err instanceof ApiError ? err.requestId : "" })
      } finally {
        if (current === ctrl) {
          current = undefined
          const wait = failures ? Math.min(REFRESH_MS * 2 ** failures, 300_000) : REFRESH_MS
          if (!demoVersion && !stopped && !document.hidden) timer = setTimeout(load, wait)
        }
      }
    }
    function suspend() {
      clearTimeout(timer)
      current?.abort()
      current = undefined
    }
    function visibility() {
      suspend()
      if (!document.hidden) void load()
    }
    void load()
    if (!demoVersion) document.addEventListener("visibilitychange", visibility)
    return () => {
      document.removeEventListener("visibilitychange", visibility)
      suspend()
    }
  }, [attempt, refresh])

  if (state.kind === "forbidden") return null
  const reading = state.kind === "ready" ? liveReading(state.data) : null
  const hour = state.kind === "ready" ? { from: state.data.from, to: state.data.to } : undefined
  const peak = Math.max(1, ...(reading?.buckets ?? []).map((bucket) => bucket?.requests ?? 0))
  const activeIndex = hovered !== null && reading && hovered >= 0 && hovered < reading.buckets.length ? hovered : null
  const activeBucket = activeIndex !== null && reading ? reading.buckets[activeIndex] : undefined
  const activeTime = activeIndex !== null && reading ? reading.times[activeIndex] : null

  return (
    <section data-testid="live-strip" className="space-y-2 rounded-lg border p-3.5">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div>
          <Heading id="live-heading" tabIndex={-1} level={2}>{t("overview.live.title")}</Heading>
          <p className="text-xs text-muted-foreground">
            {t(independentRange ? "overview.live.independent_window" : "overview.live.window")}
          </p>
        </div>
      </div>
      <div data-live-content>
        {state.kind === "unavailable" && <p className="text-muted-foreground text-sm">{t("overview.live.unavailable")}</p>}
        {state.kind === "loading" && (
          <p className="text-muted-foreground text-sm" aria-busy="true">
            {t("shell.loading")}
          </p>
        )}
        {state.kind === "error" && (
          <div className="flex flex-col items-start gap-2">
            <p className="text-muted-foreground text-sm">{t("shell.error_next")}</p>
            {state.requestId && <p className="text-muted-foreground font-mono text-xs">{t("shell.request_id", state.requestId)}</p>}
            <Button variant="outline" onClick={() => setAttempt((n) => n + 1)}>
              {t("shell.retry")}
            </Button>
          </div>
        )}
        {reading && (
          <div className="flex flex-col gap-3">
            <div className="grid grid-cols-2 gap-3 text-sm sm:grid-cols-3">
              <div className="col-span-2 sm:col-span-1">
                <Stat label={t("overview.live.requests")} value={reading.requests === null ? "—" : formatCount(reading.requests, locale)}
                  href={reading.requests ? recordsPath({ ...hour }) : undefined} />
              </div>
              <Stat label={t("overview.live.error_rate")} value={reading.rate === null ? "—" : formatPercent(reading.rate, locale)}
                href={reading.rate ? recordsPath({ status: "failure", ...hour }) : undefined} />
              <Stat label={t("overview.live.failovers")} value={reading.failovers === null ? "—" : formatCount(reading.failovers, locale)} />
            </div>
            <div className="relative pt-1" onMouseLeave={() => setHovered(null)}>
              {activeIndex !== null && (
                <div
                  role="status"
                  data-testid="live-strip-tooltip"
                  className={
                    activeIndex > LIVE_BUCKETS / 2
                      ? "pointer-events-none absolute -top-9 right-0 z-10 flex items-center gap-2 rounded-md border border-(--overlay-border) bg-popover px-2.5 py-1 text-xs text-popover-foreground shadow-(--shadow-overlay) tabular-nums"
                      : "pointer-events-none absolute -top-9 left-0 z-10 flex items-center gap-2 rounded-md border border-(--overlay-border) bg-popover px-2.5 py-1 text-xs text-popover-foreground shadow-(--shadow-overlay) tabular-nums"
                  }
                >
                  <span className="font-medium">{activeTime === null ? "—" : time.clock(activeTime)}</span>
                  {activeBucket === null || activeBucket === undefined ? (
                    <span className="text-muted-foreground">{t("overview.live.point_missing")}</span>
                  ) : (
                    <>
                      <span>{t("overview.live.point_requests", formatCount(activeBucket.requests, locale))}</span>
                      {activeBucket.errors > 0 && (
                        <span className="text-destructive">{t("overview.live.point_errors", formatCount(activeBucket.errors, locale))}</span>
                      )}
                      {activeBucket.failovers > 0 && (
                        <span className="text-warning">{t("overview.live.point_failovers", formatCount(activeBucket.failovers, locale))}</span>
                      )}
                    </>
                  )}
                </div>
              )}
              <div
                role="list"
                aria-label={t("overview.live.requests")}
                className="flex h-10 w-full items-end gap-px"
              >
                {reading.buckets.map((bucket, i) => {
                  const missing = bucket === null
                  const barHeight = missing ? HEIGHT : Math.max(2, Math.round((bucket.requests / peak) * HEIGHT))
                  const isActive = activeIndex === i
                  const timeText = reading.times[i] === null ? "—" : time.clock(reading.times[i]!)
                  const pointLabel = missing
                    ? `${timeText} · ${t("overview.live.point_missing")}`
                    : `${timeText} · ${t("overview.live.point_requests", formatCount(bucket.requests, locale))}`
                  return (
                    <div
                      key={i}
                      role="listitem"
                      tabIndex={0}
                      data-live-bucket={i}
                      aria-label={pointLabel}
                      onMouseEnter={() => setHovered(i)}
                      onFocus={() => setHovered(i)}
                      onBlur={() => setHovered((cur) => (cur === i ? null : cur))}
                      className={
                        isActive
                          ? "flex h-full min-w-0 flex-1 cursor-crosshair items-end rounded-xs bg-muted/60 outline-none focus-visible:ring-1 focus-visible:ring-ring"
                          : "flex h-full min-w-0 flex-1 cursor-crosshair items-end rounded-xs outline-none hover:bg-muted/40 focus-visible:ring-1 focus-visible:ring-ring"
                      }
                    >
                      <span
                        className={
                          missing
                            ? "block w-full bg-muted"
                            : isActive
                              ? "block w-full rounded-t-xs bg-primary"
                              : "block w-full rounded-t-xs bg-chart-1"
                        }
                        style={{ height: `${barHeight}px` }}
                      />
                    </div>
                  )
                })}
              </div>
              <div className="mt-1 flex justify-between text-xs text-muted-foreground">
                <span>{t("overview.live.from")}</span>
                <span>{t("overview.live.now")}</span>
              </div>
            </div>
            {reading.requests === 0 && <p className="text-muted-foreground text-sm">{t("overview.live.empty")}</p>}
            {state.kind === "ready" && (
              <>
                {showAlerts && <AccountAlerts data={state.data} received={state.received} directory={directory} />}
                <time className="text-muted-foreground text-xs" dateTime={new Date(state.received).toISOString()}>
                  {t("overview.live.updated", time.clock(state.received))}
                </time>
              </>
            )}
            {/* DESIGN.md: a chart carries a tabular alternative. */}
            <table className="sr-only">
              <caption>{t("overview.live.requests")}</caption>
              <thead>
                <tr>
                  <th>{t("overview.live.window")}</th>
                  <th>{t("overview.spend.calls")}</th>
                </tr>
              </thead>
              <tbody>
                {reading.buckets.map((bucket, i) => (
                  <tr key={i}>
                    <td>{reading.times[i] === null ? "—" : time.clock(reading.times[i]!)}</td>
                    <td>{bucket === null ? "—" : formatCount(bucket.requests, locale)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </section>
  )
}
