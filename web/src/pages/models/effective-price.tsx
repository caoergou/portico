import { useI18n } from "@/i18n"
import type { Price } from "./data"
import { PriceSource } from "./facts"
import type { SupplierStatus } from "./suppliers"
import { completePrice } from "./validation"

export type PriceLayer =
  | "own"
  | "account"
  | "official"
  | "base_model"
  | "catalog"
  | "provider"
  | "plan"
  | "differ"
  | "unpriced"
  | "unknown"

/** Reads which price layer the backend applied. Never recomputes prices on the frontend (INV-14). */
export function effectivePriceLayer(
  price: Price | null | undefined,
  status?: Pick<SupplierStatus, "own_price" | "unpriced">,
  pricesDiffer = false,
): PriceLayer {
  if (pricesDiffer) return "differ"
  if (!completePrice(price)) return status?.unpriced ? "unpriced" : "unknown"
  switch (price.source) {
    case "rate_card":
      return status?.own_price ? "own" : "account"
    case "official":
      return "official"
    case "base_model":
      return "base_model"
    case "catalog":
      return "catalog"
    case "provider":
      return "provider"
    case "plan":
      return "plan"
    default:
      return "unknown"
  }
}

const layerLabels: Record<PriceLayer, "models.layerOwn" | "models.layerAccount" | "models.layerOfficial" | "models.layerBaseModel" | "models.layerCatalog" | "models.layerProvider" | "models.layerPlan" | "models.pricesDiffer" | "models.unpriced" | "models.unknown"> = {
  own: "models.layerOwn",
  account: "models.layerAccount",
  official: "models.layerOfficial",
  base_model: "models.layerBaseModel",
  catalog: "models.layerCatalog",
  provider: "models.layerProvider",
  plan: "models.layerPlan",
  differ: "models.pricesDiffer",
  unpriced: "models.unpriced",
  unknown: "models.unknown",
}

export type EffectivePriceTraceProps = {
  price?: Price | null
  status?: Pick<SupplierStatus, "own_price" | "unpriced">
  pricesDiffer?: boolean
  factorPath?: string
}

/** Which price applies now. A price that carries no account factor was not changed by one, so none is shown. */
export function EffectivePriceTrace({ price, status, pricesDiffer = false, factorPath }: EffectivePriceTraceProps) {
  const { t } = useI18n()
  const layer = effectivePriceLayer(price, status, pricesDiffer)
  const hasPrice = !pricesDiffer && completePrice(price)
  const showSourceDetail = hasPrice && price.source !== "rate_card"
  const activeFactor = hasPrice ? price.cost_factor_bps : undefined

  return (
    <p
      data-price-chain=""
      data-price-layer={layer}
      className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground"
    >
      <span className={layer === "unpriced" || layer === "differ" ? "font-semibold text-warning" : "font-semibold text-foreground"}>
        {t(layerLabels[layer])}
      </span>
      {showSourceDetail && (
        <span className="wrap-anywhere">
          <PriceSource price={price.official_pricing ? price : { ...price, cost_factor_bps: undefined }} unknown={t("models.unknown")} />
        </span>
      )}
      {activeFactor != null && (
        <span data-price-factor={String(activeFactor)} className="tabular-nums">
          {!price?.official_pricing && <>{"· "}{t("models.accountFactor", (activeFactor / 10000).toFixed(activeFactor % 100 ? 4 : 2))}</>}
          {factorPath && (
            <>
              {" "}
              <a href={factorPath} className="inline-flex items-center text-primary underline-offset-4 hover:underline max-md:min-h-11">
                {t("models.changeFactor")}
              </a>
            </>
          )}
        </span>
      )}
    </p>
  )
}
