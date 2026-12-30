import * as React from "react"
import { XIcon } from "lucide-react"
import { Button } from "@/components/ui/button"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"

/** The one place that names every picked model, whatever the list is filtered to. */
export function SelectionBar({ selected, names, baseModels, change, disabled, children }: {
  baseModels?: ReadonlyMap<string, string>
  selected: string[]; names?: ReadonlyMap<string, string>; change: (selected: string[]) => void; disabled?: boolean; children?: React.ReactNode
}) {
  const { t } = useI18n()
  const listId = React.useId()
  const [open, setOpen] = React.useState(false)
  const limit = useIsMobile() ? 3 : 8
  const more = selected.length - limit
  // The latest picks stay in view when the rest is collapsed.
  const shown = open || more <= 0 ? selected : selected.slice(-limit)
  function label(id: string) {
    const base = baseModels?.get(id)
    return base ? t("vendors.modelPair", id, base) : names?.get(id) ?? id
  }
  function remove(id: string, button: HTMLElement) {
    // Keep the keyboard position: move to the next chip, or the one before.
    const chip = button.closest("li")
    const next = chip?.nextElementSibling ?? chip?.previousElementSibling
    next?.querySelector("button")?.focus()
    change(selected.filter(item => item !== id))
  }
  return <div className="space-y-2" data-testid="vendor-selection">
    {selected.length ? <ul id={listId} aria-label={t("vendors.selected", selected.length)}
      className={cn("flex flex-wrap items-center gap-1.5", open && "max-h-36 snap-y snap-mandatory overflow-y-auto md:max-h-33")}>
      {shown.map(id => <li key={id} className="inline-flex max-w-full snap-start items-center rounded-md bg-muted ps-2 text-xs">
        <span className="truncate" title={baseModels?.has(id) ? label(id) : id}>{label(id)}</span>
        <Button type="button" variant="ghost" size="icon-sm" disabled={disabled} data-chip={id}
          aria-label={t("vendors.removeModel", label(id))} onClick={e => remove(id, e.currentTarget)}><XIcon /></Button>
      </li>)}
    </ul> : <p className="hidden text-xs text-muted-foreground md:block">{t("vendors.noSelection")}</p>}
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="flex flex-wrap items-center gap-x-1 sm:gap-x-3">
        <span className="font-semibold tabular-nums">{selected.length ? t("vendors.selected", selected.length) :
          <><span className="hidden md:inline">{t("vendors.selected", 0)}</span><span className="md:hidden">{t("vendors.startEmpty")}</span></>}</span>
        {more > 0 && <Button type="button" variant="link" size="sm" className="px-0 max-sm:min-w-11" aria-controls={listId}
          aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? t("vendors.fewerModels") : t("vendors.moreModels", more)}
        </Button>}
        {selected.length > 0 && <Button type="button" variant="link" size="sm" className="px-0 max-sm:min-w-11" disabled={disabled}
          onClick={() => change([])}>{t("vendors.clear")}</Button>}
      </span>
      <span className="flex min-w-0 flex-wrap items-center gap-2">{children}</span>
    </div>
  </div>
}
