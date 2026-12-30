import * as React from "react"
import { ChevronDownIcon } from "lucide-react"

import { PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"

// The calendar is large and most visits never open it.
const PeriodCalendar = React.lazy(() => import("./period-calendar"))

/** The periods a page can offer, in this order. Every page calls them the same. */
export const periodName = {
  all: "period.all", today: "period.today", "24h": "period.24h", "7d": "period.7d", "30d": "period.30d", month: "period.month", "last-month": "period.last_month",
} as const
export type PeriodId = keyof typeof periodName

type Days = { from: string; to: string }

/** The one control for the period of a page: a button that says which period is shown, and a
 * menu with the usual ones. With `calendar` any other days can be picked too.
 * It stands beside the search of a list, or in the header of a page that has no list. */
export function PeriodMenu<P extends PeriodId>({ value, options, choose, text, full, calendar, className }: {
  /** The period in effect, or "" when it is none of the options. */
  value: P | ""
  options: readonly P[]
  choose: (period: P) => void
  /** What the button says for days that are no option, and what it says in full. */
  text?: string
  full?: string
  calendar?: { days: Days; today: string; choose: (days: Days) => void }
  className?: string
}) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  const phone = useIsMobile()
  const mobileCalendar = phone && calendar
  const trigger = React.useRef<HTMLButtonElement>(null)
  const [boundary, setBoundary] = React.useState<HTMLElement | null>(null)
  const toggle = (next: boolean) => {
    // The calendar can sit at either end of the filter bar. Keep it over the page.
    if (next && calendar) setBoundary(trigger.current?.closest("main") ?? null)
    setOpen(next)
  }
  const selected = React.useRef<HTMLButtonElement>(null)
  const shown = value ? t(periodName[value]) : text ?? ""
  return <Popover open={open} onOpenChange={toggle}>
    <PopoverTrigger asChild>
      <Button ref={trigger} type="button" variant="outline" data-filter="range" data-value={value === "all" ? "" : value || "custom"} title={full} aria-label={t("traces.reason", t("period.label"), full && value ? `${shown}, ${full}` : full || shown)}
        className={cn("min-w-36 justify-between font-normal tabular-nums max-md:flex-1 md:max-w-72", className)}>
        <span className="truncate">{shown}</span><ChevronDownIcon className="text-muted-foreground" />
      </Button>
    </PopoverTrigger>
    <PopoverContent align={mobileCalendar ? "start" : "end"} collisionBoundary={boundary ?? undefined} collisionPadding={mobileCalendar ? 4 : 16}
      aria-label={t("period.label")} className={cn("p-0", calendar
        ? "w-auto max-h-(--radix-popover-content-available-height) scroll-pb-16 max-md:max-w-[calc(100vw-0.5rem)]"
        : "w-44")}
      onOpenAutoFocus={(e) => { if (selected.current) { e.preventDefault(); selected.current.focus() } }}>
      <div className="flex flex-col md:flex-row">
        <div className={cn("p-2", calendar ? "grid grid-cols-2 gap-1 border-b max-md:gap-y-0 max-md:py-1 md:flex md:flex-col md:border-r md:border-b-0" : "flex w-full flex-col gap-1")}>
          {options.map((id) => <Button key={id} ref={id === value ? selected : undefined} type="button" variant={id === value ? "secondary" : "ghost"} data-period={id}
            aria-pressed={id === value} className="justify-start" onClick={() => { choose(id); setOpen(false) }}>{t(periodName[id])}</Button>)}
        </div>
        {calendar && <React.Suspense fallback={<div className="p-4"><PortalLoading /></div>}>
          <PeriodCalendar days={calendar.days} today={calendar.today} choose={(days) => { calendar.choose(days); setOpen(false) }} />
        </React.Suspense>}
      </div>
    </PopoverContent>
  </Popover>
}
