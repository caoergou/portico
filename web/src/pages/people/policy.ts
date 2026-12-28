import { displayCurrency, inCurrency } from "@/lib/currency"
import { decimal, formPeriods, parseMicros, periods, validLimitRow, validQuota, type MemberLimit, type Period, type Quota } from "./data"

export type StoredLimit = Quota["limits"][number]
type LevelStatus = "none" | "set" | "unlimited" | "paused" | "unknown"
export type Level = { status: LevelStatus; limits: { currency: string; amount: number; group?: string; group_name?: string }[] }
export type LevelName = "person" | "group" | "everyone"
export type PolicyPeriod = {
  period: Period; personal: Level; group: Level; everyone: Level
  source: LevelName | "none" | "unknown"; in_effect: MemberLimit[]
  /** The groups limit the period in currencies that cannot be compared without a rate. */
  not_compared?: boolean
}
/** What the gateway says about one member's limits (docs/api.md, "Limits of one member"). */
export type MemberPolicy = {
  revision: number; timezone: string; paused: boolean; limits: StoredLimit[] | null
  groups: { id: string; name: string }[]; groups_unknown: boolean
  periods: PolicyPeriod[]; shared: MemberLimit[] | null
  next_request_refused: boolean | null; missing_exchange_rates: string[]
}

const statuses: readonly unknown[] = ["none", "set", "unlimited", "paused", "unknown"]
const sources: readonly unknown[] = ["person", "group", "everyone", "none", "unknown"]
const text = (v: unknown) => typeof v === "string"
const validLevel = (l: Level) => statuses.includes(l?.status) && Array.isArray(l.limits)
  && l.limits.every((a) => /^[A-Z]{3}$/.test(a?.currency) && Number.isSafeInteger(a.amount) && a.amount >= 0)
export const validPolicy = (p: MemberPolicy) => typeof p?.paused === "boolean" && text(p.timezone)
  && (p.limits === null ? Number.isSafeInteger(p.revision) : validQuota({ revision: p.revision, limits: p.limits }))
  && Array.isArray(p.groups) && p.groups.every((g) => text(g?.id) && text(g.name)) && typeof p.groups_unknown === "boolean"
  && Array.isArray(p.periods) && periods.every((period) => p.periods.filter((x) => x?.period === period).length === 1)
  && p.periods.every((x) => [x.personal, x.group, x.everyone].every(validLevel) && sources.includes(x.source)
    && Array.isArray(x.in_effect) && x.in_effect.every(validLimitRow) && (x.not_compared === undefined || typeof x.not_compared === "boolean"))
  && (p.shared === null || (Array.isArray(p.shared) && p.shared.every(validLimitRow)))
  && (p.next_request_refused === null || typeof p.next_request_refused === "boolean")
  && Array.isArray(p.missing_exchange_rates) && p.missing_exchange_rates.every(text)

export const memberLimitsPath = (user: string) => "/admin/api/limits/members/" + encodeURIComponent(user)
/** The policy as it is, or as it would be with other personal limits. Nothing is saved. */
export const policyPath = (user: string, limits?: StoredLimit[]) =>
  memberLimitsPath(user) + "/policy" + (limits ? "?limits=" + encodeURIComponent(JSON.stringify(limits)) : "")

export type Choice = "default" | "amount" | "none"
export type Edits = Partial<Record<Period, string>>

/** How the saved limits read: nothing set, no limit in every period, or amounts. */
export function choiceOf(saved: StoredLimit[]): Choice {
  if (!saved.length) return "default"
  return periods.every((p) => saved.some((l) => l.period === p && l.unlimited)) ? "none" : "amount"
}

/** The amount in the display currency, or undefined without an exchange rate. */
const shownIn = (l: StoredLimit) => l.currency === displayCurrency() ? l.amount
  : inCurrency({ [l.currency]: l.amount }, displayCurrency())[displayCurrency()]

/** The saved entry that the field of a period stands for: the one in the display
 * currency, else the first one that can be converted to it. */
function fieldEntry(saved: StoredLimit[], period: Period) {
  const amounts = saved.filter((l) => l.period === period && !l.unlimited)
  return amounts.find((l) => l.currency === displayCurrency()) ?? amounts.find((l) => shownIn(l) !== undefined)
}

export function fieldText(saved: StoredLimit[], period: Period) {
  const entry = fieldEntry(saved, period)
  return entry ? decimal(Math.round(shownIn(entry))) : ""
}

/** Saved amounts that no field shows. They stay as they are until another option replaces all limits. */
export const keptLimits = (saved: StoredLimit[]) =>
  saved.filter((l) => !l.unlimited && fieldEntry(saved, l.period) !== l)

/** The personal limits a choice stands for. Only an edited period is written anew:
 * every other saved entry keeps its currency and amount. A new amount also replaces
 * an entry of its period without an exchange rate, which the gateway would refuse. */
export function limitsFor(choice: Choice, saved: StoredLimit[], edits: Edits): { limits: StoredLimit[] } | { problem: "empty" | "invalid"; period?: Period } {
  if (choice === "default") return { limits: [] }
  if (choice === "none") return { limits: formPeriods.map((period) => ({ period, currency: "", amount: 0, unlimited: true })) }
  // From "no limit in any period", an amount for one period leaves the others to the default.
  const base = choiceOf(saved) === "none" ? []
    : saved.map(({ period, currency, amount, unlimited }) => ({ period, currency, amount, ...(unlimited && { unlimited }) }))
  let limits = [...base]
  for (const period of periods) {
    const typed = edits[period]?.trim()
    const free = base.some((l) => l.period === period && l.unlimited)
    if (typed === undefined || (!free && typed === fieldText(base, period))) continue
    const amount = parseMicros(typed)
    if (amount === null || (typed !== "" && amount === 0)) return { problem: "invalid", period }
    const replaced = fieldEntry(base, period)
    limits = limits.filter((l) => l !== replaced && !(l.period === period && (l.unlimited || (typed && shownIn(l) === undefined))))
    if (typed) limits.push({ period, currency: displayCurrency(), amount })
  }
  return limits.length ? { limits } : { problem: "empty" }
}
