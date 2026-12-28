import type { ReactNode } from "react"
import { Heading } from "@/components/heading"
import { useI18n } from "@/i18n"
import { currencyCode } from "@/lib/currency"
import { keepInboxReturn } from "@/lib/inbox-return"
import { INLINE_LINK } from "@/lib/inline-link"
import { useTime } from "@/lib/time-zone"

const layers = {
  person: "people.fromPersonal", group: "member.groupEach", everyone: "member.everyoneEach",
  group_pool: "people.poolTitle", key: "request.key_limit",
} as const
const periods = { day: "people.daily", week: "people.weekly", month: "people.monthly", total: "request.key_lifetime" } as const
const amounts = [
  ["limit_micros", "request.limit_amount"], ["spent_micros", "usage.spent"],
  ["held_micros", "request.already_held"], ["needed_micros", "request.needed"],
] as const

type Snapshot = Partial<Record<typeof amounts[number][0], string>> & {
  layer: keyof typeof layers
  period: keyof typeof periods
  owner_id?: string
  owner_name?: string
  currency?: string
  resets_at?: string
  paused?: boolean
}
export type BudgetRefusal = { unrecorded: true } | Snapshot

// Only the server marks a refusal as historical. A missing receipt can also be
// one that is still loading, and other limits (e.g. rate limits) have no snapshot.
export function validBudgetRefusal(b?: BudgetRefusal) {
  if (b === undefined) return true
  if (!b || typeof b !== "object" || Array.isArray(b)) return false
  if ("unrecorded" in b) return b.unrecorded === true
  return typeof b.layer === "string" && Object.hasOwn(layers, b.layer)
    && typeof b.period === "string" && Object.hasOwn(periods, b.period)
    && [b.owner_id, b.owner_name].every(s => s === undefined || typeof s === "string")
    && (b.paused === undefined || typeof b.paused === "boolean")
    && (b.resets_at === undefined || (typeof b.resets_at === "string" && Number.isFinite(Date.parse(b.resets_at))))
    && (b.currency === undefined || currencyCode(b.currency))
    && amounts.every(([key]) => b[key] === undefined || (b.currency !== undefined && typeof b[key] === "string" && /^(0|[1-9]\d{0,18})$/.test(b[key])))
}

type Sender = { user: string; service: boolean }
function limitPath(b: Snapshot, sender: Sender) {
  if (b.layer === "everyone") return "/people?groups"
  if (b.layer === "group" || b.layer === "group_pool") {
    if (!b.owner_id) return
    return "/people?groups&" + new URLSearchParams({ budget: b.owner_id, mode: b.layer === "group" ? "limits" : "pool" })
  }
  const params = new URLSearchParams()
  if (sender.service) params.set("services", sender.user)
  if (b.layer === "key" && b.owner_id) params.set("budget_key", b.owner_id)
  if (sender.service) return "/people?" + params
  const user = b.layer === "person" && b.owner_id || sender.user
  if (user && user !== "." && user !== "..") return "/people/" + encodeURIComponent(user) + (params.size ? "?" + params : "")
}

// Preserve the currency and every significant decimal of the original decision,
// even if the display currency or exchange rates have changed since then.
function exactAmount(micros: string, currency: string, locale: string) {
  const digits = micros.padStart(7, "0")
  const value = Number(digits.slice(0, -6)).toLocaleString(locale) + "." + digits.slice(-6).replace(/0{1,4}$/, "")
  return currency === "USD" ? "$" + value : value + " " + currency
}

export function BudgetRefusalInfo({ value, reason, sender }: { value: BudgetRefusal; reason: ReactNode; sender?: Sender }) {
  const { t, locale } = useI18n()
  const time = useTime()
  if ("unrecorded" in value) return <p data-testid="budget-refusal">
    {reason && <>{reason} · </>}{t("request.limit_unrecorded")}
  </p>
  const href = sender && limitPath(value, sender)
  const details = [value.owner_name, t(periods[value.period]), value.resets_at && t("request.reset_time", time.full(value.resets_at))]
  const figures = amounts.flatMap(([key, label]) => {
    const micros = value[key]
    return micros === undefined || !value.currency ? [] : [{ label: t(label), amount: exactAmount(micros, value.currency, locale) }]
  })
  return <section data-testid="budget-refusal" className="wrap-anywhere">
    <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 max-md:pr-2">
      <Heading level={3}>{t(value.paused ? "request.limit_paused" : "request.limit_blocked", t(layers[value.layer]))}</Heading>
      {href && <a href={keepInboxReturn(href)} className={INLINE_LINK}>{t(value.layer === "key" ? "request.current_key" : "request.current_limit")}</a>}
    </div>
    <p className="mt-1 text-muted-foreground">{details.filter(Boolean).join(" · ")}</p>
    {figures.length > 0 && <dl className="mt-3 grid grid-cols-2 gap-3 border-y py-3 md:grid-cols-4">
      {figures.map(({ label, amount }) => <div key={label}>
        <dt className="text-xs text-muted-foreground">{label}</dt>
        <dd className="mt-1 font-semibold tabular-nums">{amount}</dd>
      </div>)}
    </dl>}
  </section>
}
