import { Clock3, RotateCcw, TrendingUp, TriangleAlert } from "lucide-react"
import { useI18n } from "@/i18n"
import { dayOf } from "@/lib/time"
import { useTime } from "@/lib/time-zone"

const kinds = { resetting: "vendors.plugResetting", expiring: "vendors.plugExpiring", fixed: "vendors.plugFixed", rolling: "vendors.plugRolling", bonus: "vendors.plugBonus", usage: "vendors.plugOnly" } as const
const origins = { import: "vendors.readImport", provider_api: "vendors.readOfficial", local_estimate: "vendors.readLocal" } as const
const schedules = { calendar: "vendors.readStart", anniversary: "vendors.readAnniversary", first_use: "vendors.readFirstUse" } as const
const scopes = { organization: "vendors.readOrganization", project: "vendors.readProject", model: "vendors.readModel", account: "vendors.readAccount", tool: "vendors.readTool" } as const
const charges = { included: "vendors.readIncluded", bonus: "vendors.readExtra", prepaid: "vendors.readPrepaid", shared: "vendors.readShared", metered: "vendors.readMetered", stop: "vendors.readStop" } as const
const units = { concurrency: "vendors.readConcurrent", "input-tokens": "vendors.plugInputTokens", images: "vendors.plugImages", credits: "vendors.plugCredits", requests: "vendors.plugRequests", tokens: "vendors.plugTokens" } as const
const states = {
  unverified: "vendors.readUnverified", conflict: "vendors.readConflict", shared: "vendors.readShared",
  ok: "vendors.plugOk", reauth: "vendors.plugAuth", unavailable: "vendors.plugError",
  paused: "vendors.plugPaused", stale: "vendors.plugStale", loading: "shell.loading",
} as const
type Window = {
  id: string; kind: keyof typeof kinds; unit: keyof typeof units | "percent" | "currency"; used: number
  currency?: string; subject_ref?: string; scope?: keyof typeof scopes; schedule?: keyof typeof schedules; timezone?: string; models?: string[]; tool?: string
  total: number | null; remaining: number | null; expired: boolean; blocked: boolean
  start?: string; end?: string; rolling_seconds?: number; next_restore?: string; pace_points: number | null; per_hour: number | null; exhaustion?: string
}
type Grant = {
  usable?: number; automatic?: boolean; restarts_period?: boolean; consumed_at?: string
  id: string; count: number; covers: string[]; expires_at?: string; available: boolean | null
}
type Limit = { binding_source?: string; primary?: string; unknown: boolean; blocked: boolean; recheck?: string; partial?: boolean; covering_resets?: number }
export type ModelAvailability = { model: string; enabled: number; total: number; available: number | null; limit: Limit }
export type Usage = {
  origin?: keyof typeof origins; debit_order?: (keyof typeof charges)[]; expired_resets?: Grant[]; limit?: Limit
  state: keyof typeof states; observed_at?: string; valid_until?: string; overage?: "unknown" | "on" | "off"
  windows?: Window[]; resets: Grant[] | null; reset_count: number | null; available_resets?: number | null
}

// The tick is the even-use reference at the time of the observation.
// Only a fixed window can supply a pace. Use the unclipped consumption
// to recover it even if the provider reports more than 100% used.
export function WindowComparison({ window: w }: { window: Window }) {
  const { t, locale } = useI18n()
  if (w.expired || w.total == null || w.total <= 0) return null
  const used = 100 * (w.used / w.total)
  if (!Number.isFinite(used)) return null
  const pace = w.kind === "fixed" && Number.isFinite(w.pace_points) ? w.pace_points : null
  const elapsed = pace == null ? null : Math.max(0, Math.min(100, used - pace))
  const tick = elapsed == null ? null : elapsed + "%"
  const percent = (n: number) => (n / 100).toLocaleString(locale, { style: "percent", maximumFractionDigits: 1 })
  const delta = Math.abs(pace ?? 0).toLocaleString(locale, { maximumFractionDigits: 1 })
  return <div className="flex items-center gap-3 text-xs tabular-nums">
    {elapsed == null ? <span className="text-muted-foreground">{t("vendors.plugConsumed")}</span> :
      <span className="inline-flex shrink-0 items-center gap-1 text-muted-foreground" title={t("vendors.plugReference")}>
        <span className="h-3 w-0.5 bg-foreground" aria-hidden />
        {t("vendors.plugElapsed")} {percent(elapsed)}
      </span>}
    <svg className="h-4 min-w-0 flex-1 overflow-visible" aria-hidden="true" width="100%">
      <rect width="100%" height="8" y="4" rx="3" className="fill-muted-foreground/15" />
      <rect width={Math.min(100, Math.max(0, used)) + "%"} height="8" y="4" rx="3" className="fill-primary" />
      {tick && <>
        <line x1={tick} x2={tick} y1="1" y2="15" strokeWidth="5" className="stroke-background" />
        <line x1={tick} x2={tick} y1="1" y2="15" strokeWidth="2" className="stroke-foreground" />
      </>}
    </svg>
    <span className="shrink-0 font-medium">{elapsed != null && <>{t("vendors.plugUsed")} </>}{percent(used)}</span>
    {pace != null && <span className="sr-only">
      {pace === 0 ? t("vendors.plugEven") : t(pace > 0 ? "vendors.plugAhead" : "vendors.plugBehind", delta)}
    </span>}
  </div>
}

function ResetSummary({ usage }: { usage: Usage }) {
  const { t } = useI18n()
  const available = usage.available_resets, total = usage.reset_count
  const unknown = t("vendors.subUnknown")
  return <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1 align-middle">
    <span className="inline-flex items-center gap-2 font-medium">
      <RotateCcw className="size-4 text-muted-foreground" aria-hidden />{t("vendors.plugCredit")}
    </span>
    <span className="sr-only">{t("vendors.plugAvailableCount")} · {available ?? unknown}</span>
    <span className="sr-only">{t("vendors.plugResets")} · {total ?? unknown}</span>
    {available != null && total != null && total > 0 && total <= 10 && <span className="flex gap-1" aria-hidden>
      {Array.from({ length: total }, (_, i) => <span key={i} className={i < available ?
        "size-2.5 rounded-full bg-primary" : "size-2.5 rounded-full border border-muted-foreground"} />)}
    </span>}
    <span aria-hidden className="text-muted-foreground">{total == null ? unknown : t("vendors.plugScope", available ?? unknown, total)}</span>
  </span>
}

type Translate = ReturnType<typeof useI18n>["t"]

function unitLabel(w: Window, t: Translate) {
  if (w.unit === "currency") return w.currency ?? t("vendors.subUnknown")
  return w.unit === "percent" ? "%" : t(units[w.unit])
}

function reportDate(w: Window) {
  // An imported daily summary belongs to the supplier's day even if this
  // administrator reads it on the other side of midnight.
  if (w.kind !== "usage" || !w.start || !w.end) return null
  const zone = w.timezone ?? "UTC"
  const day = dayOf(Date.parse(w.start), zone)
  const end = dayOf(Date.parse(w.end) - 1, zone)
  return day === end ? day : day + " – " + end
}

function windowLabel(w: Window, t: Translate) {
  if (w.id === "daily") return t("vendors.plugDay")
  if (w.id === "weekly") return t("vendors.plugWeek")
  if (w.id === "daily-images") return t("vendors.plugImageDay")
  if (w.id === "subscription") return t("vendors.plugPlanBalance")
  if (w.kind === "rolling" && w.rolling_seconds) {
    const seconds = w.rolling_seconds
    const length = seconds % 3600 === 0 ? t("vendors.readHours", seconds / 3600)
      : seconds >= 60 ? t("time.min_s", Math.floor(seconds / 60), seconds % 60) : t("time.s", seconds)
    const name = w.id === "rolling" || w.id === "interval" ? "" : w.id + " · "
    return name + t("vendors.plugRollingLabel") + " " + length
  }
  if (w.id === "rolling" || w.id === "interval" && w.kind === "rolling") return t("vendors.plugRollingLabel")
  if (w.id === "overage") return t("vendors.plugOverageLabel")
  if (w.id === "interval" && w.start && w.end && Date.parse(w.end) - Date.parse(w.start) === 5 * 3600000) return t("vendors.plugFive")
  if (w.id.startsWith("credit-") && w.kind === "expiring") return t("vendors.plugCredits") + " · " + w.id.slice(-8)
  return w.id
}

function deadlineLabel(w: Window, t: Translate) {
  if (w.kind === "rolling") return t("vendors.plugNext")
  return t(w.kind === "bonus" || w.kind === "expiring" ? "vendors.plugExpiry" : "vendors.plugReset")
}

function quantity(n: number, locale: string) {
  // Allow for cancellation when subtracting used credits from their total.
  if (n > 0 && Number(n.toPrecision(9)) < 0.001) return "<" + (0.001).toLocaleString(locale)
  return n.toLocaleString(locale, { maximumFractionDigits: 3 })
}

// One balance per window. Distinct periods and units are never added together.
export function UsageSummary({ usage, models }: { usage: Usage; models?: ModelAvailability[] }) {
  const { t, locale } = useI18n()
  const time = useTime()
  if (usage.state !== "ok") return <span className={usage.state === "loading" ? "text-muted-foreground" : "text-warning"}>{t(states[usage.state])}</span>
  const windows = usage.windows?.filter(w => !w.expired) ?? []
  if (!windows.length) return <>{t("vendors.subUsage")}</>
  if (models?.length === 1) {
    const [{ available, enabled, total, model, limit }] = models
    const constraint = !limit.binding_source && windows.find(w => w.id === limit.primary)
    return <span className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
      <strong className={available === 0 ? "text-warning" : ""}>{model} · {available == null ? t("vendors.readUnknown") : <>{t("vendors.readReady")} {available} / {total}</>}</strong>
      {available !== enabled && <span className="text-muted-foreground">{t("vendors.readEnabled", enabled)}</span>}
      {limit.blocked && (limit.binding_source || constraint) && <span>{constraint ? windowLabel(constraint, t) : limit.binding_source} · {t("vendors.plugBlocked")}</span>}
      {constraint && !limit.blocked && constraint.remaining != null &&
        <span>{windowLabel(constraint, t)} · {t("vendors.plugRemain")} {quantity(constraint.remaining, locale)} {unitLabel(constraint, t)}</span>}
      {limit.recheck && <span className="text-muted-foreground">{t("vendors.readNextCheck")} {time.full(Date.parse(limit.recheck))}</span>}
    </span>
  }
  const priority = (w: Window) => usage.limit?.primary === w.id ? -1 : w.blocked ? 0 : w.exhaustion ? 1 : 2
  windows.sort((a, b) => priority(a) - priority(b))
  const first = windows[0]
  const next = first.kind === "rolling" ? first.next_restore : first.kind === "usage" ? undefined : first.end
  return <span className="flex flex-wrap items-center gap-x-4 gap-y-1">
    {windows.slice(0, 3).map(w => {
      const unit = (w.unit === "percent" ? "" : " ") + unitLabel(w, t)
      const used = w.kind === "usage"
      const amount = used ? w.used : w.remaining
      return <span key={w.id} className="inline-flex flex-wrap items-center gap-x-2">
        <span>{reportDate(w) ?? windowLabel(w, t)} · {w.blocked ? <span className="text-warning">{t("vendors.plugBlocked")}</span> :
          amount == null ? t("vendors.plugNoTotal") :
            <>{t(used ? "vendors.plugUsed" : "vendors.plugRemain")} {quantity(amount, locale)}{unit}</>}</span>
        {w.remaining != null && w.total != null && w.total > 0 && !w.blocked &&
          <svg aria-hidden="true" width="48" height="5" className="rounded-sm">
            <rect width="100%" height="100%" className="fill-muted-foreground/15" />
            <rect width={Math.max(0, Math.min(100, w.remaining / w.total * 100)) + "%"} height="100%" className="fill-primary" />
          </svg>}
      </span>
    })}
    {windows.length > 3 && <span className="text-muted-foreground">{t("vendors.plugWindows", windows.length - 3)}</span>}
    {usage.limit?.blocked && usage.limit.covering_resets === 0 && !!usage.available_resets
      ? <span className="text-warning">{t("vendors.readInsufficient")}</span>
      : usage.available_resets != null && <span>{t("vendors.plugAvailableCount")} · {usage.available_resets}</span>}
    {first.exhaustion ? <span className="text-warning">{windowLabel(first, t)} · {t("vendors.plugDry")} {time.full(Date.parse(first.exhaustion))}</span> :
      next && <span className="text-muted-foreground">{windowLabel(first, t)} · {deadlineLabel(first, t)} {time.full(Date.parse(next))}</span>}
  </span>
}

function resetScope(usage: Usage, limit: Limit, t: Translate) {
  const [grant] = usage.resets ?? []
  const only = usage.resets?.length === 1 && grant.covers.length === 1
    ? usage.windows?.find(w => w.id === grant.covers[0]) : undefined
  const count = usage.available_resets
  if (!count) return null
  if (only?.kind === "rolling" && limit.primary === "weekly") {
    return t("vendors.readShortReset", count, windowLabel(only, t))
  }
  const scope = only ? t("vendors.readResetScope", count, windowLabel(only, t))
    : t("vendors.plugAvailableCount") + " " + count
  return scope + " · " + t("vendors.readInsufficient")
}

function ModelLimits({ models, usage }: { models: ModelAvailability[]; usage: Usage }) {
  const { t } = useI18n()
  const time = useTime()
  return <div className="divide-y">
    {models.map(({ model, available, enabled, total, limit }) => {
      const primary = !limit.binding_source && usage.windows?.find(w => w.id === limit.primary)
      return <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 py-1" key={model}>
        <span className="font-medium">{model}</span>
        <strong className={available === 0 ? "text-lg text-warning" : "text-lg"}>{available == null ? t("vendors.readUnknown") : <>{t("vendors.readReady")} {available} / {total}</>}</strong>
        {available !== enabled && <span className="text-xs text-muted-foreground">{t("vendors.readEnabled", enabled)}</span>}
        {limit.blocked && (limit.binding_source || primary) && <span className="text-xs text-warning">
          {primary ? windowLabel(primary, t) : limit.binding_source} · {t("vendors.plugBlocked")}
          {limit.recheck && <> · {t("vendors.readNextCheck")} {time.full(Date.parse(limit.recheck))}</>}
        </span>}
        {limit.blocked && limit.covering_resets === 0 && !!usage.available_resets &&
          <span className="text-xs text-warning">{resetScope(usage, limit, t)}</span>}
      </div>
    })}
  </div>
}

export function SubscriptionUsage({ usage, models, subscriptions, sample }: { usage: Usage; sample?: boolean; models?: ModelAvailability[]; subscriptions?: string[] }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const date = (s: string) => time.full(Date.parse(s))
  const unknown = t("vendors.subUnknown")
  const number = (n: number) => quantity(n, locale)
  const resets = <ResetSummary usage={usage} />
  const activity = !!usage.windows?.length && usage.windows.every(w => reportDate(w) != null)
  const grants = [...usage.resets ?? [], ...usage.expired_resets ?? []]
  const windows = [...usage.windows ?? []].sort((a, b) => Number(b.id === usage.limit?.primary) - Number(a.id === usage.limit?.primary))
  const origin = t(sample ? "plugins.sampleReport" : usage.origin ? origins[usage.origin] : "vendors.readUnspecified")
  if (usage.state === "ok" && activity) return <div className="min-w-0 space-y-2 wrap-anywhere tabular-nums">
    <div className="text-xs text-muted-foreground">{origin} · {t("vendors.plugOnly")}</div>
    {windows.map(w => <div key={w.id} className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
      <span>{reportDate(w) ?? windowLabel(w, t)}</span>
      <strong>{number(w.used)} {unitLabel(w, t)}</strong>
      {windows.length > 1 && <span className="text-xs text-muted-foreground">{windowLabel(w, t)}</span>}
    </div>)}
  </div>
  return <div className="min-w-0 space-y-3 wrap-anywhere tabular-nums">
    <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
      <span className={usage.state === "ok" || usage.state === "loading" ? "text-muted-foreground" : "font-medium text-warning"}>
        {usage.state === "ok" ? origin : t(states[usage.state])}
        {usage.observed_at && <> {t("vendors.plugUpdated")} {date(usage.observed_at)}</>}

      </span>
      {usage.state === "ok" && <span className={usage.overage === "on" ? "font-medium text-warning" : "text-muted-foreground"}>
        {t("vendors.plugOver")} · {usage.overage === "on" ? t("vendors.plugOn") : usage.overage === "off" ? t("vendors.plugOff") : unknown}
      </span>}
    </div>
    {usage.state === "ok" && <>
      {!!models?.length && <ModelLimits models={models} usage={usage} />}
      <div className="grid min-w-0 gap-3 md:grid-cols-2">
        {windows.map(w => {
          const unit = unitLabel(w, t)
          const used = w.kind === "usage" || w.expired
          const explained = models?.some(m => m.limit.blocked && !m.limit.binding_source && m.limit.primary === w.id)
          return <div key={w.id} className="min-w-0 space-y-3 rounded-lg bg-muted/50 p-4">
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <span className="font-medium">{windowLabel(w, t) === w.id ? t(kinds[w.kind]) + " · " + w.id : windowLabel(w, t)}</span>
              {(w.expired || w.blocked && !explained) && <span className="text-warning">{t(w.expired ? "vendors.plugExpired" : "vendors.plugBlocked")}</span>}
            </div>
            <div className="flex flex-wrap items-baseline gap-x-2">
              <span className="text-muted-foreground">{t(used ? "vendors.plugUsed" : "vendors.plugRemain")}</span>
              <strong className="text-page-title font-semibold">{used ? number(w.used) : w.remaining == null ? unknown : number(w.remaining)}</strong>
              {w.total != null && <span className="text-muted-foreground">/ {number(w.total)}</span>}
              {(used || w.remaining != null) && <span>{unit}</span>}
              {w.total == null && <span className="text-xs text-muted-foreground">{t("vendors.plugNoTotal")}</span>}
              {!used && !w.blocked && <span className="ms-auto text-xs text-muted-foreground">{t("vendors.plugUsed")} {number(w.used)} {unit}</span>}
            </div>
            <WindowComparison window={w} />
            {(w.scope || w.schedule || w.timezone || w.models?.length || w.tool) && <p className="text-xs text-muted-foreground">
              {[w.scope && t(scopes[w.scope]), w.subject_ref?.slice(5, 13), w.models?.join(", "), w.tool, w.schedule && t(schedules[w.schedule]), w.timezone].filter(Boolean).join(" · ")}
            </p>}
            <div className="space-y-1.5 text-xs">
              {!w.expired && w.kind === "rolling" && <p className="flex items-center gap-2"><Clock3 aria-hidden className="size-3.5 shrink-0" />
                {t("vendors.plugNext")} {w.next_restore ? date(w.next_restore) : unknown}</p>}
              {!explained && w.kind !== "usage" && w.end && <p className="flex items-center gap-2"><Clock3 aria-hidden className="size-3.5 shrink-0" />
                {deadlineLabel(w, t)} {date(w.end)}</p>}
              {w.per_hour != null && <p className="flex items-center gap-2"><TrendingUp aria-hidden className="size-3.5 shrink-0" />
                {t("vendors.plugRate", number(w.per_hour) + " " + unit)}</p>}
              {w.exhaustion && <p className="flex items-center gap-2 text-warning"><TriangleAlert aria-hidden className="size-3.5 shrink-0" />
                {t("vendors.plugDry")} {date(w.exhaustion)}</p>}
            </div>
          </div>
        })}
      </div>
      {!!usage.debit_order?.length && <p className="text-xs text-muted-foreground">{usage.debit_order.join(",") === "included,stop"
        ? t("vendors.readHardStop") : t("vendors.readDebitOrder", usage.debit_order.map(v => t(charges[v])).join(" → "))}</p>}
      {grants.length ? <details>
        <summary className="cursor-pointer py-3">{resets}</summary>
        <div className="divide-y">{grants.map(g => <div key={g.id} className="space-y-1 py-2">
          <p className="font-medium">{g.id} × {g.count} · {usage.expired_resets?.includes(g) ? t("vendors.plugExpired")
            : g.usable != null ? t("vendors.plugAvailableCount") + " " + g.usable
            : g.available == null ? unknown : t(g.available ? "vendors.plugAvailable" : "vendors.plugLocked")}</p>
          <p className="text-xs text-muted-foreground">{t("vendors.plugCovered")} · {g.covers.map(id => {
            const w = windows.find(w => w.id === id)
            return w ? windowLabel(w, t) : id
          }).join(", ")}
            {g.automatic != null && <> · {t("vendors.readAutomatic")} {t(g.automatic ? "vendors.plugOn" : "vendors.plugOff")}</>}
            {g.restarts_period != null && <> · {t("vendors.readRestarts")} {t(g.restarts_period ? "vendors.plugOn" : "vendors.plugOff")}</>}
            {g.consumed_at && <> · {t("vendors.readConsumed")} {date(g.consumed_at)}</>}
            {g.expires_at && <> · {t("vendors.plugExpiry")} {date(g.expires_at)}</>}</p>
        </div>)}</div>
      </details> : resets}
      {!!subscriptions?.length && <div className="space-y-1 text-xs">
        <div className="flex flex-wrap gap-3">{subscriptions.map(id => {
          const bounds = windows.find(w => w.id === usage.limit?.primary)
          const query = new URLSearchParams({ subscription: id, range: "all" })
          if (bounds?.start) {
            query.delete("range")
            query.set("from", bounds.start)
            if (bounds.end) query.set("to", bounds.end)
          }
          return <a className="py-2 text-primary hover:underline" key={id} href={"/traces?" + query}>{t("vendors.readReportRequests", id.slice(4, 12))}</a>
        })}</div>
        <p className="text-muted-foreground">{t("vendors.readReportScope")}</p>
      </div>}
    </>}
  </div>
}
