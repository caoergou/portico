import * as React from "react"
import { Check, ChevronsUpDown, Search } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { cn } from "@/lib/utils"

export type UserPickerOption = {
  value: string
  label: string
  searchText?: string
}

// 根据输入关键词对候选成员做大小写不敏感的模糊匹配，支持同时检索姓名、邮箱和账号 ID。
export function filterUserPickerOptions(
  options: readonly UserPickerOption[],
  query: string,
): UserPickerOption[] {
  const needle = query.trim().toLowerCase()
  if (!needle) return [...options]
  return options.filter((opt) => {
    const haystack = [opt.label, opt.value, opt.searchText ?? ""].join(" ").toLowerCase()
    return haystack.includes(needle)
  })
}

export type UserPickerProps = {
  options: readonly UserPickerOption[]
  value: string
  onChange: (nextValue: string) => void
  placeholder: string
  searchPlaceholder: string
  emptyText: string
  ariaLabel: string
  fallbackLabel?: string
  disabled?: boolean
  testId?: string
  className?: string
}

// 轻量可搜索成员选择器，复用于服务账号负责人配置与待办中心行内指派。
export function UserPicker({
  options,
  value,
  onChange,
  placeholder,
  searchPlaceholder,
  emptyText,
  ariaLabel,
  fallbackLabel,
  disabled = false,
  testId,
  className,
}: UserPickerProps) {
  const [open, setOpen] = React.useState(false)
  const [query, setQuery] = React.useState("")
  const searchRef = React.useRef<HTMLInputElement | null>(null)

  const selected = React.useMemo(
    () => options.find((opt) => opt.value === value),
    [options, value],
  )
  const filtered = React.useMemo(
    () => filterUserPickerOptions(options, query),
    [options, query],
  )

  const displayLabel = selected?.label || fallbackLabel || value || placeholder

  React.useEffect(() => {
    if (!open) return
    const timer = window.setTimeout(() => searchRef.current?.focus(), 0)
    return () => window.clearTimeout(timer)
  }, [open])

  function handleOpenChange(nextOpen: boolean) {
    setOpen(nextOpen)
    if (!nextOpen) setQuery("")
  }

  function choose(nextValue: string) {
    setOpen(false)
    setQuery("")
    if (nextValue !== value) onChange(nextValue)
  }

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <Button
          type="button"
          variant="outline"
          role="combobox"
          aria-expanded={open}
          aria-label={ariaLabel}
          data-testid={testId}
          disabled={disabled}
          className={cn(
            "min-w-44 max-w-64 justify-between gap-2 font-normal",
            !selected && !fallbackLabel && !value && "text-muted-foreground",
            className,
          )}
        >
          <span className="truncate">{displayLabel}</span>
          <ChevronsUpDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-72 p-2">
        <div className="relative">
          <Search
            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
            aria-hidden="true"
          />
          <Input
            ref={searchRef}
            type="search"
            value={query}
            data-testid={testId ? `${testId}-search` : undefined}
            aria-label={searchPlaceholder}
            placeholder={searchPlaceholder}
            className="pl-8"
            onChange={(event) => setQuery(event.currentTarget.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && filtered.length > 0) {
                event.preventDefault()
                choose(filtered[0].value)
              } else if (event.key === "Escape") {
                setOpen(false)
              }
            }}
          />
        </div>
        <div
          role="listbox"
          aria-label={ariaLabel}
          className="mt-1.5 max-h-56 space-y-0.5 overflow-y-auto"
        >
          {filtered.length === 0 ? (
            <p className="px-2 py-3 text-center text-xs text-muted-foreground">{emptyText}</p>
          ) : (
            filtered.map((opt) => {
              const isSelected = opt.value === value
              return (
                <button
                  key={opt.value}
                  type="button"
                  role="option"
                  aria-selected={isSelected}
                  data-picker-option={opt.value}
                  className={cn(
                    "flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors hover:bg-accent hover:text-accent-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none max-md:min-h-11",
                    isSelected && "bg-accent/60 font-medium text-foreground",
                  )}
                  onClick={() => choose(opt.value)}
                >
                  <span className="min-w-0 truncate">{opt.label}</span>
                  {isSelected && <Check className="size-3.5 shrink-0 text-primary" aria-hidden="true" />}
                </button>
              )
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  )
}
