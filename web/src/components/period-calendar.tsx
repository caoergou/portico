import * as React from "react"
import type { DateRange } from "react-day-picker"

import { calendarLocale } from "@/i18n/calendar"
import { Button } from "@/components/ui/button"
import { Calendar } from "@/components/ui/calendar"
import { useIsNarrow } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { addMonths, calendarDate, calendarDay, dayText, startOfMonth } from "@/lib/time"

// The calendar inside the menu of a period. It is mounted when the menu opens, on the
// month of the days the page shows, and starts empty, so the first day picked is always
// the start of a new range. Narrow screens get one month; the menu scrolls inside itself, so the
// apply button is always reachable.
export default function PeriodCalendar({ days, today, choose }: {
  days: { from: string; to: string }
  today: string
  choose: (days: { from: string; to: string }) => void
}) {
  const { t, locale } = useI18n()
  const narrow = useIsNarrow()
  // When two months collapse to one, keep the focused day on screen.
  const [first, setFirst] = React.useState(() => addMonths(startOfMonth(days.to), narrow ? 0 : -1))
  const [focused, setFocused] = React.useState(startOfMonth(days.to))
  const [draft, setDraft] = React.useState<DateRange | undefined>(undefined)
  const label = (day: string) => dayText(day, locale, "axis")
  return (
    <div>
      <Calendar
        mode="range"
        resetOnSelect
        locale={calendarLocale(locale)}
        numberOfMonths={narrow ? 1 : 2}
        month={calendarDate(narrow ? focused : first)}
        onMonthChange={(month) => {
          const start = calendarDay(month)
          setFirst(start)
          setFocused(start)
        }}
        onDayFocus={(day, modifiers) => {
          if (!narrow && !modifiers.outside) setFocused(startOfMonth(calendarDay(day)))
        }}
        today={calendarDate(today)}
        selected={draft}
        onSelect={setDraft}
        disabled={{ after: calendarDate(today) }}
        className="p-3 max-md:py-1 max-[350px]:px-0 max-md:[&_.rdp-month]:gap-1 max-md:[&_.rdp-week]:mt-0"
      />
      {/* The menu reserves scroll padding for this row when a day takes focus. */}
      <div className="bg-popover sticky bottom-0 z-20 flex items-center justify-between gap-2 border-t px-3 py-2 max-md:py-1">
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
