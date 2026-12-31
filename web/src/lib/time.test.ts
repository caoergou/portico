import { describe, expect, it, onTestFinished, vi } from "vitest"

import { translate, type Locale } from "@/i18n"
import {
  addDays, axisTime, browserZone, countdown, dayBounds, dayHeading, dayOf, dayStarts, dayText,
  exactDuration, formatDuration, fullTime, hourTime, listTime, midnights,
  minuteTime, relativeTime, rowTime, startOfDay, startsDay, waitDuration, zoneName, zoneNames,
  namedZone,
} from "./time"

const say = (locale: Locale) => (k: Parameters<typeof translate>[1], ...a: (string | number)[]) => translate(locale, k, ...a)
const HOUR = 3_600_000
const iso = (at: number) => new Date(at).toISOString()

describe("one moment in several zones", () => {
  const at = "2026-12-22T18:41:07Z"
  it("always names the zone beside a full time", () => {
    expect(fullTime(at, "Asia/Shanghai")).toBe("2026-12-23 02:41:07 UTC+8")
    expect(fullTime(at, "Asia/Kolkata")).toBe("2026-12-23 00:11:07 UTC+5:30")
    expect(fullTime(at, "America/St_Johns")).toBe("2026-12-22 15:11:07 UTC-3:30")
    expect(fullTime(at, "UTC")).toBe("2026-12-22 18:41:07 UTC")
    expect(fullTime(at, "Europe/London")).toBe("2026-12-22 18:41:07 UTC+0")
    expect(minuteTime(at, "Asia/Shanghai")).toBe("2026-12-23 02:41 UTC+8")
  })

  it("uses a 24-hour clock in every language, and 00 at midnight", () => {
    expect(rowTime("2026-12-23T16:00:00Z", "Asia/Shanghai")).toBe("00:00:00")
    expect(rowTime("2026-12-23T07:05:09Z", "Asia/Shanghai")).toBe("15:05:09")
    expect(axisTime(at, "Asia/Shanghai", "en")).toBe("Dec 23 02:41")
    expect(hourTime(at, "Asia/Shanghai")).toBe("02:41")
    expect(axisTime(at, "Asia/Shanghai", "zh-CN")).toBe("12 月 23 日 02:41")
  })

  it("follows a clock change, and names both offsets of a list that spans it", () => {
    expect(fullTime("2026-11-01T05:30:00Z", "America/New_York")).toBe("2026-11-01 01:30:00 UTC-4")
    expect(fullTime("2026-11-01T06:30:00Z", "America/New_York")).toBe("2026-11-01 01:30:00 UTC-5")
    expect(zoneNames(["2026-11-01T06:30:00Z", "2026-11-01T06:10:00Z", "2026-11-01T05:30:00Z"], "America/New_York")).toBe("UTC-5 / UTC-4")
    expect(zoneNames([], "Asia/Shanghai")).toBe("UTC+8")
  })

  it("shows nothing for an unreadable time", () => {
    for (const format of [fullTime, listTime, rowTime, dayOf, zoneName]) expect(format("bad", "Asia/Shanghai")).toBe("")
  })

  it("creates one Intl format per zone, not one per row", () => {
    const formats = vi.spyOn(Intl, "DateTimeFormat")
    onTestFinished(() => { vi.restoreAllMocks() })
    for (let i = 0; i < 50; i++) fullTime(Date.parse(at) + i * HOUR, "Pacific/Auckland")
    expect(formats).toHaveBeenCalledTimes(1)
  })

  it("reads the zone of the browser and treats every name of UTC as UTC", () => {
    const options = vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions")
    onTestFinished(() => { vi.restoreAllMocks() })
    for (const [name, want] of [["Asia/Shanghai", "Asia/Shanghai"], ["Etc/UTC", "UTC"], ["GMT", "UTC"], ["", "UTC"], ["Etc/GMT-8", "Etc/GMT-8"]]) {
      options.mockReturnValue({ timeZone: name } as Intl.ResolvedDateTimeFormatOptions)
      expect(browserZone()).toBe(want)
    }
  })
})

describe("days of a zone", () => {
  it("start at midnight there, also with a half-hour offset", () => {
    expect(dayBounds({ from: "2026-12-23", to: "2026-12-23" }, "Asia/Shanghai")).toEqual({ from: "2026-12-22T16:00:00Z", to: "2026-12-23T16:00:00Z" })
    expect(dayBounds({ from: "2026-12-23", to: "2026-12-23" }, "Asia/Kolkata")).toEqual({ from: "2026-12-22T18:30:00Z", to: "2026-12-23T18:30:00Z" })
    expect(dayBounds({ from: "2026-12-01", to: "2026-12-23" }, "UTC")).toEqual({ from: "2026-12-01T00:00:00Z", to: "2026-12-24T00:00:00Z" })
  })

  it("have 23 or 25 hours when the clocks change, and can start at 01:00", () => {
    const length = (day: string, zone: string) => (startOfDay(addDays(day, 1), zone) - startOfDay(day, zone)) / HOUR
    expect(length("2026-03-08", "America/New_York")).toBe(23)
    expect(length("2026-11-01", "America/New_York")).toBe(25)
    expect(length("2026-11-02", "America/New_York")).toBe(24)
    expect(length("2026-10-04", "Australia/Lord_Howe")).toBe(23.5)
    // Chile moves its clocks at midnight: this day has no 00:00.
    expect(fullTime(startOfDay("2026-09-06", "America/Santiago"), "America/Santiago")).toBe("2026-09-06 01:00:00 UTC-3")
    expect(length("2026-09-06", "America/Santiago")).toBe(23)
  })

  it("recognize their own first moment", () => {
    for (const [day, zone] of [["2026-12-23", "Asia/Shanghai"], ["2026-11-01", "America/New_York"], ["2026-09-06", "America/Santiago"], ["2026-12-23", "UTC"]]) {
      const start = startOfDay(day, zone)
      expect(startsDay(start, zone), zone).toBe(true)
      expect(startsDay(start + 1000, zone), zone).toBe(false)
      expect(dayOf(start, zone)).toBe(day)
      expect(dayOf(start - 1, zone)).toBe(addDays(day, -1))
    }
    expect(startsDay(startOfDay("2026-12-23", "Asia/Shanghai"), "UTC")).toBe(false)
  })

  it("list every midnight inside a period", () => {
    const from = Date.parse("2026-12-22T10:00:00Z")
    expect(midnights(from, from + 12 * HOUR, "Asia/Shanghai").map(iso)).toEqual(["2026-12-22T16:00:00.000Z"])
    expect(midnights(from, from + 12 * HOUR, "UTC")).toEqual([])
    expect(midnights(Date.parse("2026-10-31T00:00:00Z"), Date.parse("2026-11-03T00:00:00Z"), "America/New_York").map(iso))
      .toEqual(["2026-10-31T04:00:00.000Z", "2026-11-01T04:00:00.000Z", "2026-11-02T05:00:00.000Z"])
  })

  it("are sent with their offset, so that each one says its date", () => {
    expect(dayStarts("2026-12-23T11:00:00Z", "2026-12-25T11:00:00Z", "Pacific/Auckland"))
      .toEqual(["2026-12-24T00:00:00.000+13:00", "2026-12-25T00:00:00.000+13:00"])
    expect(dayStarts("2026-10-31T04:00:00Z", "2026-11-03T05:00:00Z", "America/New_York"))
      .toEqual(["2026-10-31T00:00:00.000-04:00", "2026-11-01T00:00:00.000-04:00", "2026-11-02T00:00:00.000-05:00"])
    // A period can start inside a day, and a day can start at 01:00.
    expect(dayStarts("2026-09-05T12:00:00Z", "2026-09-07T03:00:00Z", "America/Santiago"))
      .toEqual(["2026-09-05T08:00:00.000-04:00", "2026-09-06T01:00:00.000-03:00"])
    expect(dayStarts("2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z", "UTC")).toEqual(["2026-12-01T00:00:00.000+00:00"])
    expect(dayStarts("2026-12-01T18:30:00Z", "2026-12-02T18:30:00Z", "Asia/Kolkata")).toEqual(["2026-12-02T00:00:00.000+05:30"])
  })

  it("read as headings in both languages", () => {
    const today = "2026-12-23"
    expect(dayHeading(today, today, "zh-CN", say("zh-CN"))).toBe("今天 · 12 月 23 日")
    expect(dayHeading("2026-12-22", today, "zh-CN", say("zh-CN"))).toBe("昨天 · 12 月 22 日")
    expect(dayHeading(today, today, "en", say("en"))).toBe("Today · December 23")
    expect(dayHeading("2026-12-21", today, "en", say("en"))).toBe("December 21")
    expect(dayHeading("2025-12-31", "2026-01-01", "en", say("en"))).toBe("Yesterday · December 31, 2025")
    expect(dayText("2026-12-05", "zh-CN", "long")).toBe("2026 年 12 月 5 日")
  })
})

describe("relative time", () => {
  const zone = "Asia/Shanghai"
  const at = (d: number, h: number, m = 0, s = 0) => Date.UTC(2026, 11, d, h - 8, m, s)
  const now = at(22, 14)
  const zh = (then: number, now: number) => relativeTime(iso(then), now, zone, "zh-CN", say("zh-CN"))
  const en = (then: number, now: number) => relativeTime(iso(then), now, zone, "en", say("en"))
  it("changes at the minute and the hour", () => {
    expect(zh(at(22, 14, 0, 30), now)).toBe("刚刚") // a clock that runs ahead
    expect(zh(at(22, 13, 59, 1), now)).toBe("刚刚")
    expect(zh(at(22, 13, 59, 0), now)).toBe("1 分钟前")
    expect(zh(at(22, 13, 0, 1), now)).toBe("59 分钟前")
    expect(zh(at(22, 13, 0, 0), now)).toBe("1 小时前")
    expect(en(at(22, 11), now)).toBe("3 hours ago")
    expect(en(at(22, 13), now)).toBe("1 hour ago")
    expect(en(at(22, 13, 59), now)).toBe("1 minute ago")
  })

  it("changes at midnight, not after 24 hours", () => {
    expect(zh(at(22, 0, 0), now)).toBe("14 小时前")
    expect(zh(at(21, 23, 59), now)).toBe("昨天 23:59")
    expect(zh(at(21, 0, 0), now)).toBe("昨天 00:00")
    expect(zh(at(20, 23, 59), now)).toBe("2 天前")
    expect(zh(at(21, 23, 50), at(22, 0, 20))).toBe("30 分钟前")
    expect(en(at(21, 18, 20), now)).toBe("Yesterday 18:20")
    // The same moment is still today on the UTC clock.
    expect(relativeTime(iso(at(22, 9)), at(22, 14), "UTC", "en", say("en"))).toBe("5 hours ago")
    expect(relativeTime(iso(at(22, 7)), at(22, 14), "UTC", "en", say("en"))).toBe("Yesterday 23:00")
  })

  it("shows a date from the seventh day on", () => {
    expect(zh(at(16, 0, 0), now)).toBe("6 天前")
    expect(zh(at(15, 23, 59), now)).toBe("2026 年 12 月 15 日")
    expect(en(at(15, 23, 59), now)).toBe("Dec 15, 2026")
    expect(relativeTime("bad", now, zone, "en", say("en"))).toBe("")
  })
})

it("names a zone that the gateway sends, and shows a name the browser does not know as it is", () => {
  const at = Date.parse("2026-12-23T02:21:10Z")
  expect(["UTC", "Etc/UTC", "Asia/Shanghai", "Asia/Kolkata", "Mars/Olympus"].map((name) => namedZone(name, at)))
    .toEqual(["UTC", "UTC", "UTC+8", "UTC+5:30", "Mars/Olympus"])
})

describe("durations", () => {
  const written = (ms: number) => (["en", "zh-CN"] as const).map((locale) => formatDuration(ms, locale, say(locale)))
  const exact = (ms: number) => (["en", "zh-CN"] as const).map((locale) => exactDuration(ms, locale, say(locale)))

  it("formats boundary values cleanly in both languages", () => {
    expect(written(999)).toEqual(["999 ms", "999 毫秒"])
    expect(written(999.6)).toEqual(["1.0 s", "1.0 秒"])
    expect(written(1000)).toEqual(["1.0 s", "1.0 秒"])
    expect(written(59_999)).toEqual(["59.9 s", "59.9 秒"])
    expect(written(60_000)).toEqual(["1 min 0 s", "1 分 0 秒"])
    expect(written(125_000)).toEqual(["2 min 5 s", "2 分 5 秒"])
    expect(written(1_250_300)).toEqual(["20 min 50 s", "20 分 50 秒"])
  })

  it("never rounds a short duration down to zero, whatever stands beside it", () => {
    for (const ms of [1, 4, 40, 349]) expect(written(ms)).toEqual([`${ms} ms`, `${ms} 毫秒`])
    expect(written(0)).toEqual(["0 ms", "0 毫秒"])
  })

  it("supports exact milliseconds and handles invalid inputs", () => {
    expect(exact(15_340)).toEqual(["15,340 ms", "15,340 毫秒"])
    for (const ms of [Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(written(ms)).toEqual(["", ""])
      expect(exact(ms)).toEqual(["", ""])
    }
  })

  it("counts down in minutes and seconds", () => {
    expect([42, 62, 3541, 0, -3].map(countdown)).toEqual(["0:42", "1:02", "59:01", "0:00", "0:00"])
  })

  it("formats whole-second waits in both languages", () => {
    const wait = (s: number) => (["en", "zh-CN"] as const).map((locale) => waitDuration(s, locale, say(locale)))
    expect(wait(1)).toEqual(["1 s", "1 秒"])
    expect(wait(2)).toEqual(["2 s", "2 秒"])
    expect(wait(65)).toEqual(["1 min 5 s", "1 分 5 秒"])
  })
})

