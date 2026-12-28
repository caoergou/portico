import { Section } from "@/components/facts"
import { useI18n } from "@/i18n"
import { en } from "@/i18n/en"
import { CopyValue } from "../reference/blocks"
import type { Adjustment } from "./data"

type Key = keyof typeof en
const known = (key: string, fallback: Key) => key in en ? key as Key : fallback

const effectText = (effect: string) => known(`adjust.effect.${effect}`, "adjust.effect.unknown")

// What the gateway changed for one provider, grouped by what it can affect. The
// gateway sends the kinds in this order with their effect.
export function Adjustments({ items, account }: { items: Adjustment[]; account?: string }) {
  const { t } = useI18n()
  const effects = [...new Set(items.map(a => effectText(a.effect)))]
  const codes = items.flatMap(a => a.codes)
  return <Section title={account ? t("adjust.title_for", account) : t("adjust.title")}>
    <p className="mt-1 text-muted-foreground">{t("adjust.count", codes.length)}</p>
    <dl data-testid="request-adjustments" className="mt-2 border-t">
      {effects.map(effect => <div key={effect} className="grid gap-x-3 gap-y-1 border-b py-2 md:grid-cols-4">
        <dt className={effect === "adjust.effect.none" ? "text-muted-foreground" : "font-semibold text-foreground"}>{t(effect)}</dt>
        <dd className="space-y-2 md:col-span-3">
          {items.filter(a => effectText(a.effect) === effect).map(a => <div key={a.kind}>
            <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-foreground">{t(known(`adjust.${a.kind}`, "adjust.other"))}{a.names?.map(name =>
              <code key={name} className="rounded-sm bg-muted px-1 text-xs">{name}</code>)}</div>
            <p className="text-xs text-muted-foreground">{t(known(`adjust.${a.kind}.why`, "adjust.other.why"))}</p>
          </div>)}
        </dd>
      </div>)}
    </dl>
    <details className="mt-1">
      <summary className="cursor-pointer py-2 text-muted-foreground max-md:py-3">{t("adjust.codes")}</summary>
      <CopyValue label={t("adjust.codes.use")} value={codes.join("\n")} />
    </details>
  </Section>
}
