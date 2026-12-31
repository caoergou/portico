import { Badge } from "@/components/ui/badge"
import { useI18n } from "@/i18n"
import { money } from "@/lib/currency"
import { useTime } from "@/lib/time-zone"

export type KeyLimitFields = {
  expires_at?: string | null
  allowed_models?: string[] | null
  sub_budget_micros?: number | null
  sub_budget_currency?: string | null
  ip_allowlist_cidr?: string | null
  limits_unreadable?: boolean
}

// The limits set on a key, or an explicit "No limit" so an empty cell is never ambiguous.
export function KeyLimits({ item, now }: { item: KeyLimitFields; now: number }) {
  const { t } = useI18n()
  const time = useTime()
  if (item.limits_unreadable) return <span className="text-destructive">{t("keys.limits_unreadable")}</span>
  const hasBudget = item.sub_budget_micros != null
  const models = item.allowed_models ?? []
  const hasExpiry = !!item.expires_at
  const expired = hasExpiry && Date.parse(item.expires_at!) <= now
  const hasIp = !!item.ip_allowlist_cidr?.trim()
  if (!hasBudget && !models.length && !hasExpiry && !hasIp) return <span className="text-muted-foreground">{t("keys.no_limit")}</span>
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {hasBudget && (
        <Badge variant="outline" className="tabular-nums">
          {t("keys.badge_budget", money(item.sub_budget_micros! / 1_000_000, item.sub_budget_currency || "USD"))}
        </Badge>
      )}
      {models.slice(0, 3).map((modelId) => (
        <Badge key={modelId} variant="outline" className="font-mono text-xs">
          {modelId}
        </Badge>
      ))}
      {models.length > 3 && (
        <Badge variant="outline" title={models.slice(3).join(", ")}>
          +{models.length - 3}
        </Badge>
      )}
      {hasExpiry && (
        <Badge variant="outline" className={expired ? "border-destructive/40 text-destructive" : "tabular-nums"}>
          {expired ? t("keys.badge_expired") : t("keys.badge_expires", time.minute(item.expires_at!))}
        </Badge>
      )}
      {hasIp && (
        <Badge variant="outline" title={item.ip_allowlist_cidr!}>
          {t("keys.badge_ip")}
        </Badge>
      )}
    </div>
  )
}
