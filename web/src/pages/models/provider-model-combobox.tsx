import * as React from "react"
import { Check, ChevronDown } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Popover, PopoverAnchor, PopoverContent } from "@/components/ui/popover"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"
import type { Account } from "./data"

export type ProviderModelComboboxProps = {
  account?: Account
  value: string
  onChange: (id: string) => void
  invalid?: boolean
  label?: string
  name?: string
}

/** Searchable combobox for a provider model ID. Accepts custom IDs outside the catalog. */
export function ProviderModelCombobox({
  account,
  value,
  onChange,
  invalid,
  label,
  name = "upstream_model",
}: ProviderModelComboboxProps) {
  const { t } = useI18n()
  const listId = React.useId()
  const errorId = React.useId()
  const inputRef = React.useRef<HTMLInputElement>(null)
  const fieldRef = React.useRef<HTMLDivElement>(null)
  const [open, setOpen] = React.useState(false)
  const [showAll, setShowAll] = React.useState(false)
  const [activeIndex, setActiveIndex] = React.useState(-1)

  const ids = React.useMemo(
    () => account?.sync_state?.upstream?.filter((m) => m.status !== "retired" && m.status !== "unchecked").map((m) => m.id) ?? [],
    [account],
  )
  const needle = showAll ? "" : value.trim().toLowerCase()
  const options = React.useMemo(
    () => (needle ? ids.filter((id) => id.toLowerCase().includes(needle)) : ids),
    [ids, needle],
  )

  React.useEffect(() => {
    if (!open || activeIndex < 0 || activeIndex >= options.length) return
    const el = typeof document !== "undefined" ? document.getElementById(`${listId}-opt-${activeIndex}`) : null
    el?.scrollIntoView?.({ block: "nearest" })
  }, [open, activeIndex, options.length, listId])

  const closePopover = React.useCallback(() => {
    setOpen(false)
    setShowAll(false)
    setActiveIndex(-1)
  }, [])

  const closeAndFocus = React.useCallback(() => {
    closePopover()
    inputRef.current?.focus()
  }, [closePopover])

  function pick(id: string) {
    onChange(id)
    closeAndFocus()
  }

  function handleKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    if (!ids.length) return
    if (e.key === "Escape") {
      if (!open) return
      e.preventDefault()
      e.stopPropagation()
      closeAndFocus()
      return
    }
    if (e.key === "Tab") {
      if (open) closePopover()
      return
    }
    if (e.key === "ArrowDown") {
      e.preventDefault()
      if (!open) {
        setOpen(true)
        setShowAll(ids.includes(value))
        setActiveIndex(0)
        return
      }
      if (options.length) setActiveIndex((i) => (i + 1) % options.length)
      return
    }
    if (e.key === "ArrowUp") {
      e.preventDefault()
      if (!open) {
        setOpen(true)
        setShowAll(ids.includes(value))
        setActiveIndex(options.length - 1)
        return
      }
      if (options.length) setActiveIndex((i) => (i <= 0 ? options.length - 1 : i - 1))
      return
    }
    if (e.key === "Enter" && open) {
      e.preventDefault()
      if (activeIndex >= 0 && activeIndex < options.length) {
        pick(options[activeIndex])
      } else {
        closeAndFocus()
      }
    }
  }

  const activeId = open && activeIndex >= 0 && activeIndex < options.length
    ? `${listId}-opt-${activeIndex}`
    : undefined

  const field = (
    <div ref={fieldRef} className="relative flex items-center">
      <Input
        ref={inputRef}
        name={name}
        role={ids.length > 0 ? "combobox" : undefined}
        aria-autocomplete={ids.length > 0 ? "list" : undefined}
        aria-expanded={ids.length > 0 ? open : undefined}
        aria-controls={ids.length > 0 && open ? listId : undefined}
        aria-activedescendant={activeId}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? errorId : undefined}
        aria-label={label}
        autoComplete="off"
        className={cn("font-mono", ids.length > 0 && "pr-9")}
        required
        maxLength={256}
        value={value}
        onChange={(e) => {
          onChange(e.target.value)
          setShowAll(false)
          setActiveIndex(-1)
          if (ids.length > 0) setOpen(true)
        }}
        onKeyDown={handleKeyDown}
      />
      {ids.length > 0 && (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          data-model-picker-toggle=""
          className="absolute right-1 text-muted-foreground"
          aria-label={t("models.fromCatalog")}
          aria-expanded={open}
          onClick={() => {
            if (open) {
              closeAndFocus()
            } else {
              setShowAll(true)
              setOpen(true)
              setActiveIndex(ids.indexOf(value))
              inputRef.current?.focus()
            }
          }}
        >
          <ChevronDown className={cn("size-4 transition-transform duration-150", open && "rotate-180")} />
        </Button>
      )}
    </div>
  )

  return (
    <div className="space-y-1">
      <label className="block space-y-1">
        <span className="text-xs text-muted-foreground">{label ?? t("models.providerModel")}</span>
        {ids.length > 0 ? (
          <Popover open={open} onOpenChange={(next) => {
            setOpen(next)
            if (!next) {
              setShowAll(false)
              setActiveIndex(-1)
            }
          }}>
            <PopoverAnchor asChild>{field}</PopoverAnchor>
            <PopoverContent
              align="start"
              className="w-(--radix-popover-trigger-width) min-w-64 p-1"
              onOpenAutoFocus={(e) => e.preventDefault()}
              onCloseAutoFocus={(e) => e.preventDefault()}
              // The field belongs to the list: its button closes the list itself.
              onInteractOutside={(e) => {
                if (fieldRef.current?.contains(e.target as Node)) e.preventDefault()
              }}
              onEscapeKeyDown={(e) => {
                e.stopPropagation()
                closeAndFocus()
              }}
            >
              {options.length > 0 ? (
                <ul id={listId} role="listbox" aria-label={t("models.fromCatalog")} className="max-h-60 overflow-y-auto">
                  {options.map((id, i) => {
                    const selected = id === value
                    const active = i === activeIndex
                    return (
                      <li
                        key={id}
                        id={`${listId}-opt-${i}`}
                        role="option"
                        aria-selected={selected}
                        data-option={id}
                        className={cn(
                          "flex cursor-pointer items-center justify-between gap-2 rounded-md px-2 py-1.5 font-mono text-xs outline-none max-md:min-h-11",
                          active && "bg-accent text-accent-foreground",
                          !active && "hover:bg-muted",
                        )}
                        onMouseEnter={() => setActiveIndex(i)}
                        onMouseDown={(e) => e.preventDefault()}
                        onClick={() => pick(id)}
                      >
                        <span className="truncate">{id}</span>
                        {selected && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
                      </li>
                    )
                  })}
                </ul>
              ) : (
                <p data-custom-model-hint="" className="px-2 py-1.5 text-xs text-muted-foreground">
                  {t("models.useCustomModel", value.trim())}
                </p>
              )}
            </PopoverContent>
          </Popover>
        ) : field}
      </label>
      {invalid && <p id={errorId} role="alert" className="text-xs text-destructive">{t("models.badModel")}</p>}
    </div>
  )
}
