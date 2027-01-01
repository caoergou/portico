import { presetRange, type Account } from "../overview/overview-data"
import { calendarDate, calendarDay, dayBounds, dayOf, fullTime, startsDay } from "@/lib/time"
import type { useI18n } from "@/i18n"
import { auditPath, period, type RequestList } from "./data"

type T = ReturnType<typeof useI18n>["t"]

export type Choices = { models: Map<string, string>; accounts: Map<string, string> }
export type Catalog = { connections: Account[] }

export const validCatalog = (data: Catalog) => Array.isArray(data?.connections)
  && data.connections.every((c) => typeof c?.id === "string" && typeof c.name === "string"
    && (c.deployments == null || (Array.isArray(c.deployments) && c.deployments.every((d) => typeof d?.public_model === "string"))))

// The gateway lists what the period recorded. The directory adds what has not
// been used yet, and keeps the filters usable before the first answer.
export function filterChoices(recorded?: RequestList["choices"], catalog?: Catalog): Choices {
  const models = new Set(recorded?.models)
  const accounts = new Map(recorded?.accounts.map((a) => [a.id, a.name || a.id]))
  for (const source of catalog?.connections ?? []) {
    if (!accounts.has(source.id) || accounts.get(source.id) === source.id) accounts.set(source.id, source.name || source.id)
    for (const { public_model } of source.deployments ?? []) if (public_model) models.add(public_model)
  }
  return { models: new Map([...models].sort().map((name) => [name, name])), accounts }
}

// The active client keeps its name when no record on hand has it.
export const clientChoices = (recorded: string[] = [], active: string | null, name: (id: string) => string) =>
  new Map([...recorded, active ?? ""].filter(Boolean).map((id) => [id, name(id)]))

/** What the cost filter offers. One reason for an unknown cost is chosen above
 * the list, and "uncounted" by the number beside a limit. They join the options
 * while they are in effect. */
export const costOptions = (active: string, t: T) =>
  [...new Set(["known", "estimated", "unknown", "not_billed", active])].filter(Boolean).map((value) => ({ value, label: costLabel(value, t) }))

export function costLabel(value: string, t: T) {
  if (value === "estimated") return t("billing.state.estimated")
  const reason = costReasonName(value, t)
  return reason ? t("traces.reason", t("traces.cost.unknown"), reason) : value === "known" || value === "unknown" || value === "uncounted" || value === "not_billed" ? t(`traces.cost.${value}`) : value
}

/** The name of a reason for an unknown cost, else empty. */
export const costReasonName = (value: string, t: T) =>
  value === "unpriced_search_fee" || value === "unpriced" || value === "no_usage" || value === "ended" || value === "running" ? t(`traces.cost.${value}`) : ""

export const presets = ["today", "7d", "month", "last-month"] as const
type Listed = typeof presets[number]
const isPreset = (range: string | null): range is Listed => presets.some((p) => p === range)

export function selectedRange(query: URLSearchParams, today: string, zone: string) {
  const range = query.get("range")
  if (range === "custom") return range
  if (!query.get("from") && !query.get("to")) return ""
  // The list and the CSV use the saved bounds. A preset in a saved link stops
  // matching at the next midnight, and for a reader whose day has other bounds.
  if (isPreset(range)) {
    const saved = period(query), expected = period(new URLSearchParams(dayBounds(presetRange(range, today), zone)))
    if (saved?.from === expected?.from && saved?.to === expected?.to) return range
  }
  return "custom"
}

export function customDates(query: URLSearchParams, today: string, zone: string, selection = selectedRange(query, today, zone)) {
  if (selection !== "custom") return null
  // CSV validates the interval even on a request-ID link.
  const saved = auditPath(query, true) === null ? null : period(query)
  const { from, to } = saved ?? {}
  // Whole days of the reader read as days. Any other period, such as a day of
  // someone in another zone, shows its exact times.
  const whole = (from === undefined || startsDay(from, zone)) && (to === undefined || startsDay(to, zone))
  const first = from === undefined ? "" : dayOf(from, zone), last = to === undefined ? "" : dayOf(to - 1, zone)
  // Only the calendar needs two real days. Keep open-ended and invalid URLs
  // untouched until the user applies a range, including for CSV and retries.
  // Years 0000–0099 become 1900–1999 in the local Date constructor. Avoid
  // misleading labels and months outside the picker's selectable calendar.
  const pickable = saved !== null && [first, last].every(day => !day || (day <= today && calendarDay(calendarDate(day)) === day))
  return {
    from: whole || from === undefined ? first : fullTime(from, zone),
    to: whole || to === undefined ? last : fullTime(to, zone),
    calendar: pickable ? { from: first || last || today, to: last || first || today } : { from: today, to: today },
  }
}

/** The bounds after the reader switches zones: the same preset or the same days
 * on the new clock. Null when the period is exact times, which do not move. */
export function moveDays(query: URLSearchParams, now: number, before: string, after: string): Record<string, string> | null {
  const saved = period(query)
  if (!saved || (saved.from === undefined && saved.to === undefined)) return null
  const range = selectedRange(query, dayOf(now, before), before)
  if (isPreset(range)) return dayBounds(presetRange(range, dayOf(now, after)), after)
  const { from, to } = saved
  if ((from !== undefined && !startsDay(from, before)) || (to !== undefined && !startsDay(to, before))) return null
  return {
    ...(from !== undefined && { from: dayBounds({ from: dayOf(from, before), to: dayOf(from, before) }, after).from }),
    ...(to !== undefined && { to: dayBounds({ from: dayOf(to - 1, before), to: dayOf(to - 1, before) }, after).to }),
  }
}
