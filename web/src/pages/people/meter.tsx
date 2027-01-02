import { HairlineBar } from "@/components/hairline-bar"
import { useI18n } from "@/i18n"
import { estimatedCharges } from "@/lib/charge"
import { hasAmount, moneySum } from "@/lib/currency"
import { cn } from "@/lib/utils"
import { LINK } from "../overview/overview-data"
import { tracePath } from "../status/data"
import { amountPair, formatPoolMicros, groupLimits, type MemberLimit, type Person, type Refusal } from "./data"
import type { GroupName } from "./service-writes"

type Translate = ReturnType<typeof useI18n>["t"]

/** Which level or group a limit comes from. A group is spelled as everywhere else. */
function limitSource(t: Translate, l: MemberLimit, groupName: GroupName) {
  switch (l.layer) {
    case "person": return t("people.fromPersonal")
    case "everyone": return t("people.everyoneTitle")
    case "group_pool": return l.group ? t("people.fromShared", groupName(l.group)) : t("people.poolTitle")
    default: return l.group ? t("people.fromGroup", groupName(l.group)) : t("people.eachMember")
  }
}

// The gateway rounds down to a whole percent. A positive amount can still
// display as zero. If costs are missing, the upper bound is unknown.
function limitPercent(t: Translate, l: MemberLimit) {
  if (l.used_percent === null) return ""
  if (l.used_percent === 0 && l.spent !== null && l.held !== null && (l.spent > 0 || l.held > 0)) {
    return l.used_is_lower_bound ? "> 0%" : "< 1%"
  }
  return l.used_is_lower_bound ? t("people.atLeast", l.used_percent) : `${l.used_percent}%`
}

/** How full a limit is, in numbers, words and color, as the gateway judged it. */
export function limitVerdict(t: Translate, l: MemberLimit) {
  const percent = limitPercent(t, l)
  if (l.state === "reached") return { percent, word: t("people.reached"), tone: "text-destructive", bar: "destructive" } as const
  if (l.state === "near") return { percent, word: t("people.nearLimit"), tone: "text-warning", bar: "warning" } as const
  return { percent, word: "", tone: "text-muted-foreground", bar: "primary" } as const
}

/** How many finished requests are missing in what was spent, if any. The number
 * opens exactly these, except beside a shared limit, which counts a whole group:
 * the list cannot select one. */
export function MissingCosts({ user, limit: l, large }: { user: string; limit: MemberLimit; large?: boolean }) {
  const { t } = useI18n()
  const n = l.unpriced_requests
  if (!n) return null
  const text = !large ? t("people.unpricedFinished", n) : n === 1 ? t("member.notCountedOne") : t("member.notCounted", n)
  if (l.layer === "group_pool" || !l.starts_at || !l.resets_at) return text
  return <a className={LINK} href={"/traces?" + new URLSearchParams({ user, cost: "uncounted", from: l.starts_at, to: l.resets_at })}>{text}</a>
}

export const periodNow = { daily: "people.today", weekly: "people.thisWeek", monthly: "people.thisMonth" } as const

/** One limit: used and limit, a bar with its percentage, the period and the source.
 * `large` is for the top of a member's page, with what is left. */
function LimitMeter({ user, limit: l, large, groupName }: { user: string; limit: MemberLimit; large?: boolean; groupName: GroupName }) {
  const { t } = useI18n()
  const shared = l.layer === "group_pool"
  const caption = [t(periodNow[l.period]), limitSource(t, l, groupName)].join(" · ")
  const notes = <>
    <p className="text-xs text-muted-foreground">{caption}</p>
    {/* Held money is not spent, and money spent on what no limit counts is not in the amount. */}
    {!!l.held && l.state !== "paused" && <p className="text-xs text-muted-foreground">{t("people.includesHeld", formatPoolMicros(l.held, l.currency))}</p>}
    {hasAmount(l.not_counted) && <p className="text-xs text-muted-foreground">{t("people.notCounted", moneySum(l.not_counted))}</p>}
    {l.unpriced_requests > 0 && <p className="text-xs text-muted-foreground"><MissingCosts user={user} limit={l} large={large} /></p>}
  </>
  // Every member of the group has this limit. The row says so and leads to who used it.
  if (shared && !large && l.group) {
    const { percent, word, tone } = limitVerdict(t, l)
    return <div className="tabular-nums">
      <p className="flex flex-wrap items-center justify-between gap-x-3">
        <a className={LINK} href={groupLimits(l.group, "pool")}>{t("people.sharedLimitOf", groupName(l.group))}</a>
        <span className={cn("text-xs", percent ? tone : "text-warning")}>{[percent, word].filter(Boolean).join(" ") || t("people.usedUnknown")}</span>
      </p>
      <p className="text-xs text-muted-foreground">{[t(periodNow[l.period]), l.remaining != null && t("member.left", formatPoolMicros(l.remaining, l.currency))].filter(Boolean).join(" · ")}</p>
      {l.unpriced_requests > 0 && <p className="text-xs text-muted-foreground"><MissingCosts user={user} limit={l} /></p>}
    </div>
  }
  const size = large ? "text-page-title font-semibold" : undefined
  if (l.state === "paused") return <div>
    <p className={cn("text-destructive", size)}>{t("people.pausedSpend")}</p>
    {notes}
  </div>
  if (l.spent === null || l.held === null || l.used_percent === null) return <div>
    <p className={cn("tabular-nums", size)}>{t("people.limitOf", formatPoolMicros(l.limit, l.currency))}</p>
    <p className="text-xs text-warning">{t("people.usedUnknown")}</p>
    {notes}
  </div>
  // Held money is part of the amount: the gateway counts it, so the percentage does too.
  const pair = amountPair(l.spent + l.held, l.limit, l.currency)
  const used = l.used_is_lower_bound ? t("people.known", pair) : pair
  const amounts = shared ? t("people.groupUsed", used) : used
  const { percent, word, tone, bar } = limitVerdict(t, l)
  const left = large && l.remaining != null ? t("member.left", formatPoolMicros(l.remaining, l.currency)) : ""
  return (
    <div className="space-y-1 tabular-nums">
      <p className="flex flex-wrap items-baseline justify-between gap-x-3">
        {/* The text before a shared amount is long, so it wraps there and not inside the amount. */}
        <span className={size}>{shared ? amounts.replaceAll(" / ", "\u00a0/\u00a0") : amounts}</span>
        <span className={cn(!large && "text-xs", tone)}>{[[percent, word].filter(Boolean).join(" "), left].filter(Boolean).join(" · ")}</span>
      </p>
      <HairlineBar
        pct={l.used_percent}
        tone={bar}
        label={[amounts, percent, caption, word].filter(Boolean).join(" · ")}
        className="h-1.5 bg-border"
      />
      {notes}
    </div>
  )
}

/** The last request can be refused or unclear even when the limit is not used up. */
export function LastRefusal({ refusal: r, className }: { refusal?: Refusal; className?: string }) {
  const { t } = useI18n()
  if (!r) return null
  const label = r.cause === "unknown" ? t("people.refusalUnknown")
    : r.cause === "limit" ? t("people.refusedLimit") : t("people.refused", t(`cause.short.${r.cause}`))
  return <a className={cn("inline-flex items-center text-xs underline-offset-4 hover:underline max-sm:min-h-11",
    r.cause === "unknown" ? "text-primary max-sm:max-w-40 max-sm:text-balance" : "text-destructive", className)}
    href={tracePath(r.request_id)}>{label}</a>
}

/** What a member spent this month. */
export function spentText(t: Translate, person: Person) {
  const spent = moneySum(person.spent)
  return [person.unpriced_requests ? t("people.known", spent) : spent, estimatedCharges(person.estimated_requests, t)].filter(Boolean).join(" · ")
}

/** The tests that a member ran as an administrator, which are no part of what they spent. */
export function TestCost({ person }: { person: Person }) {
  const { t } = useI18n()
  return hasAmount(person.test_cost) ? <p className="text-pretty text-xs text-muted-foreground tabular-nums">{t("people.testCost", moneySum(person.test_cost))}</p> : null
}

/** A member's usage against the limit they are closest to, as the gateway judged it.
 * Without a limit there is no scale; at the top of a page the amount stands alone. */
export function MemberUsage({ person, large, groupName = (id) => id }: { person: Person; large?: boolean; groupName?: GroupName }) {
  const { t } = useI18n()
  const closest = person.limits?.[0]
  if (closest) return <LimitMeter user={person.user} limit={closest} large={large} groupName={groupName} />
  const state = person.limit_state === "none" ? "people.unlimited" : person.limit_state === "exempt" ? "people.unlimitedByChoice" : "people.limitUnknown"
  return <div>
    {large && <p className="text-page-title font-semibold tabular-nums">{spentText(t, person)}</p>}
    <p className={"text-xs " + (person.limit_state === "exempt" ? "text-muted-foreground" : "text-warning")}>{[large && t("people.thisMonth"), t(state)].filter(Boolean).join(" · ")}</p>
    {!!person.unpriced_requests && <p className="text-xs text-muted-foreground">{t("people.unpricedMore", person.unpriced_requests)}</p>}
  </div>
}
