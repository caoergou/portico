import { Info } from "lucide-react"
import { Heading } from "@/components/heading"
import { HairlineBar } from "@/components/hairline-bar"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Peek } from "@/components/peek"
import { MonthStart } from "@/components/time"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { dayText } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { formatMoney, hasAmount, money, moneySum, toDisplay } from "@/lib/currency"
import { cn } from "@/lib/utils"
import { LINK } from "../overview/overview-data"
import { firstLimit, limitHelp, limitSource, sortedLimits, type Limit } from "./data"

const usedMicros = (row: Limit) => {
  const total = row.spent != null && row.held != null ? row.spent + row.held : null
  return total != null && Number.isSafeInteger(total) ? total : null
}

// The used amount as a card shows it. After a conversion the rounded amounts
// would not add up to the limit.
export function usedShown(row: Limit) {
  const used = usedMicros(row)
  if (used == null) return null
  const cents = (n: number) => Math.round(toDisplay(n / 1e6, row.currency)[1] * 100)
  const rest = row.remaining ? cents(row.limit) - cents(row.remaining) : 0
  return rest > 0 ? formatMoney(rest / 100, toDisplay(0, row.currency)[0]) : money(used / 1e6, row.currency)
}

export function Balance({ row, first }: { row: Limit; first?: boolean }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const help = limitHelp(row)
  const reset = row.period !== "total" && row.resets_at && !row.resets_at.startsWith("0001-") ? row.resets_at : null
  const name = row.default_group ? t("people.defaultGroup") : row.group_name?.trim() || row.label?.trim()
  const source = row.layer === "group_pool"
    ? (name ? t("connect.group_pool", name) : t("connect.group_pool_plain"))
    : row.layer === "key"
      ? (name ? t("connect.key_named", name) : t("connect.key"))
      : row.default_group ? [t("connect.group"), name].join(" · ")
        : row.layer === "group" && name ? t("connect.group_named", name) : t(`connect.${row.layer}`)
  if (help === "paused") return (
    <article className="space-y-2.5 rounded-lg border p-3.5" data-period={row.period} data-layer={row.layer}>
      <Heading level={3}><span className="text-destructive">{t(row.layer === "everyone" ? "connect.zeroDefaultTitle" : "connect.pausedTitle")}</span></Heading>
      <p className="text-xs text-muted-foreground">{source}</p>
      <p className="text-sm">{t(row.layer === "everyone" ? "connect.zeroDefault" : "connect.paused")}</p>
    </article>
  )
  const amount = (n: number) => money(n / 1e6, row.currency)
  const used = usedMicros(row)
  const held = row.held != null && row.held > 0 ? amount(row.held) : null
  const usage = used == null ? t("connect.usedPending", amount(row.limit))
    : t(row.layer === "group_pool" ? "connect.poolUsed" : "connect.used",
      usedShown(row) ?? "", amount(row.limit))
  const period = t(`connect.${row.period}`)
  const left = row.remaining == null ? period : t(`connect.left_${row.period}`, amount(row.remaining))
  const pct = row.limit > 0 && used != null && row.remaining != null ? Math.min(100, used * 100 / row.limit) : null
  const percent = pct != null && pct > 0 && pct < 1 ? t("connect.lessThanOne") : t("connect.used_pct", Math.floor(pct ?? 0))
  const near = !help && pct != null && pct >= 80
  const stopped = help === "full" ? t("connect.exhausted") : help === "pending" ? t("connect.refused") : ""
  const missing = row.used_is_lower_bound !== false
    ? row.unpriced_requests === 1 ? t("connect.oneUnpriced") : t("connect.unpriced", row.unpriced_requests ?? 0)
    : row.unpriced_requests === 1 ? t("connect.oneCovered") : t("connect.covered", row.unpriced_requests ?? 0)
  // My usage has only the member's own requests, not those of a whole group.
  const list = row.layer !== "group_pool" && row.starts_at && row.resets_at
    ? "/usage?" + new URLSearchParams({ cost: "uncounted", from: row.starts_at, to: row.resets_at }) : undefined
  return (
    <article className="space-y-2.5 rounded-lg border p-3.5" data-period={row.period} data-layer={row.layer}>
      <div className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5">
        <Heading level={3}>{left}</Heading>
        {reset && <time className="text-xs text-muted-foreground" dateTime={reset}>
          {t("connect.resets", dayText(time.day(reset), locale, "short"), time.row(reset).slice(0, 5))}
        </time>}
      </div>
      {(first || near || stopped) && (
        <div className="flex flex-wrap gap-x-2 text-xs font-medium">
          {first && <span>{t("connect.first")}</span>}
          {near && <span className="text-warning">{t("connect.near")} · {percent}</span>}
          {stopped && <span className="text-destructive">{stopped}</span>}
        </div>
      )}
      {pct != null && (
        <HairlineBar pct={(row.spent ?? 0) * 100 / row.limit} heldPct={(row.held ?? 0) * 100 / row.limit}
          label={[period, usage, percent].join(" · ")} tone={row.remaining === 0 ? "danger" : near ? "warn" : "primary"}
          className="h-1.5 bg-muted-foreground/20" />
      )}
      <div className="flex flex-wrap items-center gap-x-2 text-sm">
        <span>{usage}</span>
        {held && <Peek label={t("connect.reservation", held)}
          className="text-xs text-muted-foreground underline decoration-dotted underline-offset-4 max-md:min-h-11!"
          details={() => <p className="max-w-xs">{t("connect.reserveHelp")}</p>}>
          {t(used == null ? "connect.reservation" : "connect.reserved", held)} <Info aria-hidden className="inline size-3.5" />
        </Peek>}
      </div>
      <p className="text-xs text-muted-foreground">{source}</p>
      {hasAmount(row.not_counted) && <p className="text-xs text-muted-foreground">{t("people.notCounted", moneySum(row.not_counted))}</p>}
      {!!row.unpriced_requests && <p className="text-xs text-muted-foreground">
        {list ? <a href={list} className={LINK}>{missing}</a> : missing}
      </p>}
      {help && <p className="text-sm">{t(help === "full" && row.layer === "key" ? "connect.fullKey" : `connect.${help}`)}</p>}
    </article>
  )
}

type Props = { keyOnly: boolean; data?: { limits: Limit[] }; error: Error | null; reload: () => void; loading: boolean; summary?: React.ReactNode; monthStart?: string }
export function Limits({ keyOnly, data, error, loading, reload, summary, monthStart }: Props) {
  const { t } = useI18n()
  const first = data && data.limits.length > 1 ? firstLimit(data.limits) : undefined
  const cards = data ? sortedLimits(data.limits, first) : []
  return (
    <section className="space-y-3 tabular-nums" data-testid="member-limits" aria-live="polite">
      <div className="flex flex-wrap items-center gap-x-2">
        <Heading level={2}>{t("connect.limit_title")}</Heading>
        {/* One card leaves the list of models in sight. */}
        {cards.length > 1 && <Button variant="link" className="ms-auto px-0 md:hidden" onClick={() => {
          const section = document.getElementById("my-models")
          section?.focus({ preventScroll: true })
          section?.scrollIntoView({ block: "start" })
        }}>{t("connect.jumpModels")}</Button>}
        {summary}
      </div>
      <MonthStart at={monthStart} />
      {keyOnly ? <p className="text-muted-foreground">{t("connect.signin")}</p>
        : loading ? <PortalLoading /> : error ? <PortalErrorView error={error} retry={reload} />
          : data?.limits.length ? (
            <div className={cn("grid grid-cols-1 gap-3", data.limits.length === 1 ? "max-w-2xl" : "md:grid-cols-2",
              data.limits.length >= 3 && "xl:grid-cols-3")}>
              {cards.map(r => <Balance key={[r.period, limitSource(r), r.currency].join("-")}
                row={r} first={r === first && r.remaining !== 0} />)}
            </div>
          ) : <p className="text-muted-foreground" data-state="empty">{t("connect.empty")}</p>}
    </section>
  )
}
