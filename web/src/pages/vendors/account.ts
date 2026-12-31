import { editableRate } from "../models/validation"
import { groupLabel } from "../overview/overview-data"
import { displayCurrency, inCurrency } from "@/lib/currency"
import { pricePair } from "@/lib/model-price"
export {
  endpoint,
  sanitizePastedBaseURL,
  regionChoiceValue,
  defaultPresetPattern,
  matchingPresetRegion,
  isSubscriptionRegion,
  defaultBillingModeForEndpoint,
  addressConflict,
  protocolAddress,
  validModel,
  validKey,
  serviceAccountAddress,
  iamAddress,
  credentialKind,
  credentialAllowed,
  parseImportDraft,
  parsePaste,
  matchingPreset,
  knownCredential,
  catalogQuery,
  expandEndpoint,
  shouldInterceptSmartPaste,
  type ImportDraft,
  type PasteResult,
} from "./paste-parsers"
import { endpoint, validModel, validKey, credentialAllowed, serviceAccountAddress, iamAddress } from "./paste-parsers"
import { type Account, type BillingMode, type Directory, type Entitlements, type Form, type Model, type OfficialTerms, type Preset, type Rate, type ResolvedPrice, type Route } from "./contract"

/** The label shown for a group in the vendor forms; the built-in default group uses its localized name. */
export function vendorGroupLabel(name: string, adminLabel: string, defaultLabel: string) {
  return name === "selfhost" ? defaultLabel : groupLabel(name, adminLabel)
}

/** Groups preselected on a new account: the configured default groups, or the built-in default group for selfhost. */
export function vendorGroupDefaults(entitlements: Pick<Entitlements, "groups" | "default_groups">, account?: Account) {
  const configured = account ? account.default_groups ?? [] : entitlements.default_groups ?? []
  if (configured.length || account) return configured
  return entitlements.groups.some(g => !g.admin && g.name === "selfhost") ? ["selfhost"] : []
}

/** Every group a provider may be opened to, including the built-in default group. */
export function vendorGroupChoices(entitlements: Pick<Entitlements, "groups" | "default_groups">, account?: Account) {
  const choices = new Set(entitlements.groups.filter(g => !g.admin).map(g => g.name))
  for (const name of vendorGroupDefaults(entitlements, account)) choices.add(name)
  return [...choices]
}

export function suggested(preset?: Preset) {
  return [...new Set(preset?.deployments.map(item => item.model))].slice(0, 5)
}

export function normalizeModel(model: Model, form?: Form) {
  const prefix = form?.model_prefix
  if (!prefix || model.id.startsWith(prefix)) return model
  const id = model.canonical_model_id?.startsWith(prefix) ? model.canonical_model_id : prefix + model.id
  return { ...model, id }
}

export const canPick = (model: Model) =>
  validModel(model.id) && !model.retired && model.gateway_supported !== false && (model.status === undefined || model.status === "new")

export const rateFields = [
  ["input_microdollars_per_1m", "vendors.input"],
  ["output_microdollars_per_1m", "vendors.output"],
  ["cache_read_microdollars_per_1m", "vendors.cacheRead"],
  ["cache_write_microdollars_per_1m", "vendors.cacheWrite"],
] as const

export function rates(form: FormData, previous?: Rate) {
  if (!editableRate(previous)) return
  const savedCurrency = previous?.currency?.trim().toUpperCase() || "USD"
  const typedCurrency = String(form.get("rate_currency") ?? "").trim().toUpperCase()
  const currency = typedCurrency || savedCurrency
  if (!/^[A-Z]{3}$/.test(currency)) throw new Error()
  const card: Rate = { currency }
  for (const [key] of rateFields) {
    const raw = String(form.get(key) ?? "").trim()
    if (!raw) continue
    if (!/^\d+(?:\.\d{1,6})?$/.test(raw)) throw new Error()
    const [units, fraction = ""] = raw.split(".")
    const price = Number(units + fraction.padEnd(6, "0"))
    if (!Number.isSafeInteger(price)) throw new Error()
    card[key] = price
  }
  // The form shows a saved card in the display currency; untouched, it is not rewritten.
  const shown = previous ? rateInDisplay(previous) : previous
  const shownCurrency = shown?.currency?.trim().toUpperCase() || savedCurrency
  if (currency === shownCurrency && shownCurrency !== savedCurrency && rateFields.every(([k]) => card[k] === shown?.[k])) return
  const hasAny = rateFields.some(([k]) => card[k] !== undefined)
  if (rateFields.some(([k]) => card[k] !== previous?.[k]) || (hasAny && currency !== savedCurrency)) return card
}

export function formatCostFactorInput(bps?: number | null): string {
  if (bps == null || !Number.isFinite(bps) || bps < 0 || bps === 10000) return ""
  return (bps / 10000).toFixed(4).replace(/\.?0+$/, "")
}

/** A decimal as an integer of its last place, or undefined when it is not one. */
function fixed(raw: string, places: number) {
  const [, units, fraction = ""] = /^(\d+)(?:\.(\d+))?$/.exec(raw.trim()) ?? []
  if (units === undefined || fraction.length > places) return
  const value = Number(units + fraction.padEnd(places, "0"))
  return Number.isSafeInteger(value) ? value : undefined
}

/** The terms of an account that charges official prices. Undefined while a number
 * is missing or malformed: none of them has a default. */
export function officialTerms(factor: string, currency: string, rate: string) {
  const cost_factor_bps = fixed(factor, 4)
  const rate_micros = currency === "USD" ? 1_000_000 : fixed(rate, 6)
  if (!cost_factor_bps || cost_factor_bps > 1_000_000 || !/^[A-Z]{3}$/.test(currency) || !rate_micros || rate_micros > 1e12) return
  return { cost_factor_bps, official_pricing: { currency, rate_micros } }
}

export const sameTerms = (a?: OfficialTerms | null, b?: OfficialTerms | null) =>
  a?.currency === b?.currency && a?.rate_micros === b?.rate_micros

export function parseBillingPolicy(form: FormData, saved?: Account): Pick<Draft, "billing_mode" | "cost_factor_bps" | "preferred_currency" | "official_pricing"> {
  const rawMode = String(form.get("billing_mode") ?? "").trim() || "paygo"
  if (rawMode !== "paygo" && rawMode !== "subscription_quota" && rawMode !== "free_pool") throw new Error()
  const rawFactor = String(form.get("cost_factor") ?? "").trim()
  // Without the official prices an empty multiplier means 1. With them it has to be stated.
  if (form.has("official_pricing") && !officialTerms(rawFactor, "USD", "")) throw new OfficialPricingError("officialMultiplierMissing")
  let bps: number | undefined
  if (rawFactor) {
    if (!/^\d+(?:\.\d{1,4})?$/.test(rawFactor)) throw new Error()
    const [units, fraction = ""] = rawFactor.split(".")
    const parsed = Number(units + fraction.padEnd(4, "0"))
    if (!Number.isSafeInteger(parsed) || parsed < 0 || parsed > 1000000) throw new Error()
    bps = parsed
  }
  const rawPref = String(form.get("preferred_currency") ?? "").trim().toUpperCase()
  if (rawPref && !/^[A-Z]{3}$/.test(rawPref)) throw new Error()

  const out: ReturnType<typeof parseBillingPolicy> = {}
  const priorMode = (saved?.billing_mode ?? "").trim()
  if (rawMode !== "paygo" || (priorMode && priorMode !== "paygo")) {
    out.billing_mode = rawMode
  }
  const priorBPS = saved?.cost_factor_bps
  if (bps !== undefined && bps !== 10000) {
    out.cost_factor_bps = bps
  } else if (priorBPS != null && priorBPS !== 10000) {
    out.cost_factor_bps = 10000
  }
  const priorPref = (saved?.preferred_currency ?? "").trim().toUpperCase()
  if (rawPref) {
    out.preferred_currency = rawPref
  } else if (priorPref) {
    out.preferred_currency = ""
  }
  if (form.has("official_pricing")) {
    const terms = officialTerms(rawFactor, String(form.get("official_currency") ?? ""), String(form.get("official_rate") ?? ""))
    if (!terms) throw new OfficialPricingError("invalidOfficialPricing")
    Object.assign(out, terms)
  } else if (saved?.official_pricing && form.has("official_pricing_shown")) {
    out.official_pricing = null
  }
  return out
}

export class OfficialPricingError extends Error {
  readonly key: "officialMultiplierMissing" | "invalidOfficialPricing"
  constructor(key: OfficialPricingError["key"]) {
    super(key)
    this.key = key
  }
}

export function catalogRate(model: Model): Rate {
  const source = model.catalog_rate_card
  const cur = source?.currency?.trim().toUpperCase() || "USD"
  if (!/^[A-Z]{3}$/.test(cur)) return { currency: "USD" }
  const rate: Rate = { currency: cur }
  const perMtok = [model.input_per_mtok, model.output_per_mtok, model.cache_read_per_mtok, model.cache_write_per_mtok]
  rateFields.forEach(([key], i) => {
    const fallback = perMtok[i]
    const micro = source?.[key] ?? (fallback == null || fallback < 0 ? undefined : fallback === 0 ? 0 : Math.max(1, Math.round(fallback * 1e6)))
    if (micro !== undefined && Number.isSafeInteger(micro) && micro >= 0) rate[key] = micro
  })
  return rate
}

export function suggestedRate(model: Model): Rate | undefined {
  const src = model.suggested_rate_card
  if (!src || src.input_microdollars_per_1m == null || src.output_microdollars_per_1m == null) return undefined
  if (src.currency != null && typeof src.currency !== "string") return undefined
  if (src.tiers != null && !Array.isArray(src.tiers)) return undefined
  const cur = src.currency?.trim().toUpperCase() || "USD"
  if (!/^[A-Z]{3}$/.test(cur)) return undefined
  const rate: Rate = {
    currency: cur,
    input_microdollars_per_1m: src.input_microdollars_per_1m,
    output_microdollars_per_1m: src.output_microdollars_per_1m,
    ...(src.cache_read_microdollars_per_1m != null && { cache_read_microdollars_per_1m: src.cache_read_microdollars_per_1m }),
    ...(src.cache_write_microdollars_per_1m != null && { cache_write_microdollars_per_1m: src.cache_write_microdollars_per_1m }),
    ...(src.tiers != null && { tiers: src.tiers.map(tier => ({ ...tier })) }),
    ...(src.explicit_cache_read_microdollars_per_1m != null && { explicit_cache_read_microdollars_per_1m: src.explicit_cache_read_microdollars_per_1m }),
    ...(src.cache_write_1h_microdollars_per_1m != null && { cache_write_1h_microdollars_per_1m: src.cache_write_1h_microdollars_per_1m }),
    ...(src.explicit_cache_read_bps != null && { explicit_cache_read_bps: src.explicit_cache_read_bps }),
    ...(src.cache_write_1h_bps != null && { cache_write_1h_bps: src.cache_write_1h_bps }),
  }
  return editableRate(rate) ? rate : undefined
}

// The gateway resolves all four prices for a saved route. A sync snapshot
// can be older and must never replace either of its cache prices.
export function resolvedRate(price: ResolvedPrice | null | undefined): Rate {
  if (!price) return { currency: "USD" }
  return catalogRate({
    id: "", input_per_mtok: price.input, output_per_mtok: price.output,
    cache_read_per_mtok: price.cache_read, cache_write_per_mtok: price.cache_write,
    catalog_rate_card: { currency: price.currency },
  })
}

/** The terms of an account that charges official prices now. A plan has no price per request. */
export const contractOf = (account?: { billing_mode?: string; official_pricing?: OfficialTerms }) =>
  (account?.billing_mode || "paygo") === "paygo" ? account?.official_pricing : undefined

/** A price as a form shows it, in the currency in which the typed amounts are saved and
 * charged. That is the one of the contract, or of a price that a person typed before.
 * At other accounts it is the display currency. */
export function rateToEdit(rate: Rate, own: boolean, contract?: OfficialTerms): Rate {
  if (!contract) return rateInDisplay(rate)
  return own || rate.currency === contract.currency ? rate : { currency: contract.currency }
}

/** The default prices in use. Official prices replace them, as in the gateway. */
export const defaultRate = (account: Pick<Account, "rate_card" | "official_pricing">) => account.official_pricing ? undefined : account.rate_card

// The account's current default, when present, takes precedence over a
// catalog preview when currencies match.
export function accountRates(prices: Map<string, Rate>, defaults?: Rate) {
  if (!defaults || prices.size === 0) return prices
  const defaultCurrency = defaults.currency?.trim().toUpperCase() || "USD"
  if (!editableRate(defaults)) throw new Error()
  const effective = new Map<string, Rate>()
  for (const [id, price] of prices) {
    if (!editableRate(price)) throw new Error()
    const priceCurrency = price.currency?.trim().toUpperCase() || "USD"
    const rate: Rate = {
      ...price,
      currency: priceCurrency,
      input_microdollars_per_1m: price.input_microdollars_per_1m,
      output_microdollars_per_1m: price.output_microdollars_per_1m,
    }
    delete rate.cache_read_microdollars_per_1m
    delete rate.cache_write_microdollars_per_1m
    if (priceCurrency === defaultCurrency) {
      if (defaults.cache_read_microdollars_per_1m != null) rate.cache_read_microdollars_per_1m = defaults.cache_read_microdollars_per_1m
      if (defaults.cache_write_microdollars_per_1m != null) rate.cache_write_microdollars_per_1m = defaults.cache_write_microdollars_per_1m
    } else {
      if (price.cache_read_microdollars_per_1m != null) rate.cache_read_microdollars_per_1m = price.cache_read_microdollars_per_1m
      if (price.cache_write_microdollars_per_1m != null) rate.cache_write_microdollars_per_1m = price.cache_write_microdollars_per_1m
    }
    effective.set(id, rate)
  }
  return effective
}

// Preserve untouched cached rates when cache inputs are omitted, or update/clear
// them when edited explicitly. Changing currency starts a fresh card without old-currency fields.
export function editRate(previous: Rate, input: string, output: string, currency?: string, cacheRead?: string, cacheWrite?: string) {
  const form = new FormData()
  form.set("input_microdollars_per_1m", input)
  form.set("output_microdollars_per_1m", output)
  if (cacheRead !== undefined) form.set("cache_read_microdollars_per_1m", cacheRead)
  if (cacheWrite !== undefined) form.set("cache_write_microdollars_per_1m", cacheWrite)
  const updated = rates(form)
  if (!editableRate(previous) || updated?.input_microdollars_per_1m == null ||
      updated.output_microdollars_per_1m == null) throw new Error()
  const saved = previous.currency?.trim().toUpperCase() || "USD"
  const nextCurrency = currency?.trim().toUpperCase() || saved
  if (!/^[A-Z]{3}$/.test(nextCurrency)) throw new Error()
  if (nextCurrency !== saved) {
    const fresh: Rate = {
      currency: nextCurrency,
      input_microdollars_per_1m: updated.input_microdollars_per_1m,
      output_microdollars_per_1m: updated.output_microdollars_per_1m,
      ...(previous.explicit_cache_read_bps != null && { explicit_cache_read_bps: previous.explicit_cache_read_bps }),
      ...(previous.cache_write_1h_bps != null && { cache_write_1h_bps: previous.cache_write_1h_bps }),
    }
    if (cacheRead !== undefined && updated.cache_read_microdollars_per_1m != null) fresh.cache_read_microdollars_per_1m = updated.cache_read_microdollars_per_1m
    if (cacheWrite !== undefined && updated.cache_write_microdollars_per_1m != null) fresh.cache_write_microdollars_per_1m = updated.cache_write_microdollars_per_1m
    return fresh
  }
  const merged: Rate = {
    ...previous,
    currency: saved,
    input_microdollars_per_1m: updated.input_microdollars_per_1m,
    output_microdollars_per_1m: updated.output_microdollars_per_1m,
  }
  if (cacheRead !== undefined) {
    if (updated.cache_read_microdollars_per_1m != null) merged.cache_read_microdollars_per_1m = updated.cache_read_microdollars_per_1m
    else delete merged.cache_read_microdollars_per_1m
  }
  if (cacheWrite !== undefined) {
    if (updated.cache_write_microdollars_per_1m != null) merged.cache_write_microdollars_per_1m = updated.cache_write_microdollars_per_1m
    else delete merged.cache_write_microdollars_per_1m
  }
  return merged
}

// A price card in the display currency, rounded to the micro-unit. A card whose
// currency has no rate, or that cannot be edited, is returned as it is.
export function rateInDisplay<R extends Rate>(r: R): R {
  const from = r.currency?.trim().toUpperCase() || "USD", to = displayCurrency()
  const per = inCurrency({ [from]: 1 }, to)[to]
  if (from === to || !per || !editableRate(r)) return r
  const out: Rate = { ...r, currency: to }
  for (const [key] of rateFields) {
    const v = r[key]
    if (v != null) out[key] = Math.round(v * per)
  }
  if (r.explicit_cache_read_microdollars_per_1m != null) out.explicit_cache_read_microdollars_per_1m = Math.round(r.explicit_cache_read_microdollars_per_1m * per)
  if (r.cache_write_1h_microdollars_per_1m != null) out.cache_write_1h_microdollars_per_1m = Math.round(r.cache_write_1h_microdollars_per_1m * per)
  if (r.tiers) {
    out.tiers = r.tiers.map(tier => ({
      ...tier,
      ...(tier.input_microdollars_per_1m != null && { input_microdollars_per_1m: Math.round(tier.input_microdollars_per_1m * per) }),
      ...(tier.output_microdollars_per_1m != null && { output_microdollars_per_1m: Math.round(tier.output_microdollars_per_1m * per) }),
      ...(tier.cache_read_microdollars_per_1m != null && { cache_read_microdollars_per_1m: Math.round(tier.cache_read_microdollars_per_1m * per) }),
      ...(tier.cache_write_microdollars_per_1m != null && { cache_write_microdollars_per_1m: Math.round(tier.cache_write_microdollars_per_1m * per) }),
    }))
  }
  return out as R
}

export function formatRatePair(t: Parameters<typeof pricePair>[0], r: Rate, type?: string) {
  const code = r.currency?.trim().toUpperCase() || "USD"
  return pricePair(t, type, r.input_microdollars_per_1m! / 1e6, r.output_microdollars_per_1m! / 1e6, code)
}

export type Billing = Pick<Account, "billing_mode" | "cost_factor_bps" | "preferred_currency" | "rate_card">

/** The price of a model that is not saved yet and gets none by hand. The gateway
 * states the price of a saved one. */
export function priceBeforeSaving(model: Model, billing: Billing = {}): (ResolvedPrice & { source: string }) | undefined {
  if (billing.billing_mode === "subscription_quota" || billing.billing_mode === "free_pool") return { source: "plan", currency: "USD", input: 0, output: 0 }
  const complete = (r?: Rate) => r?.input_microdollars_per_1m != null && r.output_microdollars_per_1m != null
  const price = (r: Rate, factor = 1) => ({ currency: r.currency?.trim().toUpperCase() || "USD",
    input: r.input_microdollars_per_1m! / 1e6 * factor, output: r.output_microdollars_per_1m! / 1e6 * factor })
  if (complete(billing.rate_card)) return { source: "rate_card", ...price(billing.rate_card!) }
  const listed = catalogRate(model), bps = billing.cost_factor_bps ?? 10000
  if (!complete(listed)) return
  return { source: model.catalog_rate_card?.source || "catalog", ...price(listed, bps / 10000), ...(bps !== 10000 && { cost_factor_bps: bps }) }
}

export type Draft = {
  name: string; base_url: string; provider?: string; credential_env: string; proxy: string
  default_groups: string[]; auto_sync: boolean; icon: string; weight: number; rate_card?: Rate
  billing_mode?: BillingMode; cost_factor_bps?: number; preferred_currency?: string
  official_pricing?: OfficialTerms | null
}

const pricedBy = ["base_url", "provider", "credential_env", "billing_mode", "cost_factor_bps", "preferred_currency",
  "official_pricing"] as const

/** The part of a save that decides prices, as the gateway is asked for them before the
 * save. It is taken from the same draft, so nothing can be sent that was not shown. */
export const priceRequest = (saved: Account, draft: Draft) => JSON.stringify({ revision: saved.revision,
  ...Object.fromEntries(pricedBy.map(key => [key, draft[key]])) })

// Construct the write shape explicitly. Echoing the whole view would resend
// the directory (up to 1,000 entries), masked hints and other read-only data.
export function accountWrite(saved: Account | undefined, draft: Draft, key: string, reseal: boolean, routes = saved?.deployments ?? [], form?: Form) {
  const secret = key.trim()
  const base = endpoint(draft.base_url)
  if (!base || (secret && (!validKey(secret) || reseal))) throw new Error()
  if (!credentialAllowed(secret, form, draft.base_url)) throw new Error()
  if (saved?.has_secret && !secret && endpoint(saved.base_url)?.origin !== base.origin) throw new Error()
  if (saved?.has_secret && !secret && form?.service_account_addresses && !serviceAccountAddress(form, draft.base_url)) throw new Error()
  if (saved?.has_secret && !secret && form?.iam_addresses && !iamAddress(form, draft.base_url)) throw new Error()
  // The gateway preserves a saved rate when a route omits its card.
  // Avoid re-encoding unrelated prices, including integers outside JS precision.
  const prior = new Map(saved?.deployments.map(d => [d.id, d.rate_card]))
  const deployments = routes.map(({ rate_card, ...row }) => {
    if (!rate_card || rate_card === prior.get(row.id)) return row
    if (!editableRate(rate_card)) throw new Error()
    return { ...row, rate_card }
  })
  return {
    ...draft, id: saved?.id ?? randomID(), revision: saved?.revision ?? 0,
    deployments,
    ...(secret ? { api_key: secret, ...(saved?.has_secret && { rotate_key: true }) } : {}),
    ...(saved?.has_secret && reseal && { reseal: true }),
  }
}

export function modelRef(account: Account, route: Route, directory: Directory) {
  const slug = directory.channel_status[route.id]?.provider_id || account.provider
  if (route.enabled && slug && directory.model_summaries?.[route.public_model]?.providers?.includes(slug))
    return slug + "/" + route.public_model
}

// getRandomValues is also available on a private HTTP installation.
export function randomID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(12)), n => n.toString(16).padStart(2, "0")).join("")
}