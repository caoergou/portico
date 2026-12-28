import { enUS } from "react-day-picker/locale/en-US"
import { zhCN } from "react-day-picker/locale/zh-CN"
import type { Locale } from "./index"

// Import only from the overview range picker so calendar code stays lazy.
const calendars: Partial<Record<Locale, typeof enUS>> = { en: enUS, "zh-CN": zhCN }
export const calendarLocale = (locale: Locale) => calendars[locale] ?? enUS
