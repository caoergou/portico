import * as React from "react"
import { ChevronDownIcon, ChevronRightIcon } from "lucide-react"

import { ModelBrandMark } from "@/components/brand-mark"
import { useI18n } from "@/i18n"
import { displayCurrency, toDisplay, unitAmount } from "@/lib/currency"
import { inputOnly } from "@/lib/model-price"
import { cn } from "@/lib/utils"
import { modelFamilies, sortModels, type Family } from "../vendors/catalog-list"
import { MODEL_TYPES, type CatalogModel, type CatalogModelType } from "../vendors/mainstream"
import { tokens, type Price, type Summary } from "./data"
import { SupplierDot } from "./result"

// The parts of every list of models: the provider catalog, the models of a group
// and a list that is only read.

/** An input and an output price in one currency. A missing one is undefined. */
export type ShownPrice = { currency: string; input?: number; output?: number }
type Shown = { price: ShownPrice; type?: string }

export function priceText({ input, output }: ShownPrice, type?: string) {
  if (input === undefined && output === undefined) return
  const text = (v?: number) => v === undefined ? "—" : unitAmount(v)
  return inputOnly(type, output) ? text(input) : text(input) + " / " + text(output)
}

/** The column header names the display currency. A phone has no header, and another currency is always named. */
export function PriceText({ price, type }: Shown) {
  const { t } = useI18n()
  const text = priceText(price, type)
  if (!text) return <span className="text-muted-foreground">{t("models.unpriced")}</span>
  return <>
    {text}
    <span className={cn("text-xs text-muted-foreground", price.currency === displayCurrency() && "sm:hidden")}>
      {" " + t("vendors.priceUnit", price.currency)}
    </span>
    {inputOnly(type, price.output) && <span className="text-xs text-muted-foreground"> · {t("models.inputOnly")}</span>}
  </>
}

/** Without a unit when the rows are not in the display currency and each names its own. */
export function PriceHead({ className, unit = true }: { className?: string; unit?: boolean }) {
  const { t } = useI18n()
  return <span className={cn("shrink-0 text-end", className)}>{t("vendors.priceHead")}{unit && <><br />{t("vendors.priceUnit", displayCurrency())}</>}</span>
}

type RowSelection = {
  checked: boolean
  tickable: boolean
  disabled?: boolean
  highlight?: boolean
  toggle: () => void
}
type RowProps = {
  id: string
  name?: string
  title?: string
  pick?: RowSelection
  muted?: boolean
  mark?: React.ReactNode
  /** Short facts beside the name. */
  notes?: React.ReactNode
  /** Facts on the line of the ID. */
  facts?: string
  /** Lines below the name. */
  details?: React.ReactNode
  /** A column that belongs to the row: a click on it ticks the model. */
  aside?: React.ReactNode
  /** Actions at the end of the row, which never tick the model. */
  end?: React.ReactNode
  /** Let the aside wrap under the name, then stack the actions on phones. */
  endBelow?: boolean
  children?: React.ReactNode
}

// scroll-mb keeps a row reached by keyboard above a fixed bar.
export function ModelRow({ id, name, title, pick, muted, mark, notes, facts, details, aside, end, endBelow, children }: RowProps) {
  const Row = pick ? "label" : "div"
  return <div data-model-id={id} className={cn("group/model border-b px-2.5 last:border-b-0", pick?.highlight ? "bg-primary/10" : pick?.tickable && "hover:bg-muted")}>
    <div className={cn("flex items-center gap-x-4", endBelow ? "max-sm:flex-wrap" : "max-sm:items-start")}>
      <Row className={cn("flex min-h-11 min-w-0 grow items-center gap-3 py-2 max-sm:items-start", endBelow && "max-sm:basis-full", pick?.tickable && "cursor-pointer")}>
        {pick && <input type="checkbox" className="size-4 shrink-0 scroll-mb-40 accent-primary max-sm:mt-0.5" checked={pick.checked}
          disabled={pick.disabled} onChange={pick.toggle} />}
        {mark && <span className="shrink-0 max-sm:mt-0.5">{mark}</span>}
        <span className={cn("flex min-w-0 grow items-center gap-x-4", endBelow ? "flex-wrap" : "max-sm:flex-wrap")}>
          <span className={cn("min-w-0 grow wrap-anywhere max-sm:basis-full", endBelow && "sm:basis-40")}>
            <span className="flex flex-wrap items-baseline gap-x-2">
              <span className={cn("font-semibold", muted && "text-muted-foreground")} title={title}>{name || id}</span>
              {notes}
            </span>
            {name && name !== id && !facts && <code className="block text-xs text-muted-foreground">{id}</code>}
            {facts && <span className="block text-xs text-muted-foreground">{name && name !== id && <><code>{id}</code> · </>}<span className="whitespace-nowrap">{facts}</span></span>}
            {details}
          </span>
          {aside}
        </span>
      </Row>
      {end}
    </div>
    {children}
  </div>
}

/** One family of models under a header that stays in view and folds its rows. */
export function FamilySection({ label, count, accessibleLabel, open, fold, box, headerClassName, children }: {
  label: string
  accessibleLabel?: string
  count: React.ReactNode
  open: boolean
  fold: () => void
  box?: React.ReactNode
  /** Overrides the header, for a list whose page scrolls on a phone. */
  headerClassName?: string
  children: React.ReactNode
}) {
  const Chevron = open ? ChevronDownIcon : ChevronRightIcon
  return <section aria-label={label || undefined}>
    {label && <div className={cn("sticky top-0 z-1 flex bg-muted", headerClassName)}>
      {box}
      <button type="button" aria-label={accessibleLabel} aria-expanded={open} onClick={fold}
        className={cn("flex min-h-9 min-w-0 grow cursor-pointer items-center gap-1.5 px-2.5 text-start text-sm focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden focus-visible:ring-inset max-sm:min-h-11", box && "ps-0")}>
        <Chevron className="size-4" />
        <span className="grow font-semibold">{label}</span>
        <span className="text-muted-foreground tabular-nums">{count}</span>
      </button>
    </div>}
    {open && children}
  </section>
}

/** What a row says about a model, whether a provider or the configuration file supplies it. */
export type ListedModel = Pick<Summary, "public_model" | "display_name" | "canonical_model_id" | "family" | "model_type" | "context" | "max_output" | "release_date" | "retired"
  | "supplier_status"> & {
  /** Null when the model has no price, absent when its price is not known. */
  price?: Price | null
  configured?: boolean
}

// The same in the shape the catalog helpers read.
const asCatalog = (s: ListedModel): CatalogModel => ({ id: s.public_model, name: s.display_name, family: s.family, model_type: s.model_type,
  context: s.context, max_output: s.max_output, release_date: s.release_date })

/** The type the gateway sends. The page never guesses one from the name. */
export const modelType = (s: ListedModel): CatalogModelType | "unknown" => MODEL_TYPES.find((type) => type === s.model_type) ?? "unknown"

/** Every model of the instance by family. The families never depend on who may use which. */
export function familiesOf(models: ListedModel[]): Family[] {
  return modelFamilies(models.map(asCatalog))
}

export function inReadingOrder<M extends ListedModel>(models: M[]): M[] {
  const byID = new Map(models.map((s) => [s.public_model, s]))
  return sortModels(models.map(asCatalog), "family").map((m) => byID.get(m.id)!)
}

function summaryPrice(p: Price | null): ShownPrice {
  if (!p?.currency) return { currency: displayCurrency() }
  const [currency] = toDisplay(0, p.currency)
  const at = (v?: number | null) => v == null || !Number.isFinite(v) || v < 0 ? undefined : toDisplay(v, p.currency)[1]
  return { currency, input: at(p.input), output: at(p.output) }
}

/** A model as the gateway describes it, with a link to its page if it has one. `leave` can hold the link back and follow it later. */
export function SummaryRow({ model: s, pick, notes, details, leave }: {
  model: ListedModel
  pick?: RowSelection
  notes?: React.ReactNode
  details?: React.ReactNode
  leave?: (event: React.MouseEvent, page: string) => void
}) {
  const { t } = useI18n()
  const page = "/models?" + new URLSearchParams({ model: s.public_model })
  const type = modelType(s)
  const name = s.display_name || s.public_model
  return <ModelRow id={s.public_model} name={s.display_name} pick={pick} mark={<ModelBrandMark model={s} />}
    notes={<>
      {s.retired && <span className="text-xs text-muted-foreground">{t("vendors.retired")}</span>}
      {s.supplier_status && !["working", "untested", "unknown"].includes(s.supplier_status) && <span className="text-xs"><SupplierDot status={s.supplier_status} /></span>}
      {notes}
    </>}
    facts={type === "unknown" ? [t("models.typeUnknown"), s.context && t("models.contextShort", tokens(s.context))].filter(Boolean).join(" · ")
      : type !== "chat" ? t(`vendors.type.${type}`) : s.context ? t("models.contextShort", tokens(s.context)) : t("models.contextUnknown")}
    details={details}
    aside={<span className="w-44 shrink-0 text-end text-sm tabular-nums max-sm:w-auto max-sm:text-start">{s.price === undefined
      ? <span className="text-muted-foreground"><span aria-hidden>—</span><span className="sr-only">{t("status.unknown")}</span></span>
      : <PriceText price={summaryPrice(s.price)} type={s.model_type} />}</span>}
    end={s.configured ? <span aria-hidden className="invisible px-1 max-sm:hidden">{t("models.viewShort")}</span> : <a href={page} aria-label={t("models.viewNamed", name)}
      onClick={(e) => { if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) leave?.(e, page) }}
      className="inline-flex min-h-9 shrink-0 items-center px-1 text-primary hover:underline max-sm:-mt-1 max-sm:min-w-11 max-sm:justify-end">{t("models.viewShort")}</a>} />
}

/** The header of the price column above a list of SummaryRow. */
export function SummaryHead({ className }: { className?: string }) {
  const { t } = useI18n()
  return <div aria-hidden className={cn("flex items-end justify-end gap-4 text-xs text-muted-foreground max-sm:hidden", className)}>
    <PriceHead />
    <span className="invisible px-1 text-sm">{t("models.viewShort")}</span>
  </div>
}

const shownFamilies = 3

/** How many of the models are in each of the largest families. The counts add up to the number of models. */
export function familyCounts(models: ListedModel[], all: ListedModel[]): { label: string; count: number }[] {
  const rows = familiesOf(all).map((f) => ({ label: f.label, count: models.filter((s) => f.ids.has(s.public_model)).length }))
  const largest = rows.filter((r) => r.label && r.count).sort((a, b) => b.count - a.count).slice(0, shownFamilies)
  const rest = models.length - largest.reduce((sum, r) => sum + r.count, 0)
  return rest > 0 ? [...largest, { label: "", count: rest }] : largest
}

/** "Family A · Family B · Other". Always one line. */
export function FamilyCount({ models, all }: { models: ListedModel[]; all: ListedModel[] }) {
  const { t } = useI18n()
  const text = familyCounts(models, all).map((r) => `${r.label || t("vendors.otherFamilies")}\u00a0${r.count}`).join(" · ")
  return text ? <span className="block min-w-0 truncate text-xs text-muted-foreground tabular-nums" title={text}>{text}</span> : null
}

/** The models by family, to read. `all` is every model of the instance. */
export function ModelNames<M extends ListedModel>({ models, all, details }: { models: M[]; all: ListedModel[]; details?: (model: M) => React.ReactNode }) {
  const { t } = useI18n()
  const [folded, setFolded] = React.useState<ReadonlySet<string>>(new Set())
  const sorted = React.useMemo(() => inReadingOrder(models), [models])
  const families = React.useMemo(() => familiesOf(all), [all])
  return <div className="border-y">
    {families.map((f) => {
      const rows = sorted.filter((s) => f.ids.has(s.public_model))
      return rows.length > 0 && <FamilySection key={f.key} label={f.label || t("vendors.otherFamilies")} count={rows.length}
        open={!folded.has(f.key)} fold={() => setFolded(toggled(folded, f.key))}>
        {rows.map((s) => <SummaryRow key={s.public_model} model={s} details={details?.(s)} />)}
      </FamilySection>
    })}
  </div>
}

export function toggled(set: ReadonlySet<string>, key: string): ReadonlySet<string> {
  const next = new Set(set)
  if (!next.delete(key)) next.add(key)
  return next
}
