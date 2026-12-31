import * as React from "react"
import { Check, Plus, Search, X } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NativeSelect } from "@/components/ui/native-select"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { useOptions } from "@/lib/use-options"
import { cn } from "@/lib/utils"

type Option = { value: string; label: string; note?: string; /** For a label that is only a part, such as the start of an ID. */ full?: string }

/** One filter of a list. An empty value means that it does not filter.
 * "choice" has a list of values (`note` tells an entry from its namesakes; `none` says what no value means, when it is not everything), "text" one typed value that the gateway checks
 * (`checking` while it does, `error` when it refused, `retry` when it gave no
 * answer; `shown` hears when the field, which says so, comes and goes), "flag" is on or off. */
export type FilterField = { id: string; label: string; value: string } & (
  | { kind: "choice"; options: readonly Option[]; mono?: boolean; none?: string }
  | { kind: "text"; placeholder: string; checking?: boolean; error?: string; retry?: () => void; shown?: (on: boolean) => void }
  | { kind: "flag"; on: string })
type Choice = Extract<FilterField, { kind: "choice" }>
type Text = Extract<FilterField, { kind: "text" }>
type Change = (id: string, value: string) => void
type Leave = (chip: HTMLElement | null) => void

// A longer list gets a search field.
const SCAN = 8

// A link can ask for a value that the list does not have.
const choices = ({ options, value }: Choice): readonly Option[] => !value || options.some((o) => o.value === value) ? options : [...options, { value, label: value }]

const optionText = (o?: Option) => [o?.label, o?.note].filter(Boolean).join(" · ")

// The name of a flag already says it all.
const valueText = (field: FilterField) => field.kind === "flag" ? ""
  : field.kind === "choice" ? optionText(choices(field).find((o) => o.value === field.value)) : field.value

function ChoiceMenu({ field, choose }: { field: Choice; choose: (value: string) => void }) {
  const { t } = useI18n()
  const [query, setQuery] = React.useState("")
  const searchable = choices(field).length > SCAN
  const needle = query.trim().toLowerCase()
  const options = choices(field).filter((o) => !needle || `${optionText(o)} ${o.value}`.toLowerCase().includes(needle))
  const { id, index, highlight, keys, option } = useOptions(options.length, (i) => choose(options[i].value),
    Math.max(0, options.findIndex((o) => o.value === field.value)))
  // The focus is on the search field, or on a short list itself, which has more keys.
  const listKeys = { ...keys, onKeyDown: (e: React.KeyboardEvent) => {
    if (!options.length) return
    if (e.key === " ") choose(options[index].value)
    else if (e.key === "Home" || e.key === "End") highlight(e.key === "Home" ? 0 : options.length - 1)
    else return keys.onKeyDown(e)
    e.preventDefault()
  } }
  const find = t("filters.find", field.label.toLowerCase())
  return <>
    {searchable && <label className="relative block">
      <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
      <Input type="search" role="combobox" aria-expanded aria-controls={id} aria-label={find} placeholder={find} autoComplete="off" className="pl-8"
        value={query} onChange={(e) => { setQuery(e.currentTarget.value); highlight(0) }} {...keys} />
    </label>}
    <div role="listbox" id={id} aria-label={field.label} tabIndex={searchable ? -1 : 0} {...(!searchable && listKeys)}
      className="max-h-72 overflow-y-auto rounded-md outline-none">
      {options.map((o, i) => <button key={o.value} {...option(i)} data-value={o.value}
        aria-selected={o.value === field.value} data-active={i === index || undefined}
        className={cn("flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-2.5 py-2 text-left wrap-anywhere data-active:bg-accent data-active:text-accent-foreground",
          field.mono && "font-mono text-xs")}>
        <span className="min-w-0">{o.label}{o.note && <> <span className="text-xs text-muted-foreground">{o.note}</span></>}</span>
        {o.value === field.value && <Check aria-hidden className="size-4 shrink-0 text-primary" />}
      </button>)}
    </div>
    {!options.length && <p role="status" className="px-2.5 py-2 text-muted-foreground">{t(needle ? "filters.no_match" : "filters.empty")}</p>}
  </>
}

// The gateway decides what a value may be; `error` is its answer to the one in effect.
function TextField({ field, change, close, id, typed }: {
  field: Text; change: (value: string) => void
  /** In a menu: closes it. Without a menu the field applies when it loses the focus. */
  close?: () => void
  id?: string
  /** Whether the field holds a text that is not applied yet. */
  typed?: (on: boolean) => void
}) {
  const { t } = useI18n()
  const { value, checking, error, retry, shown } = field
  // What was typed for the filter in effect. Another filter replaces it.
  const [draft, setDraft] = React.useState({ base: value, text: value })
  const [sent, setSent] = React.useState<string>()
  const text = draft.base === value ? draft.text : value
  const same = text.trim() === value
  const refused = !!error && same, unanswered = !!retry && same
  const hint = React.useId()
  React.useEffect(() => { shown?.(true); return () => shown?.(false) }, [shown])
  const apply = () => {
    const next = text.trim()
    setSent(next)
    setDraft({ base: next, text: next })
    typed?.(false)
    if (next !== value) change(next)
    else if (close) retry?.()
  }
  // A menu closes once the gateway has accepted the value.
  const done = sent !== undefined && sent === value && !checking && !error && !retry
  React.useEffect(() => { if (done) close?.() }, [done, close])
  return <form onSubmit={(e) => { e.preventDefault(); apply() }}>
    <div className="flex gap-2">
      <Input id={id} aria-label={id ? undefined : field.label} placeholder={field.placeholder} autoComplete="off" spellCheck={false} maxLength={64} data-filter-input={field.id}
        value={text} aria-invalid={refused} aria-describedby={refused || unanswered ? hint : undefined} onBlur={close ? undefined : apply}
        onChange={(e) => { setSent(undefined); setDraft({ base: value, text: e.target.value }); typed?.(e.target.value.trim() !== value) }} />
      {close && <Button type="submit" variant="outline">{t("filters.apply")}</Button>}
    </div>
    {refused && <p id={hint} role="alert" className="mt-1.5 text-xs text-destructive">{error}</p>}
    {unanswered && <p id={hint} className="mt-1.5 text-xs text-destructive">{t("filters.unanswered")}</p>}
  </form>
}

/** What opens below a chip. */
export function FilterMenu({ field, change, close }: { field: Choice | Text; change: (value: string) => void; close: () => void }) {
  return field.kind === "text" ? <TextField field={field} change={change} close={close} />
    : <ChoiceMenu field={field} choose={(value) => { if (value !== field.value) change(value); close() }} />
}

// The chips and the button after them have one height.
const height = "h-8 max-md:h-11"
const part = "inline-flex min-w-0 cursor-pointer items-center gap-1.5 rounded-full outline-none focus-visible:ring-2 focus-visible:ring-ring"

function Chip({ field, change, leave }: { field: FilterField; change: Change; leave: Leave }) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  const close = React.useCallback(() => setOpen(false), [])
  const trigger = React.useRef<HTMLButtonElement>(null)
  const on = !!field.value
  const value = valueText(field)
  const refused = field.kind === "text" && !!field.error
  const remove = () => { leave(trigger.current); change(field.id, "") }
  const props = { ref: trigger, type: "button" as const, "data-filter": field.id, "data-value": field.value, className: cn(part, "h-full px-2.5", value && "pr-2") }
  const name = value ? <>
    <span className="shrink-0">{field.label}</span>
    <span className={cn("max-w-48 truncate font-semibold", refused ? "text-destructive" : "text-primary")}>{value}</span>
  </> : <>{!on && <Plus aria-hidden className="size-3.5 shrink-0" />}<span className={cn("truncate", on && "font-semibold text-primary")}>{field.label}</span></>
  return <span className={cn("inline-flex max-w-full items-center rounded-full border text-sm whitespace-nowrap", height,
    on ? refused ? "border-destructive bg-destructive/10" : "border-primary bg-primary/10"
      : "border-dashed border-input text-muted-foreground hover:bg-muted hover:text-foreground max-md:hidden",
    "has-aria-expanded:border-solid has-aria-expanded:text-foreground has-aria-expanded:ring-2",
    refused ? "has-aria-expanded:ring-destructive/30" : "has-aria-expanded:border-primary has-aria-expanded:ring-ring/30")}>
    {field.kind === "flag" ? <button {...props} aria-pressed={on} onClick={() => on ? remove() : change(field.id, "1")}>
      {name}{on && <X aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />}
    </button> : <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button {...props} title={on ? field.kind === "choice" && choices(field).find((o) => o.value === field.value)?.full || value : undefined} aria-label={on ? t("filters.on", field.label, value) : t("filters.off", field.label)}>{name}</button>
      </PopoverTrigger>
      <PopoverContent align="start" collisionPadding={16} aria-label={field.label} className={field.kind === "text" ? "w-80" : "gap-1.5 p-1.5"}>
        <FilterMenu field={field} change={(next) => change(field.id, next)} close={close} />
      </PopoverContent>
    </Popover>}
    {value && <>
      <span aria-hidden className={cn("h-4 border-s", refused ? "border-destructive/30" : "border-primary/30")} />
      <button type="button" data-remove={field.id} aria-label={t("filters.remove", field.label, value)} onClick={remove}
        className={cn(part, "h-full shrink-0 justify-center px-2 text-muted-foreground hover:text-foreground")}><X aria-hidden className="size-3.5" /></button>
    </>}
  </span>
}

type Shared = { fields: readonly FilterField[]; change: Change; clear: () => void }

/** One chip for each filter. On a phone only the active ones. */
function FilterChips({ fields, change, clear, leave, group }: Shared & { leave: Leave; group: React.RefObject<HTMLDivElement | null> }) {
  const { t } = useI18n()
  const active = fields.some((f) => f.value)
  return <div ref={group} role="group" aria-label={t("filters.label")} className={cn("flex flex-wrap items-center gap-1.5 max-md:gap-2", !active && "max-md:hidden")}>
    {fields.slice(0, -1).map((field) => <Chip key={field.id} field={field} change={change} leave={leave} />)}
    {/* The last chip and the button wrap together, so the button never has a line of its own. */}
    <span className="contents md:inline-flex md:items-center md:gap-2">
    {fields.slice(-1).map((field) => <Chip key={field.id} field={field} change={change} leave={leave} />)}
    {active && <button type="button" className={cn(part, height, "px-1 text-sm font-semibold text-primary underline-offset-4 hover:underline max-md:hidden")}
      onClick={() => { leave(group.current?.querySelector("button") ?? null); clear() }}>{t("filters.clear")}</button>}
    </span>
  </div>
}

/** All filters on a phone, each below its name. `action` closes the sheet and says what is
 * behind it, or `plain` while a typed value makes that out of date. `stay` takes the focus
 * when the last filter, and with it the button, went away. */
function FilterSheet({ fields, change, clear, action, plain, button, stay, className }: Shared & {
  action: string; plain: string; button: React.RefObject<HTMLButtonElement | null>; stay: () => void; className?: string
}) {
  const { t } = useI18n()
  const phone = useIsMobile()
  const [open, setOpen] = React.useState(false)
  const [typed, setTyped] = React.useState(false)
  // It closes only onto values that the gateway has accepted.
  const [leaving, setLeaving] = React.useState(false)
  const id = React.useId()
  // A wider window has the chips. A hidden sheet would still hold the focus and the scrolling.
  if (open && (!phone || !fields.length)) setOpen(false)
  const texts = fields.filter((f) => f.kind === "text")
  const problem = texts.find((f) => f.error || f.retry)
  const [stops, setStops] = React.useState(0)
  if (leaving && !texts.some((f) => f.checking)) {
    setLeaving(false)
    if (problem) setStops(stops + 1)
    else setOpen(false)
  }
  // The field says why the sheet stays, so it comes into view.
  const show = React.useEffectEvent(() => document.getElementById(id + problem?.id)?.focus())
  React.useEffect(() => { if (stops) show() }, [stops])
  // Some phones leave the focus in the field on a tap. Taking it applies what was typed.
  const leave = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.currentTarget.focus()
    for (const f of texts) f.retry?.()
    setLeaving(true)
  }
  const count = fields.filter((f) => f.value).length
  return <Sheet open={open} onOpenChange={(next) => { setOpen(next); setTyped(false); setLeaving(false) }}>
    {!!fields.length && <SheetTrigger asChild><Button ref={button} type="button" variant="outline" data-filter-sheet className={cn("md:hidden", className)}>{count ? t("filters.count", count) : t("filters.label")}</Button></SheetTrigger>}
    <SheetContent aria-describedby={undefined} closeLabel={t("filters.close")} className="w-full! gap-0 md:hidden"
      onCloseAutoFocus={(e) => { if (!phone || !button.current?.getClientRects().length) { e.preventDefault(); stay() } }}>
      <SheetHeader className="border-b py-5"><SheetTitle>{t("filters.label")}</SheetTitle></SheetHeader>
      <div className="min-h-0 flex-1 space-y-4 overflow-y-auto p-4">
        {fields.map((field) => <div key={field.id} className="space-y-1.5">
          <label htmlFor={id + field.id} className="block font-semibold">{field.label}</label>
          {field.kind === "text" ? <TextField field={field} id={id + field.id} typed={(on) => { setTyped(on); if (on) setLeaving(false) }} change={(value) => change(field.id, value)} />
            : <NativeSelect className="w-full" id={id + field.id} data-filter-input={field.id} value={field.value} onChange={(e) => change(field.id, e.target.value)}>
              <option value="">{field.kind === "choice" && field.none || t("filters.all")}</option>
              {(field.kind === "flag" ? [{ value: "1", label: field.on }] : choices(field)).map((o) => <option key={o.value} value={o.value}>{optionText(o)}</option>)}
            </NativeSelect>}
        </div>)}
      </div>
      <SheetFooter className="grid grid-cols-2 border-t">
        <Button variant="outline" disabled={!count && !typed} onClick={(e) => { e.currentTarget.focus(); clear() }}>{t("filters.clear")}</Button>
        <Button data-filter-show aria-busy={leaving} onClick={leave}>{leaving ? t("filters.checking") : typed ? plain : action}</Button>
      </SheetFooter>
    </SheetContent>
  </Sheet>
}

/** The bar above a list. The search, the period and, on a phone, the button with the filters
 * share a row, `more` stands at its end, or below it on a phone; the chips stand below them. Search and period have their own way back, so
 * `clear` leaves them alone. */
export function ListFilters({ search, period, more, lead, aside, action, plain, ...shared }: Shared & {
  /** Without a search the chips stand beside the period. */
  search?: React.ReactNode
  period?: React.ReactNode
  /** The ways to other views of the same entries. */
  more?: React.ReactNode
  /** Stands before the chips, also on a phone: the counts of a list that is read as a whole. */
  lead?: React.ReactNode
  /** Stands at the end of the row of the chips, such as how many entries are left. */
  aside?: React.ReactNode
  action?: string
  plain?: string
}) {
  const { t } = useI18n()
  const { fields } = shared
  const bar = React.useRef<HTMLDivElement>(null)
  const chips = React.useRef<HTMLDivElement>(null)
  const sheet = React.useRef<HTMLButtonElement>(null)
  const stay = () => (chips.current ?? bar.current)?.querySelector("button")?.focus()
  // What has the focus of a removed filter until the list answers with other fields.
  const left = React.useRef<{ control: HTMLElement | null; fields: readonly FilterField[] }>(null)
  const leave: Leave = (chip) => {
    const control = sheet.current?.getClientRects().length ? sheet.current : chip
    control?.focus()
    left.current = { control, fields }
  }
  // A filter that only a link sets goes away with its value. The focus stays in the bar.
  React.useEffect(() => {
    const last = left.current
    if (!last || last.fields === fields) return
    left.current = null
    if (!last.control?.isConnected && [document.body, last.control].includes(document.activeElement as HTMLElement)) stay()
  }, [fields])
  const show = t("filters.show")
  return <div ref={bar} className={search ? "space-y-2.5" : "flex flex-wrap items-center gap-2"}>
    <div className={cn("flex flex-wrap gap-2", !search && "max-md:w-full")}>
      {search && <div className={cn("min-w-0 flex-1", period && "max-md:basis-full")}>{search}</div>}
      {period}
      <FilterSheet button={sheet} stay={stay} {...shared} action={action ?? show} plain={plain ?? show} className={period ? "flex-1" : undefined} />
      {more && <div className="flex flex-wrap gap-2 max-md:basis-full">{more}</div>}
    </div>
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 empty:hidden">
      {lead}
      {!!fields.length && <FilterChips group={chips} leave={leave} {...shared} />}
      {aside && <span className="ms-auto text-xs text-muted-foreground tabular-nums">{aside}</span>}
    </div>
  </div>
}

/** The states of a list that is read as a whole, each with its number. A list that the gateway
 * pages cannot count them and has a chip instead. */
export function CountFilter<T extends string>({ value, options, choose, className }: {
  value: T; options: readonly { id: T; label: string; count: string }[]; choose: (id: T) => void; className?: string
}) {
  const { t } = useI18n()
  const change = (id: string) => { if (id) choose(id as T) }
  return <ToggleGroup type="single" spacing={1} value={value} onValueChange={change} aria-label={t("filters.label")} className={cn("max-w-full flex-wrap justify-start", className)}
    onKeyDown={(e) => selectOnArrow(e.currentTarget, options.map((o) => o.id), value, e.key, change)}>
    {options.map((o) => <ToggleGroupItem key={o.id} value={o.id} data-filter={o.id} className="max-md:text-xs">
      {o.label} <span className="text-xs tabular-nums text-muted-foreground">{o.count}</span>
    </ToggleGroupItem>)}
  </ToggleGroup>
}
