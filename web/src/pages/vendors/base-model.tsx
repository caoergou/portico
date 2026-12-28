import * as React from "react"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { useOptions } from "@/lib/use-options"
import { Button } from "@/components/ui/button"
import { validModel } from "./account"
import { releaseDate } from "./catalog-list"
import type { Catalog, Model } from "./contract"

// The price is left out: only the gateway knows which one applies.
export function BaseModel({ value, change, add, validate, choice, choose, pending, children }: {
  choice?: Model; choose: (model?: Model) => void; pending: boolean
  /** What the chosen model can do. */
  children?: React.ReactNode
  value: string; change: (value: string) => void; add: () => void; validate: (data: Catalog) => boolean
}) {
  const { t } = useI18n()
  const id = React.useId()
  const [open, setOpen] = React.useState(false)
  const query = value.trim()
  const path = "/admin/api/model-catalog?" + new URLSearchParams({ sort: "newest", q: query })
  const { data, loading, error, reload } = usePortal<Catalog>(open || query ? path : null, 200, validate)
  const rows = data?.available ? data.models : []
  const expanded = open && rows.length > 0
  const { id: list, index, highlight, keys, option } = useOptions(expanded ? rows.length : 0, i => {
    choose(rows[i].model)
    close()
  }, -1)
  const field = React.useRef<HTMLInputElement>(null)
  const results = React.useRef<HTMLDivElement>(null)
  React.useEffect(() => {
    if (expanded) results.current?.scrollIntoView({ block: "nearest" })
  }, [expanded])
  const label = t("vendors.baseModelLabel")
  function close() {
    setOpen(false)
    highlight(-1)
  }
  function clear() {
    choose()
    field.current?.focus()
  }
  function use() {
    choose({ id: query })
    field.current?.focus() // the button goes away
    close()
  }
  function retry() {
    field.current?.focus()
    setOpen(true) // Escape closed it with the focus still here
    reload()
  }
  function navigate(e: React.KeyboardEvent<HTMLInputElement>) {
    if (e.nativeEvent.isComposing) return
    if (choice) {
      if (e.key !== "Enter") return
      e.preventDefault()
      add()
    } else if (e.key === "Escape" && open) {
      e.preventDefault()
      e.stopPropagation()
      close()
    } else if (!expanded && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      e.preventDefault()
      setOpen(true)
      highlight(e.key === "ArrowUp" && rows.length ? rows.length - 1 : 0)
    } else if (e.key === "ArrowUp" && index < 0) {
      e.preventDefault()
      highlight(rows.length - 1)
    } else if (e.key === "Enter" && index < 0) {
      e.preventDefault()
      close()
      add()
    } else keys.onKeyDown(e)
  }
  return <div className="space-y-1 text-xs" onBlur={e => { if (!e.currentTarget.contains(e.relatedTarget)) close() }}>
    <label className="block" htmlFor={id}>{label}</label>
    <div className="flex items-center gap-2">
      <Input ref={field} id={id} readOnly={!!choice} aria-invalid={pending} role="combobox" aria-autocomplete="list" aria-expanded={expanded}
        aria-controls={expanded ? list : undefined} aria-activedescendant={keys["aria-activedescendant"]}
        aria-describedby={id + "-help " + id + "-status" + (pending ? " " + id + "-error" : "")} value={choice?.name || choice?.id || value} data-testid="vendor-manual-base-model"
        className="scroll-mb-64" autoComplete="off" spellCheck={false} placeholder={t("vendors.baseModelPlaceholder")}
        onFocus={() => setOpen(!choice)} onClick={() => setOpen(!choice)}
        onChange={e => { change(e.target.value); setOpen(true); highlight(-1) }} onKeyDown={navigate} />
      {choice && <Button type="button" variant="link" size="sm" onClick={clear}>{t("vendors.baseRemove")}</Button>}
    </div>
    {pending && <p id={id + "-error"} role="alert" className="text-destructive">{t("vendors.baseChoose")} {!validModel(query) && t("vendors.baseModelError")}</p>}
    {choice && <div role="status">{children}</div>}
    {loading && <PortalLoading />}
    {error && <div onMouseDown={e => e.preventDefault()}><PortalErrorView error={error} retry={retry} /></div>}
    <p id={id + "-status"} role="status" className="text-muted-foreground">
      {data && (!data.available ? t("vendors.baseUnavailable")
        : [query && !rows.length && validModel(query) && t("vendors.notInCatalog"), data.refresh_failed && t("vendors.syncError")].filter(Boolean).join(" · "))}
    </p>
    {expanded && <div ref={results} id={list} role="listbox" aria-label={label} onMouseDown={e => e.preventDefault()}
      className="max-h-44 scroll-mb-48 divide-y overflow-y-auto rounded-md border bg-background">
      {rows.map(({ model, provider_id, provider_name }, i) => (
        <button key={provider_id + "/" + model.id} {...option(i)} aria-selected={false} data-active={i === index || undefined}
          className="block w-full cursor-pointer px-2 py-1.5 text-start wrap-anywhere data-active:bg-accent data-active:text-accent-foreground max-sm:min-h-11">
          <span className="block text-sm">{model.name || model.id}</span>
          <span className="text-muted-foreground">{model.name && model.name !== model.id && model.id + " · "}
            {t("vendors.baseList", provider_name || provider_id)} · <span className="whitespace-nowrap">{releaseDate(model) ? t("vendors.baseReleased", releaseDate(model)) : t("vendors.releaseUnknown")}</span>
            {(model.retired || model.status === "retired" || model.status === "deprecated") && " · " + t("vendors.retired")}</span>
        </button>
      ))}
    </div>}
    {expanded && data?.truncated && <p className="text-muted-foreground">{t("vendors.baseMore", rows.length)}</p>}
    <p id={id + "-help"} className="text-muted-foreground">{t("vendors.baseModelHint")}</p>
    {query && validModel(query) && (!expanded || pending) && <Button type="button" variant="outline" size="sm"
      onMouseDown={e => e.preventDefault()} onClick={use}>{t("vendors.baseUse")}</Button>}
  </div>
}
