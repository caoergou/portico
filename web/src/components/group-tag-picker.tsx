import * as React from "react"
import { Check, ChevronDown, Lock, X } from "lucide-react"

import { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { cn } from "@/lib/utils"

export type GroupTagOption = {
  id: string
  label: string
  meta?: string
  source?: string
  locked?: boolean
  lockedHint?: string
}

type GroupTagPickerProps = {
  options: readonly GroupTagOption[]
  value: readonly string[]
  onChange: (next: string[]) => void
  onRemove?: (id: string, button: HTMLButtonElement) => void
  addRef?: React.RefObject<HTMLButtonElement | null>
  disabled?: boolean
  allowCustom?: boolean
  placeholder: string
  addLabel: string
  searchPlaceholder: string
  emptyText: string
  selectAllLabel?: string
  clearAllLabel?: string
  selectedCountLabel?: (count: number) => string
  customLabel?: (value: string) => string
  removeLabel?: (label: string) => string
  ariaLabel?: string
  testId?: string
}

export function GroupTagPicker({
  options,
  value,
  onChange,
  onRemove,
  addRef,
  disabled = false,
  allowCustom = false,
  placeholder,
  addLabel,
  searchPlaceholder,
  emptyText,
  selectAllLabel,
  clearAllLabel,
  selectedCountLabel,
  customLabel,
  removeLabel,
  ariaLabel,
  testId,
}: GroupTagPickerProps) {
  const [open, setOpen] = React.useState(false)
  const [query, setQuery] = React.useState("")
  const [activeIndex, setActiveIndex] = React.useState(0)
  const localTrigger = React.useRef<HTMLButtonElement>(null)
  const triggerRef = addRef ?? localTrigger
  const inputRef = React.useRef<HTMLInputElement>(null)
  const bulkRef = React.useRef<HTMLButtonElement>(null)
  const listId = React.useId()

  const optionMap = React.useMemo(() => {
    const map = new Map<string, GroupTagOption>()
    for (const opt of options) {
      map.set(opt.id, opt)
    }
    return map
  }, [options])

  const selectedSet = React.useMemo(() => new Set(value), [value])

  const selectedItems = React.useMemo(() => {
    const items: GroupTagOption[] = []
    const seen = new Set<string>()
    for (const opt of options) {
      if (selectedSet.has(opt.id)) {
        items.push(opt)
        seen.add(opt.id)
      }
    }
    if (allowCustom) {
      for (const raw of value) {
        if (!seen.has(raw)) {
          items.push({ id: raw, label: raw })
          seen.add(raw)
        }
      }
    }
    return items
  }, [allowCustom, options, selectedSet, value])

  const normalizedQuery = query.trim().toLowerCase()
  const filtered = React.useMemo(() => {
    if (!normalizedQuery) return options
    return options.filter((opt) => {
      return opt.label.toLowerCase().includes(normalizedQuery) || opt.id.toLowerCase().includes(normalizedQuery)
    })
  }, [normalizedQuery, options])

  const customCandidate = React.useMemo(() => {
    if (!allowCustom) return ""
    const trimmed = query.trim()
    if (!trimmed) return ""
    if (optionMap.has(trimmed) || selectedSet.has(trimmed)) return ""
    return trimmed
  }, [allowCustom, optionMap, query, selectedSet])

  const unlockedOptions = React.useMemo(() => options.filter((o) => !o.locked), [options])
  const allUnlockedSelected =
    unlockedOptions.length > 0 && unlockedOptions.every((o) => selectedSet.has(o.id))

  function changeOpen(next: boolean) {
    setOpen(next)
    setQuery("")
    setActiveIndex(0)
  }

  function toggleOption(id: string) {
    if (disabled) return
    const opt = optionMap.get(id)
    if (opt?.locked) return
    if (selectedSet.has(id)) {
      onChange(value.filter((v) => v !== id))
    } else {
      onChange([...value, id])
    }
    setQuery("")
    setActiveIndex(0)
  }

  function addCustomValue(raw: string) {
    if (disabled || !allowCustom) return
    const trimmed = raw.trim()
    if (!trimmed || selectedSet.has(trimmed)) return
    onChange([...value, trimmed])
    setQuery("")
    setActiveIndex(0)
  }

  function toggleBulk() {
    if (disabled || unlockedOptions.length === 0) return
    if (allUnlockedSelected) {
      const unlockedSet = new Set(unlockedOptions.map((o) => o.id))
      onChange(value.filter((id) => !unlockedSet.has(id)))
      return
    }
    const next = new Set(value)
    for (const opt of unlockedOptions) {
      next.add(opt.id)
    }
    const ordered: string[] = []
    for (const opt of options) {
      if (next.has(opt.id)) ordered.push(opt.id)
    }
    if (allowCustom) {
      for (const id of next) {
        if (!optionMap.has(id)) ordered.push(id)
      }
    }
    onChange(ordered)
  }

  const totalActionRows = filtered.length + (customCandidate ? 1 : 0)
  const highlightedIndex = totalActionRows > 0 && activeIndex < totalActionRows ? activeIndex : 0

  function handleKeyDown(event: React.KeyboardEvent<HTMLInputElement>) {
    if ((event.key === "ArrowDown" || event.key === "ArrowUp") && totalActionRows > 0) {
      event.preventDefault()
      const next = (highlightedIndex + (event.key === "ArrowDown" ? 1 : -1) + totalActionRows) % totalActionRows
      setActiveIndex(next)
      document.getElementById(`${listId}-${next}`)?.scrollIntoView({ block: "nearest" })
      return
    }
    if (event.key === "Enter") {
      event.preventDefault()
      if (customCandidate && (filtered.length === 0 || highlightedIndex >= filtered.length)) {
        addCustomValue(customCandidate)
        return
      }
      const target = filtered[highlightedIndex] ?? filtered[0]
      if (target && !target.locked) {
        toggleOption(target.id)
      }
      return
    }
    if (event.key === "Backspace" && !query) {
      const lastRemovable = [...selectedItems].reverse().find((item) => !item.locked)
      if (lastRemovable) {
        event.preventDefault()
        onChange(value.filter((v) => v !== lastRemovable.id))
      }
    }
  }

  return (
    <Popover open={open && !disabled} onOpenChange={changeOpen}>
      <PopoverAnchor asChild>
        <div
          data-testid={testId}
          className={cn(
            "flex min-h-9 w-full min-w-0 flex-wrap items-center gap-1 rounded-lg border border-input bg-background px-2 py-1 text-sm has-[>[data-group-picker-trigger]:focus-visible]:ring-2 has-[>[data-group-picker-trigger]:focus-visible]:ring-ring",
            disabled && "opacity-60",
          )}
        >
          {selectedItems.map((item) => (
            <span
              key={item.id}
              data-group-tag={item.id}
              title={item.lockedHint ?? item.meta ?? item.label}
              className="inline-flex max-w-full items-center self-stretch rounded-md border bg-muted/60 pl-2 text-xs font-medium text-foreground"
            >
              {item.locked && <Lock className="mr-1 size-3 shrink-0 text-muted-foreground" aria-hidden />}
              <span className="min-w-0 py-1 wrap-anywhere last:pr-2"><span>{item.label}</span>
                {item.source && <span className="block font-normal text-muted-foreground">{item.source}</span>}
              </span>
              {!item.locked && (
                <button
                  type="button"
                  data-group-remove={item.id}
                  disabled={disabled}
                  aria-label={removeLabel ? removeLabel(item.label) : item.label}
                  onClick={event => {
                    if (onRemove) return onRemove(item.id, event.currentTarget)
                    onChange(value.filter((v) => v !== item.id))
                    // This button goes away with its group.
                    triggerRef.current?.focus({ preventScroll: true })
                  }}
                  className="inline-flex size-11 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-muted hover:text-foreground disabled:pointer-events-none md:pointer-fine:size-7"
                >
                  <X className="size-3" />
                </button>
              )}
            </span>
          ))}
          <PopoverTrigger asChild>
            <button
              ref={triggerRef}
              type="button"
              data-group-picker-trigger=""
              disabled={disabled}
              // The visible text says what no choice means, so it is part of the name.
              aria-label={[ariaLabel, selectedItems.length === 0 ? placeholder : addLabel].filter(Boolean).join(" ")}
              className="flex min-h-6 min-w-24 flex-1 items-center justify-between gap-1 px-1 text-left text-xs text-muted-foreground outline-none hover:text-foreground disabled:pointer-events-none max-md:min-h-9"
            >
              <span className="truncate">{selectedItems.length === 0 ? placeholder : addLabel}</span>
              <ChevronDown className="size-3.5 shrink-0 opacity-60" />
            </button>
          </PopoverTrigger>
        </div>
      </PopoverAnchor>
      <PopoverContent
        align="start"
        collisionPadding={8}
        aria-label={ariaLabel ?? searchPlaceholder}
        className="w-(--radix-popover-trigger-width) max-h-(--radix-popover-content-available-height) gap-1 p-1"
        onOpenAutoFocus={event => {
          event.preventDefault()
          inputRef.current?.focus({ preventScroll: true })
        }}
        onEscapeKeyDown={event => {
          event.preventDefault()
          changeOpen(false)
          triggerRef.current?.focus({ preventScroll: true })
        }}
        onCloseAutoFocus={event => {
          // Tab or a click on another field moved the focus already. Otherwise it returns here.
          event.preventDefault()
          const at = document.activeElement as HTMLElement | null
          if (!at || at === document.body || at.tabIndex < 0) triggerRef.current?.focus({ preventScroll: true })
        }}
        onKeyDownCapture={event => {
          if (event.key !== "Tab") return
          // Search and "select all" are the only stops in the list.
          if (bulkRef.current && document.activeElement === (event.shiftKey ? bulkRef.current : inputRef.current)) return
          // Leave from the picker, so that the browser goes on to the field before or after it.
          event.stopPropagation()
          triggerRef.current?.focus({ preventScroll: true })
          changeOpen(false)
        }}
        onMouseDown={event => {
          // A click on an option keeps the focus in the search, so that typing and the arrows go on.
          if (event.target !== inputRef.current) event.preventDefault()
        }}
      >
        <input
          ref={inputRef}
          type="text"
          role="combobox"
          aria-expanded={true}
          aria-controls={listId}
          aria-activedescendant={totalActionRows > 0 ? `${listId}-${highlightedIndex}` : undefined}
          aria-label={ariaLabel ?? searchPlaceholder}
          disabled={disabled}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value)
            setActiveIndex(0)
          }}
          onKeyDown={handleKeyDown}
          placeholder={searchPlaceholder}
          className="h-9 w-full min-w-0 shrink-0 rounded-md border bg-transparent px-2 text-xs outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring"
        />
        {!normalizedQuery && unlockedOptions.length > 1 && (selectAllLabel || clearAllLabel) && (
          <div className="mb-1 flex items-center justify-between gap-2 border-b px-2 py-1 text-xs">
            <span className="text-muted-foreground tabular-nums">
              {selectedCountLabel ? selectedCountLabel(selectedItems.length) : `${selectedItems.length} / ${options.length}`}
            </span>
            <button
              ref={bulkRef}
              type="button"
              data-group-bulk=""
              onClick={toggleBulk}
              className="font-medium text-primary hover:underline"
            >
              {allUnlockedSelected ? (clearAllLabel ?? selectAllLabel) : (selectAllLabel ?? clearAllLabel)}
            </button>
          </div>
        )}

        <div
          id={listId}
          role="listbox"
          aria-label={ariaLabel ?? searchPlaceholder}
          aria-multiselectable="true"
          className="max-h-52 overflow-y-auto"
        >
          {filtered.map((opt, idx) => {
            const selected = selectedSet.has(opt.id)
            return (
              <button
                key={opt.id}
                id={`${listId}-${idx}`}
                type="button"
                tabIndex={-1}
                role="option"
                aria-selected={selected}
                data-group-option={opt.id}
                disabled={opt.locked}
                onClick={() => toggleOption(opt.id)}
                className={cn(
                  "flex min-h-8 w-full items-center gap-2 rounded-md px-2 py-1 text-left text-xs max-md:min-h-11",
                  idx === highlightedIndex ? "bg-accent text-accent-foreground" : "hover:bg-muted",
                  opt.locked && "opacity-60",
                )}
              >
                <Check className={cn("size-3.5 shrink-0 text-primary", !selected && "opacity-0")} />
                <span className="min-w-0 flex-1 truncate">{opt.label}</span>
                {opt.meta && <span className="shrink-0 text-xs text-muted-foreground">{opt.meta}</span>}
              </button>
            )
          })}

          {customCandidate && (
            <button
              id={`${listId}-${filtered.length}`}
              type="button"
              tabIndex={-1}
              role="option"
              aria-selected={false}
              data-group-custom={customCandidate}
              onClick={() => addCustomValue(customCandidate)}
              className={cn(
                "flex min-h-8 w-full items-center gap-2 rounded-md px-2 py-1 text-left text-xs max-md:min-h-11",
                highlightedIndex >= filtered.length ? "bg-accent text-accent-foreground" : "hover:bg-muted",
              )}
            >
              <Check className="size-3.5 shrink-0 opacity-0" />
              <span className="min-w-0 flex-1 truncate font-mono">
                {customLabel ? customLabel(customCandidate) : customCandidate}
              </span>
            </button>
          )}

          {filtered.length === 0 && !customCandidate && (
            <p className="px-2 py-2 text-xs text-muted-foreground">{emptyText}</p>
          )}
        </div>
      </PopoverContent>
    </Popover>
  )
}
