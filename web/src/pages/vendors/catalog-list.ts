import { inCurrency, displayCurrency } from "@/lib/currency"
import { catalogRate } from "./account"
import type { Preset, Rate } from "./contract"
import { FLAGSHIP_ECOSYSTEMS, classifyModelType, ecosystemStem, hasLimits, hasPrice, isFirstPartyModel, compareVersion, earlierModels, type CatalogModel } from "./mainstream"

export const SORTS = ["family", "newest", "price"] as const
export type Sort = (typeof SORTS)[number]

/** The release date as precisely as the catalog knows it, or "" when it is not known. */
export function releaseDate(m: CatalogModel): string {
  const match = /^(\d{4})(?:-(0[1-9]|1[0-2])(?:-(0[1-9]|[12]\d|3[01]))?)?$/.exec(m.release_date?.trim() ?? "")
  return match ? match[0] : ""
}

/** A price in the display currency, or in its own currency when there is no rate. */
export function shownPrice(rate: Rate, asCharged = false): { currency: string; input?: number; output?: number } {
  const own = rate.currency?.trim().toUpperCase() || "USD"
  const [[currency, per]] = Object.entries(inCurrency({ [own]: 1 }, asCharged ? own : displayCurrency()))
  const amount = (micros?: number) => micros == null ? undefined : (micros / 1e6) * per
  return { currency, input: amount(rate.input_microdollars_per_1m), output: amount(rate.output_microdollars_per_1m) }
}

const LABELS: Record<string, string> = {
  qwen: "Qwen", qwq: "QwQ", claude: "Claude", gpt: "GPT", gemini: "Gemini", deepseek: "DeepSeek", glm: "GLM", doubao: "Doubao",
  kimi: "Kimi", minimax: "MiniMax", hunyuan: "Hunyuan", grok: "Grok", codestral: "Codestral", magistral: "Magistral",
  ministral: "Ministral", mistral: "Mistral", llama: "Llama", nova: "Nova", step: "Step", command: "Command",
}
// First words of an ID that name a purpose, not a family.
const GENERIC = new Set(["text", "tts", "asr", "embedding", "rerank", "image", "video", "audio", "speech", "chat", "auto", "model", "free"])

function familyKey(m: CatalogModel) {
  const stem = ecosystemStem(m)
  return GENERIC.has(stem) || !/^[a-z]/.test(stem) ? "" : stem
}

export type Family = { key: string; label: string; ids: ReadonlySet<string> }

/**
 * The families of a whole catalog: the provider's own first, then well-known ones,
 * then the rest by size. A family with a single unknown model goes to the last
 * group, whose key is "". Filters never change which group a model is in.
 */
export function modelFamilies(models: CatalogModel[], preset?: Preset): Family[] {
  const members = new Map<string, CatalogModel[]>()
  for (const m of models) {
    const key = familyKey(m)
    members.set(key, [...(members.get(key) ?? []), m])
  }
  for (const [key, rows] of [...members]) {
    if (!key || LABELS[key] || rows.length > 1) continue
    members.delete(key)
    members.set("", [...(members.get("") ?? []), ...rows])
  }
  const rank = (key: string, rows: CatalogModel[]) => {
    if (!key) return 1000
    if (rows.some(m => isFirstPartyModel(m, preset))) return 0
    const known = FLAGSHIP_ECOSYSTEMS.indexOf(key)
    return known >= 0 ? 1 + known : 100
  }
  return [...members]
    .map(([key, rows]) => ({ key, rows, rank: rank(key, rows) }))
    .sort((a, b) => a.rank - b.rank || b.rows.length - a.rows.length || a.key.localeCompare(b.key))
    .map(({ key, rows }) => ({ key, label: LABELS[key] ?? key.charAt(0).toUpperCase() + key.slice(1), ids: new Set(rows.map(m => m.id)) }))
}

function byName(a: CatalogModel, b: CatalogModel) {
  return compareVersion(a, b) || a.id.localeCompare(b.id)
}
const newestFirst = (a: CatalogModel, b: CatalogModel) => releaseDate(b).localeCompare(releaseDate(a)) || byName(a, b)

/** A model bound to another base model has no catalog price of its own; only the gateway knows it. */
export function boundRate(rate: Rate, bound: boolean): Rate {
  return bound ? { currency: "USD" } : rate
}

/** The base model shown on a row: the saved binding wins over a stale draft binding. */
export function boundBaseModel(saved: ReadonlyMap<string, string> | undefined, draft: ReadonlyMap<string, string> | undefined, id: string): string | undefined {
  return saved?.get(id) || draft?.get(id)
}

/** Rows in reading order. What is ticked or already added never affects it. */
export function sortModels(models: CatalogModel[], sort: Sort, bound?: ReadonlySet<string>): CatalogModel[] {
  if (sort === "newest") return [...models].sort(newestFirst)
  if (sort === "price") {
    const target = displayCurrency()
    const price = new Map(models.map(m => {
      const { currency, input } = shownPrice(catalogRate(m))
      return [m, !bound?.has(m.id) && currency === target && input !== undefined ? input : Infinity]
    }))
    return [...models].sort((a, b) => {
      const pa = price.get(a)!, pb = price.get(b)!
      return pa === pb ? newestFirst(a, b) : pa - pb
    })
  }
  const last = new Map(models.map(m => [m, !hasPrice(m) && !hasLimits(m)]))
  return [...models].sort((a, b) => Number(last.get(a)) - Number(last.get(b)) || newestFirst(a, b))
}

/** Picked non-catalog rows stand above the catalog; unchecked fallbacks stay at its end. */
export function splitCatalogExtras(extras: CatalogModel[], selected: ReadonlySet<string>) {
  const added: CatalogModel[] = []
  const remaining: CatalogModel[] = []
  for (const model of extras) (selected.has(model.id) ? added : remaining).push(model)
  return { added, remaining }
}

/** A sort change closes the earlier group and forgets manual picks that are no longer ticked. */
export function resetForSort(selected: ReadonlySet<string>, entered: readonly string[]) {
  return { openSelection: undefined, entered: entered.filter(id => selected.has(id)) }
}

/** The default view promotes recommendations. Explicit sorts keep their own order within each lifecycle. */
export function partitionCatalog(sorted: CatalogModel[], sort: Sort, recommended: ReadonlyMap<string, string>,
  selected: ReadonlySet<string> = new Set(), filtered = false) {
  const older = filtered ? undefined : earlierModels(sorted.filter(m => familyKey(m) || classifyModelType(m) === "embedding"))
  const earlier: CatalogModel[] = []
  const featured: CatalogModel[] = [], regular: CatalogModel[] = [], retired: CatalogModel[] = []
  for (const model of sorted) {
    if (model.retired) retired.push(model)
    else if (sort === "family" && recommended.has(model.id)) featured.push(model)
    else if (older?.has(model.id) && !recommended.has(model.id) && !selected.has(model.id) && model.status !== "configured") earlier.push(model)
    else regular.push(model)
  }
  return { featured, regular, earlier, retired }
}
