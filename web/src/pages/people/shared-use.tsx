import * as React from "react"

import { HairlineBar } from "@/components/hairline-bar"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { formatMoney, toDisplay } from "@/lib/currency"
import { usePortal } from "@/lib/portal"
import { memberPath } from "@/lib/routes"
import { cn } from "@/lib/utils"
import { LINK } from "../overview/overview-data"
import { amountPair, formatPoolMicros, validSharedUse, type NamedAccount, type Person, type SharedUse } from "./data"
import { limitVerdict, MissingCosts, periodNow } from "./meter"

const few = 6

// Match formatMoney at half cents, including values such as 1.005.
const decimals = new Intl.NumberFormat("en-US", { useGrouping: false, minimumFractionDigits: 2, maximumFractionDigits: 2 })
const cents = (amount: number) => Number(decimals.format(amount).replace(".", ""))

function roundingNote(t: ReturnType<typeof useI18n>["t"], l: SharedUse) {
  if (l.callers.length < 2 || l.spent === null || l.held === null || l.unpriced_requests || l.used_is_lower_bound) return
  const [currency, total] = toDisplay((l.spent + l.held) / 1e6, l.currency)
  let spent = 0, held = 0, shown = 0
  let small = false
  for (const row of l.callers) {
    if (row.spent === null || row.held === null || row.unpriced_requests) return
    spent += row.spent
    held += row.held
    const micros = row.spent + row.held
    const [, amount] = toDisplay(micros / 1e6, l.currency)
    if (micros > 0 && amount === 0) return
    if (amount > 0 && amount < 0.01) small = true
    shown += cents(amount)
  }
  // Compare the display figures only if both unrounded parts reconcile.
  if (spent !== l.spent || held !== l.held || !Number.isSafeInteger(spent + held)) return
  const rounded = cents(total)
  if (!Number.isSafeInteger(shown) || !Number.isSafeInteger(rounded)) return
  if (small) return t(currency === l.currency ? "people.usedBelowCent" : "people.usedConvertedBelowCent", formatMoney(0.01, currency))
  if (shown === rounded) return
  const gap = formatMoney(Math.abs(shown - rounded) / 100, currency)
  if (currency !== l.currency) return t(shown < rounded ? "people.usedConvertedDown" : "people.usedConvertedUp", gap)
  return t(shown < rounded ? "people.usedRoundedDown" : "people.usedRoundedUp", gap)
}

function Amount({ limit: l, people, accounts }: { limit: SharedUse; people: readonly Person[]; accounts?: readonly NamedAccount[] }) {
  const { t } = useI18n()
  const [all, setAll] = React.useState(false)
  const { percent, word, tone, bar } = limitVerdict(t, l)
  const known = l.spent !== null && l.held !== null
  const shown = all || l.callers.length <= few ? l.callers : l.callers.slice(0, few - 1)
  const note = shown === l.callers ? roundingNote(t, l) : undefined
  return <div className="space-y-1 tabular-nums" data-testid={"shared-use-" + l.period}>
    <p className="flex flex-wrap items-baseline justify-between gap-x-3">
      <span>{t(periodNow[l.period])} · {known ? amountPair(l.spent! + l.held!, l.limit, l.currency) : t("people.limitOf", formatPoolMicros(l.limit, l.currency))}</span>
      <span className={cn("text-xs", known ? tone : "text-warning")}>{known ? [percent, word].filter(Boolean).join(" ") : t("people.usedUnknown")}</span>
    </p>
    {l.used_percent !== null && <HairlineBar pct={l.used_percent} tone={bar} label={[t(periodNow[l.period]), percent, word].filter(Boolean).join(" · ")} className="h-1.5 bg-border" />}
    {l.unpriced_requests > 0 && <p className="text-xs text-muted-foreground"><MissingCosts user="" limit={l} /></p>}
    {!l.callers.length ? <p className="text-xs text-muted-foreground">{t("people.usedByNobody")}</p> : <ul className="divide-y">
      {shown.map((c) => {
        const person = people.find((p) => p.user === c.user)
        const account = accounts?.find((a) => a.id === c.user)
        const amount = c.spent === null || c.held === null ? "" : formatPoolMicros(c.spent + c.held, l.currency)
        return <li key={c.user} className="flex items-baseline justify-between gap-3 py-1.5">
          <span className="min-w-0">
            {person ? <a className={LINK} href={memberPath(c.user)}>{person.name || c.user}</a>
              : account ? <a className={LINK} href={"/people?" + new URLSearchParams({ services: c.user })}>{account.name}</a> : c.user}
            {account && <span className="text-xs text-muted-foreground"> · {t("people.serviceOne")}</span>}
          </span>
          <span className={cn("shrink-0", !amount && "text-warning")}>{!amount ? t("people.usedUnknown") : c.unpriced_requests ? t("people.known", amount) : amount}</span>
        </li>
      })}
    </ul>}
    {note && <p className="text-xs text-muted-foreground">{note}</p>}
    {shown.length < l.callers.length && <Button type="button" variant="link" className="px-0" onClick={() => setAll(true)}>{t("people.usedByAll", l.callers.length)}</Button>}
  </div>
}

/** Who used up the shared limit of a group. The gateway adds up the parts by the rule that refuses requests. */
export function SharedLimitUse({ group, people, accounts }: { group: string; people: readonly Person[]; accounts?: readonly NamedAccount[] }) {
  const { t } = useI18n()
  const read = usePortal<{ limits: SharedUse[] }>("/admin/api/budget-pools/" + encodeURIComponent(group) + "/use", 0, validSharedUse)
  const limits = [...read.data?.limits ?? []].sort((a, b) => (b.used_percent ?? 101) - (a.used_percent ?? 101))
  if (read.data && !limits.length) return null
  return <section className="space-y-3 border-b pb-4" data-testid="shared-use">
    <Heading level={3}>{t("people.usedBy")}</Heading>
    {read.error ? <PortalErrorView error={read.error} retry={read.reload} /> : !read.data ? <PortalLoading />
      : limits.map((l) => <Amount key={l.period} limit={l} people={people} accounts={accounts} />)}
  </section>
}
