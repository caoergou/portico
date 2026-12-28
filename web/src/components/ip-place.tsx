import { Peek } from "@/components/peek"
import { useI18n } from "@/i18n"

/** The gateway's answer about an address: internal, a place, or empty without location data. */
export type Place = { internal?: boolean; country?: string; area?: string; operator?: string }

export const validPlace = (p?: Place) => p === undefined || (!!p && typeof p === "object"
  && (p.internal === undefined || typeof p.internal === "boolean") && (p.country === undefined || /^[A-Z]{2}$/.test(p.country))
  && [p.area, p.operator].every((v) => v === undefined || typeof v === "string"))

/** Where an address is, below or beside it. `explain` adds how far to trust it.
 * Nothing without an answer: the address itself is then not known. */
export function IPPlace({ value, explain, className }: { value?: Place; explain?: boolean; className?: string }) {
  const { t, locale } = useI18n()
  if (!value) return null
  const place = value.country && [new Intl.DisplayNames(locale, { type: "region" }).of(value.country), value.area, value.operator].filter(Boolean).join(" · ")
  return <span data-ip-place className={className}>
    {value.internal ? t("ip.internal") : place ? t("ip.approximate", place) : t("ip.unknown")}
    {explain && place && <span className="block text-xs text-muted-foreground">{t("ip.explain")}</span>}
  </span>
}

/** An address in a list. Its place shows on hover, focus or tap. */
export function ListedIP({ value, place }: { value: string; place?: Place }) {
  const { t } = useI18n()
  if (!place) return <>{value}</>
  // Like the time beside it in a row: the area to tap ends at the lines above and below.
  return <Peek label={t("ip.location", value)} className="max-md:after:inset-y-0"
    details={() => <div className="max-w-72 space-y-1 text-xs wrap-anywhere">
      <p className="font-mono select-all">{value}</p>
      <IPPlace value={place} explain className="block" />
    </div>}>{value}</Peek>
}
