import { PeriodMenu, type PeriodId } from "@/components/period-menu"
import { useI18n } from "@/i18n"
import { dayBounds, dayText, isDay } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { presetRange } from "../overview/overview-data"
import { period, usesDefaultRange } from "./data"
import { customDates, presets, selectedRange } from "./filters"

/** The period in the address of a list: a usual one, or the days or times of a link. A page that
 * always needs a period leaves "all" out of `options`, and has `standard` without one. */
export function QueryPeriod({ query, update, options, standard }: {
  query: URLSearchParams
  update: (values: Record<string, string>) => void
  options: readonly PeriodId[]
  standard: typeof presets[number]
}) {
  const { t, locale } = useI18n()
  const time = useTime()
  const today = time.today()
  const unset = !options.includes("all") && !query.get("from") && !query.get("to")
  const range = usesDefaultRange(query) || unset ? standard : selectedRange(query, today, time.zone)
  const dates = customDates(query, today, time.zone, range)
  const saved = period(query)
  const zone = time.zoneNames([saved?.from, saved?.to && saved.to - 1].filter((at) => at !== undefined))
  let text = "", full = ""
  if (dates) {
    const { from, to } = dates
    const days = isDay(from) && isDay(to)
    full = from && to ? t("sessions.period", from, to) + (days ? ` · ${zone}` : "")
      : from ? `${t("traces.from", zone)} ${from}` : to ? `${t("traces.to", zone)} ${to}` : ""
    text = days ? [...new Set([from, to])].map((day) => dayText(day, locale, "axis")).join(" – ") : full || t("traces.custom")
  }
  const pick = (range: string, days: { from: string; to: string }) => update({ range, ...dayBounds(days, time.zone) })
  return <PeriodMenu<PeriodId> value={dates ? "" : (range || "all") as PeriodId} options={options} text={text} full={full || undefined}
    choose={(id) => { const preset = presets.find((p) => p === id); if (preset) pick(preset, presetRange(preset, today)); else update({ range: "all", from: "", to: "" }) }}
    calendar={{ days: dates?.calendar ?? { from: today, to: today }, today, choose: (days) => pick("custom", days) }} />
}
