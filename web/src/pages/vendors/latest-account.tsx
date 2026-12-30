import { useI18n } from "@/i18n"
import { CheckIcon, MinusIcon } from "lucide-react"
import { microInput } from "../models/validation"
import { groupLabel } from "../overview/overview-data"
import { Mark } from "./artwork"
import { rateFields, sameTerms } from "./account"
import type { Account, Directory } from "./contract"

/** Only public settings. A change to a key never displays its value. */
export function LatestAccount({ before, current, directory, groupNames }: { before: Account; current: Account; directory: Directory; groupNames?: Map<string, string> }) {
  const { t } = useI18n()
  const proxy = current.proxy || "system"
  const price = current.rate_card
  const changes = [
    before.name !== current.name && [t("vendors.name"), current.name],
    before.provider !== current.provider && [t("vendors.identifier"), current.provider],
    before.base_url !== current.base_url && [t("vendors.address"), current.base_url],
    before.proxy !== current.proxy && [t("vendors.proxy"), directory.proxy_labels?.[proxy] ?? (proxy === "direct" ? t("vendors.direct") : proxy === "system" ? t("vendors.system") : t("vendors.unknown"))],
    before.weight !== current.weight && [t("vendors.weight"), current.weight],
    before.credential_env !== current.credential_env && [t("vendors.env"), current.credential_env || "—"],
    (before.masked_hint !== current.masked_hint || before.has_secret !== current.has_secret) && [t("vendors.credential")],
    JSON.stringify(before.default_groups) !== JSON.stringify(current.default_groups) &&
      [t("vendors.groups"), current.default_groups?.map(g => groupNames?.get(g) || groupLabel(g, t("overview.flow.admin_group"))).join(t("vendors.listSeparator")) || t("vendors.adminsOnlyShort")],
    before.billing_mode !== current.billing_mode && [t("vendors.billingMode"), t(`vendors.billingShort.${current.billing_mode ?? "paygo"}`)],
    before.cost_factor_bps !== current.cost_factor_bps && [t("vendors.costFactor"), (current.cost_factor_bps ?? 10000) / 10000],
    before.preferred_currency !== current.preferred_currency && [t("vendors.preferredCurrency"), current.preferred_currency || t("vendors.preferredCurrencyAuto")],
    !sameTerms(before.official_pricing, current.official_pricing) && [t("vendors.officialPricing"), current.official_pricing ? t("vendors.officialRate", current.official_pricing.currency) + " " + current.official_pricing.rate_micros / 1e6 : t("vendors.officialPricingOff")],
    JSON.stringify(before.deployments) !== JSON.stringify(current.deployments) && [t("vendors.routes"), current.deployments.length],
    ...rateFields.map(([key, label]) => (before.rate_card?.[key] !== price?.[key] ||
      (price?.[key] != null && before.rate_card?.currency !== price.currency)) &&
      [t("vendors.defaultRatesHeading"), t(label), price?.[key] == null ? "—" : microInput(price[key]) + " " + price.currency]),
  ]
  const icon = before.icon !== current.icon
  const daily = before.auto_sync !== current.auto_sync
  return <>
    {icon && <p className="flex items-center gap-2">{t("vendors.art")}<Mark provider={current.provider} icon={current.icon} /></p>}
    {daily && <p className="flex items-center gap-2">{t("vendors.daily")}{current.auto_sync ? <CheckIcon /> : <MinusIcon />}</p>}
    {changes.map((pair, i) => pair && <p key={i}>{pair.join(" · ")}</p>)}
    {!icon && !daily && !changes.some(Boolean) && <p>{current.name}</p>}
  </>
}
