import * as React from "react"
import type { DateRange } from "react-day-picker"

import { calendarLocale } from "@/i18n/calendar"
import { Button } from "@/components/ui/button"
import { Calendar } from "@/components/ui/calendar"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { addMonths, calendarDate, calendarDay, dayText, startOfMonth } from "@/lib/time"

// The calendar inside the menu of a period. It is mounted when the menu opens, on the
// month of the days the page shows, and starts empty, so the first day picked is always
// the start of a new range. A phone gets one month; the menu scrolls inside itself, so the
// apply button is always reachable.
export default function PeriodCalendar({ days, today, choose }: {
  days: { from: string; to: string }
  today: string
  choose: (days: { from: string; to: string }) => void
}) {
  const { t, locale } = useI18n()
  const phone = useIsMobile()
  const [draft, setDraft] = React.useState<DateRange | undefined>(undefined)
  const label = (day: string) => dayText(day, locale, "axis")
  return (
    <div>
      <Calendar
        mode="range"
        resetOnSelect
        locale={calendarLocale(locale)}
        numberOfMonths={phone ? 1 : 2}
        defaultMonth={calendarDate(phone ? startOfMonth(days.to) : addMonths(startOfMonth(days.to), -1))}
        today={calendarDate(today)}
        selected={draft}
        onSelect={setDraft}
        disabled={{ after: calendarDate(today) }}
        className="p-3"
      />
      {/* The row stays on screen while the calendar scrolls under it. */}
      <div className="bg-popover sticky bottom-0 flex items-center justify-between gap-2 border-t px-3 py-2">
        <span className="text-muted-foreground text-xs tabular-nums">
          {draft?.from
            ? `${label(calendarDay(draft.from))} – ${draft.to ? label(calendarDay(draft.to)) : t("period.pick_end")}`
            : t("period.pick")}
        </span>
        <Button
          disabled={!draft?.from || !draft?.to}
          onClick={() => draft?.from && draft.to && choose({ from: calendarDay(draft.from), to: calendarDay(draft.to) })}
        >
          {t("period.apply")}
        </Button>
      </div>
    </div>
  )
}
