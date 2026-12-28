import { localizedRecord, type useI18n } from "@/i18n"

import { unitMoney, unitPair } from "./currency"

type T = ReturnType<typeof useI18n>["t"]

// Embedding and rerank models return no tokens. Their price list has no output price
// or a zero, and neither says anything about a request. A provider that does charge
// for output keeps its price.
export const inputOnly = (type?: string, output?: number | null) =>
  (type === "embedding" || type === "rerank") && !(output != null && output > 0)

/** The price of a model per million tokens. The type is the one the gateway sends. */
export const pricePair = (t: T, type: string | undefined, input: number, output: number, code = "USD") =>
  inputOnly(type, output) ? unitMoney(input, code) + " · " + t("models.inputOnly") : unitPair(input, output, code)

/** A price list of the public catalog. It is official when its owner made the model. */
export type PriceList = { id: string; name: string; display_names?: Record<string, string>; site?: string; official?: boolean }

const sites = { china: "models.siteChina", global: "models.siteGlobal" } as const
const site = (l: PriceList) => l.site && l.site in sites ? l.site as keyof typeof sites : undefined
const ownerName = (locale: string, l: PriceList) => localizedRecord(l.display_names, l.name, locale)

/** The owner of a price list, with its site when it has one list for each. */
export function listOwner(t: T, locale: string, l: PriceList) {
  const at = site(l)
  return at ? t(sites[at], ownerName(locale, l)) : ownerName(locale, l)
}

/** Whose price it is, as the source of a price. */
export function listPrice(t: T, locale: string, l: PriceList) {
  const at = site(l), kind = l.official ? "models.source_official" as const : "models.source_list" as const
  return t(at ? `${kind}_${at}` : kind, ownerName(locale, l))
}
