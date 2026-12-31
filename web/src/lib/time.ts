import type { MessageKey } from "@/i18n/en"

// Every date and time on screen is made here. The reader's zone is always an
// argument: nothing below reads the zone of the machine except browserZone().

export type Instant = string | number | Date
export type Translate = (key: MessageKey, ...args: (string | number)[]) => string

export const UTC = "UTC"
const utcNames = /^(?:(?:Etc\/)?(?:UTC|UCT|Universal|Zulu|Greenwich|GMT(?:[+-]?0)?)|Etc\/Unknown)$/

/** The zone of the browser, as an IANA name. */
export function browserZone(): string {
  const name = new Intl.DateTimeFormat().resolvedOptions().timeZone
  return !name || utcNames.test(name) ? UTC : name
}

const ms = (at: Instant) => typeof at === "number" ? at : +new Date(at)

const offsetFormats = new Map<string, Intl.DateTimeFormat>()

/** How far the clock of the zone is ahead of UTC at this moment, in milliseconds. */
function offsetAt(at: number, zone: string): number {
  if (zone === UTC) return 0
  let format = offsetFormats.get(zone)
  if (!format) {
    format = new Intl.DateTimeFormat("en-US", { timeZone: zone, timeZoneName: "longOffset" })
    offsetFormats.set(zone, format)
  }
  const name = format.formatToParts(at).find((p) => p.type === "timeZoneName")?.value ?? ""
  const [, sign, h, m, s] = /([+-])(\d{2}):(\d{2})(?::(\d{2}))?/.exec(name) ?? []
  return sign ? (sign === "-" ? -1 : 1) * ((Number(h) * 60 + Number(m)) * 60 + Number(s ?? 0)) * 1000 : 0
}

// The clock of the zone, written as if it were UTC.
const wall = (at: number, zone: string) => new Date(at + offsetAt(at, zone)).toISOString()

// An unreadable value shows nothing instead of a wrong time.
const written = (at: Instant, write: (at: number) => string) => {
  const value = ms(at)
  return Number.isFinite(value) ? write(value) : ""
}

/** 2026-12-23, the calendar day in the zone. */
export const dayOf = (at: Instant, zone: string) => written(at, (v) => wall(v, zone).slice(0, 10))
/** 02:41:07 */
export const rowTime = (at: Instant, zone: string) => written(at, (v) => wall(v, zone).slice(11, 19))
/** 02:41, for the hours of a chart that names its day and its zone. */
export const hourTime = (at: Instant, zone: string) => written(at, () => rowTime(at, zone).slice(0, 5))
/** 2026-12-23 02:41:07, only where the list names the zone. */
export const listTime = (at: Instant, zone: string) => written(at, () => `${dayOf(at, zone)} ${rowTime(at, zone)}`)
/** UTC+8, UTC+5:30 or UTC, at this moment. */
export function zoneName(at: Instant, zone: string): string {
  if (zone === UTC) return UTC
  return written(at, (v) => {
    const minutes = Math.round(offsetAt(v, zone) / 60_000), size = Math.abs(minutes)
    const rest = size % 60
    return UTC + (minutes < 0 ? "-" : "+") + Math.floor(size / 60) + (rest ? ":" + String(rest).padStart(2, "0") : "")
  })
}
/** The offset of a zone that the gateway names. A name this browser does not know is shown as it is. */
export function namedZone(name: string, at: Instant = Date.now()): string {
  if (utcNames.test(name)) return UTC
  try { return zoneName(at, name) } catch { return name }
}
/** The offsets of a list. There are two when its times span a clock change. */
export function zoneNames(at: readonly Instant[], zone: string): string {
  return [...new Set((at.length ? at : [Date.now()]).map((v) => zoneName(v, zone)))].join(" / ")
}
/** 2026-12-23 02:41:07 UTC+8 */
export const fullTime = (at: Instant, zone: string) => written(at, () => `${listTime(at, zone)} ${zoneName(at, zone)}`)
/** 2026-12-23 02:41 UTC+8, for a deadline. */
export const minuteTime = (at: Instant, zone: string) => written(at, () => `${listTime(at, zone).slice(0, 16)} ${zoneName(at, zone)}`)
/** 02:41:07 UTC+8, for a moment of today. */
export const clockTime = (at: Instant, zone: string) => written(at, () => `${rowTime(at, zone)} ${zoneName(at, zone)}`)

// --- calendar days ---------------------------------------------------------

// A day is text, YYYY-MM-DD. Counting days never adds hours to a moment.
const DAY_MS = 86_400_000

export const dayFromDate = (date: Date) => date.toISOString().slice(0, 10)
export const dateFromDay = (day: string) => new Date(`${day}T00:00:00Z`)
export const utcToday = (now: Date) => dayFromDate(now)

export const addDays = (day: string, days: number) => dayFromDate(new Date(dateFromDay(day).getTime() + days * DAY_MS))

export const startOfMonth = (day: string) => `${day.slice(0, 7)}-01`
export const addMonths = (day: string, months: number) => {
  const date = dateFromDay(day)
  date.setUTCMonth(date.getUTCMonth() + months)
  return dayFromDate(date)
}

export const isDay = (value: string) =>
  /^\d{4}-\d{2}-\d{2}$/.test(value) &&
  !Number.isNaN(dateFromDay(value).getTime()) &&
  dayFromDate(dateFromDay(value)) === value

// The calendar draws days in the viewer's own time, so a day is built from its
// parts. A UTC instant would land on the neighbouring day east of UTC.
export const calendarDate = (day: string) => {
  const [year, month, date] = day.split("-").map(Number)
  return new Date(year, month - 1, date)
}

export const calendarDay = (date: Date) =>
  `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`

/** The first moment of a day in the zone. A day can have 23 or 25 hours, and can start at 01:00. */
export function startOfDay(day: string, zone: string): number {
  const utc = dateFromDay(day).getTime()
  if (zone === UTC) return utc
  // No zone is more than 14 hours ahead of UTC or 12 hours behind it.
  let before = utc - 15 * 3_600_000, start = utc + 15 * 3_600_000
  while (start - before > 1) {
    const middle = Math.floor((before + start) / 2)
    if (dayOf(middle, zone) < day) before = middle
    else start = middle
  }
  return start
}

/** Whether a day of the zone starts at exactly this moment. */
export const startsDay = (at: number, zone: string) => dayOf(at, zone) !== dayOf(at - 1, zone)

const instant = (at: number) => new Date(at).toISOString().replace(".000Z", "Z")

/** The exact bounds of whole days in the zone. The end is excluded. */
export const dayBounds = ({ from, to }: { from: string; to: string }, zone: string) =>
  ({ from: instant(startOfDay(from, zone)), to: instant(startOfDay(addDays(to, 1), zone)) })

/** Every midnight after `from` and before `to`. */
export function midnights(from: number, to: number, zone: string): number[] {
  const found: number[] = []
  for (let day = addDays(dayOf(from, zone), 1); ; day = addDays(day, 1)) {
    const at = startOfDay(day, zone)
    if (at >= to) return found
    found.push(at)
  }
}

// 2026-12-23T00:00:00.000+08:00: a moment that also says which day it is in the zone.
const withOffset = (at: number, zone: string) => {
  const minutes = Math.round(offsetAt(at, zone) / 60_000), size = Math.abs(minutes)
  const two = (n: number) => String(n).padStart(2, "0")
  return `${wall(at, zone).slice(0, 23)}${minutes < 0 ? "-" : "+"}${two(Math.floor(size / 60))}:${two(size % 60)}`
}

/** When each day of the zone starts in a period, the first one at `from`, for a request whose answer has an entry per day. */
export const dayStarts = (from: Instant, to: Instant, zone: string) =>
  [ms(from), ...midnights(ms(from), ms(to), zone)].map((at) => withOffset(at, zone))

const dayStyles = {
  axis: { month: "numeric", day: "numeric" },
  short: { month: "short", day: "numeric" },
  heading: { month: "long", day: "numeric" },
  year: { year: "numeric", month: "short", day: "numeric" },
  long: { dateStyle: "long" },
} satisfies Record<string, Intl.DateTimeFormatOptions>
const dayFormats = new Map<string, Intl.DateTimeFormat>()

/** A calendar day in words. It has no zone of its own. */
export function dayText(day: string, locale: string, style: keyof typeof dayStyles): string {
  const key = locale + style
  let format = dayFormats.get(key)
  if (!format) {
    format = new Intl.DateTimeFormat(locale, { ...dayStyles[style], timeZone: UTC })
    dayFormats.set(key, format)
  }
  // Chinese text puts a space between a number and a character.
  return format.format(dateFromDay(day)).replace(/(\d)(?=[年月日])/g, "$1 ").replace(/([年月日])(?=\d)/g, "$1 ")
}

/** Dec 23 10:00, for a chart. */
export const axisTime = (at: Instant, zone: string, locale: string) =>
  written(at, () => `${dayText(dayOf(at, zone), locale, "short")} ${rowTime(at, zone).slice(0, 5)}`)

/** December 23. The year is written when it is not this one. */
export const dayName = (day: string, today: string, locale: string) =>
  dayText(day, locale, day.slice(0, 4) === today.slice(0, 4) ? "heading" : "long")

/** Today · December 23. */
export function dayHeading(day: string, today: string, locale: string, t: Translate): string {
  const text = dayName(day, today, locale)
  if (day === today) return t("time.today", text)
  return day === addDays(today, -1) ? t("time.day_before", text) : text
}

// --- how long ago ----------------------------------------------------------

/** The age alone: minutes, hours, then days. */
export function age(at: Instant, now: number, t: Translate): string {
  const seconds = Math.floor((now - ms(at)) / 1000)
  if (Number.isNaN(seconds)) return ""
  if (seconds < 60) return t("time.now")
  const minutes = Math.floor(seconds / 60), hours = Math.floor(minutes / 60), days = Math.floor(hours / 24)
  if (minutes < 60) return minutes === 1 ? t("time.minute") : t("time.minutes", minutes)
  if (hours < 24) return hours === 1 ? t("time.hour") : t("time.hours", hours)
  return days === 1 ? t("time.day") : t("time.days", days)
}

// Calendar days of the zone from a moment to now.
const daysSince = (at: number, now: number, zone: string) =>
  Math.round((dateFromDay(dayOf(now, zone)).getTime() - dateFromDay(dayOf(at, zone)).getTime()) / DAY_MS)

/** Whether relativeTime writes a clock time ("Yesterday 18:41"), which needs its zone. */
export const showsClock = (at: Instant, now: number, zone: string) =>
  now - ms(at) >= 3_600_000 && daysSince(ms(at), now, zone) === 1

/** How recent something is, by the calendar of the zone: minutes, hours of the
 * same day, "yesterday" with the time, days, and a date from the 7th day on. */
export function relativeTime(at: Instant, now: number, zone: string, locale: string, t: Translate): string {
  const value = ms(at)
  if (!Number.isFinite(value)) return ""
  if (showsClock(value, now, zone)) return t("time.yesterday", rowTime(value, zone).slice(0, 5))
  const days = daysSince(value, now, zone)
  if (days <= 1) return age(value, now, t)
  return days < 7 ? t("time.days", days) : dayText(dayOf(value, zone), locale, "year")
}

// --- durations -------------------------------------------------------------

/** 349 ms, 15.3 s or 2 min 5 s. Each value has the unit of its own size, also in a
 * column: in the unit of a longer neighbour, a short one would read as zero. */
export function formatDuration(value: number, locale: string, t: Translate): string {
  if (Math.round(value) < 1000 || !Number.isFinite(value)) return exactDuration(value, locale, t)
  if (value < 60_000) {
    // 59,999 ms is not yet a minute, and "60.0 s" would be another way to write one.
    const seconds = Math.min(59.9, Math.round(value / 100) / 10)
    return t("time.s", seconds.toLocaleString(locale, { minimumFractionDigits: 1 }))
  }
  const seconds = Math.round(value / 1000)
  return t("time.min_s", Math.floor(seconds / 60).toLocaleString(locale), seconds % 60)
}

/** 15,340 ms, for the details of one request, whose steps are compared with each other. */
export const exactDuration = (value: number, locale: string, t: Translate) =>
  Number.isFinite(value) ? t("time.ms", Math.max(0, Math.round(value)).toLocaleString(locale)) : ""

/** 1:02, the seconds that are left. */
export function countdown(seconds: number): string {
  const left = Math.max(0, Math.floor(seconds))
  return Math.floor(left / 60) + ":" + String(left % 60).padStart(2, "0")
}

/** Whole-second wait duration such as "2 s" or "1 min 5 s" (for Retry-After). */
export function waitDuration(seconds: number, locale: string, t: Translate): string {
  const whole = Math.max(1, Math.ceil(seconds))
  if (whole < 60) return t("time.s", whole.toLocaleString(locale))
  return t("time.min_s", Math.floor(whole / 60).toLocaleString(locale), whole % 60)
}

