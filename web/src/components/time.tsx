import * as React from "react"
import { Check, Copy } from "lucide-react"

import { useCopyFeedback } from "@/components/copy-id"
import { Peek } from "@/components/peek"
import { Button } from "@/components/ui/button"
import { TableCell, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"
import { addDays, fullTime, startOfDay, UTC, type Instant } from "@/lib/time"
import { useTime } from "@/lib/time-zone"

/** Said beside amounts of a month that does not start with its first day. The
 * gateway names the start only then. `budgets` is for a page with days of its own. */
export function MonthStart({ at, budgets }: { at?: string; budgets?: boolean }) {
  const { t } = useI18n()
  const time = useTime()
  return at ? <p className="text-xs text-muted-foreground tabular-nums" data-testid="month-start">{t(budgets ? "time.budget_start" : "time.month_start", time.minute(at))}</p> : null
}

/** The current time, refreshed while the page is visible. One caller serves a whole list. */
export function useNow(every = 30_000) {
  const [now, setNow] = React.useState(() => Date.now())
  React.useEffect(() => {
    const tick = () => { if (!document.hidden) setNow(Date.now()) }
    const timer = setInterval(tick, every)
    document.addEventListener("visibilitychange", tick)
    return () => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", tick)
    }
  }, [every])
  return now
}

/** The same moment on both clocks, one per line. */
export const bothZones = (at: Instant, local: string) => [...new Set([fullTime(at, local), fullTime(at, UTC)])]

export function TimeDetails({ value, now }: { value: string; now: number }) {
  const { t } = useI18n()
  const time = useTime()
  const { state, copy: copyValue } = useCopyFeedback()
  const lines = bothZones(value, time.local)
  async function copy() {
    await copyValue(lines.join("\n"))
  }
  return (
    <div className="flex items-start gap-3 text-xs tabular-nums">
      <div className="space-y-0.5">
        {lines.map((line) => <p key={line} className="whitespace-nowrap select-all">{line}</p>)}
        <p className="text-muted-foreground">{time.age(value, now)}</p>
        <p role="status" className={state === "failed" ? "text-warning" : "sr-only"}>
          {state === "copied" ? t("time.copied") : state === "failed" ? t("time.manual") : ""}
        </p>
      </div>
      <Button type="button" variant="ghost" size="icon-sm" aria-label={t("time.copy")} onClick={copy}>
        {state === "copied" ? <Check /> : <Copy />}
      </Button>
    </div>
  )
}

/** Names the zone of a list once, for the times in it. */
export function ZoneNote({ at }: { at: readonly Instant[] }) {
  const { t } = useI18n()
  return <span className="text-xs font-normal text-muted-foreground">{t("time.zone", useTime().zoneNames(at))}</span>
}

/** The zone for the header of a column of relative times, from the first moment of "yesterday". */
export function useRecentZone(now: number) {
  const time = useTime()
  return time.zoneNames([startOfDay(addDays(time.day(now), -1), time.zone), now])
}

/** A moment. "full" stands alone, with its zone; "list" leaves the zone to the
 * list. "row" is the clock in a list grouped by day that names the zone;
 * "relative" says how recent it is and names the zone beside a clock time.
 * `zone` styles that name, to hide it where a column header has it. The last two
 * forms show both zones and the age on hover, focus or tap. */
export function Time({ value, form = "full", now, zone, className }: {
  value: string; form?: "full" | "list" | "row" | "relative"; now?: number; zone?: string; className?: string
}) {
  const time = useTime()
  if (form === "full" || form === "list") return <time dateTime={value} className={className}>{time[form](value)}</time>
  return <ShortTime value={value} form={form} now={now} zone={zone} className={className} />
}

function ShortTime({ value, form, now, zone, className }: { value: string; form: "row" | "relative"; now?: number; zone?: string; className?: string }) {
  const { t } = useI18n()
  const time = useTime()
  const [drawn] = React.useState(() => Date.now())
  return (
    // In a row the area to tap must not cover the lines beside it, which open the request.
    <Peek label={t("time.details")} className={cn("tabular-nums", form === "row" ? "max-md:after:-inset-y-1" : "max-md:after:-inset-y-3.5", className)}
      // The age counts from the moment the details open.
      details={(opened) => <TimeDetails value={value} now={opened} />}>
      <time dateTime={value}>{form === "row" ? time.row(value) : time.relative(value, now ?? drawn)}</time>
      {form === "relative" && time.showsClock(value, now ?? drawn) && <span className={zone}> {time.zoneName(value)}</span>}
    </Peek>
  )
}

/** The heading above the rows of one day, whose times are `at`. `spans` gives the visible columns per
 * breakpoint. Where the zone is not in a column header, the heading names it. */
export function DayRow({ at, now, spans }: { at: readonly string[]; now: number; spans: { className?: string; columns: number; zone?: boolean }[] }) {
  const time = useTime()
  return (
    <TableRow data-day={time.day(at[0])} className="hover:bg-transparent">
      {spans.map(({ className, columns, zone }) => (
        <TableCell key={columns} colSpan={columns} className={`px-0 pt-4 pb-1.5 text-xs font-semibold text-foreground ${className ?? ""}`}>
          {time.heading(at[0], now)}{zone && ` · ${time.zoneNames(at)}`}
        </TableCell>
      ))}
    </TableRow>
  )
}
