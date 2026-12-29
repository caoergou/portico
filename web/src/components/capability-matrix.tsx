import { AudioLines, Braces, Brain, FileText, Image, Wrench } from "lucide-react"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"

export const CAPABILITY_COLUMNS = [
  ["tool_call", Wrench],
  ["reasoning", Brain],
  ["image", Image],
  ["audio", AudioLines],
  ["pdf", FileText],
  ["structured_output", Braces],
] as const

export type CapabilityKey = (typeof CAPABILITY_COLUMNS)[number][0]

export type CapabilityMatrixProps = {
  values: Partial<Record<CapabilityKey, boolean | null | undefined>>
  labels: Record<CapabilityKey, string>
  unknownLabel: string
  className?: string
} & ({ compact: true; noneLabel: string } | { compact?: false; noneLabel?: never })

/**
 * 固定 6 列等宽能力矩阵：支持显示实体图标、不支持留空、未知显示虚线框。
 * 传入 compact 时折叠已知不支持（false）的空白列，同时保留已支持图标与未知虚线框。
 */
export function CapabilityMatrix({ values, labels, unknownLabel, noneLabel, compact, className }: CapabilityMatrixProps) {
  const anyKnown = CAPABILITY_COLUMNS.some(([id]) => {
    return values[id] != null
  })
  if (!anyKnown) {
    return (
      <span className={cn("inline-flex items-center text-xs text-muted-foreground", className)}>
        <span role="img" aria-label={unknownLabel}>—</span>
      </span>
    )
  }
  if (compact) {
    const visible = CAPABILITY_COLUMNS.filter(([id]) => values[id] !== false)
    if (!visible.length) {
      return (
        <span className={cn("inline-flex items-center text-xs text-muted-foreground", className)}>
          <span role="img" aria-label={noneLabel}>—</span>
        </span>
      )
    }
    return (
      <TooltipProvider delayDuration={150}>
        <span className={cn("inline-flex flex-wrap items-center gap-1.5", className)}>
          {visible.map(([id, Icon]) => {
            const val = values[id]
            const label = labels[id]
            if (val === true) {
              return (
                <Tooltip key={id}>
                  <TooltipTrigger asChild>
                    <span role="img" aria-label={label} className="inline-flex size-4 items-center justify-center">
                      <Icon className="size-4 opacity-70" strokeWidth={1.5} />
                    </span>
                  </TooltipTrigger>
                  <TooltipContent>{label}</TooltipContent>
                </Tooltip>
              )
            }
            const unknownText = `${label} · ${unknownLabel}`
            return (
              <Tooltip key={id}>
                <TooltipTrigger asChild>
                  <span role="img" aria-label={unknownText} className="inline-flex size-4 items-center justify-center">
                    <span className="block size-4 rounded-sm border border-dotted border-muted-foreground/50" />
                  </span>
                </TooltipTrigger>
                <TooltipContent>{unknownText}</TooltipContent>
              </Tooltip>
            )
          })}
        </span>
      </TooltipProvider>
    )
  }
  return (
    <TooltipProvider delayDuration={150}>
      <span className={cn("inline-grid grid-cols-6 items-center gap-1.5", className)}>
        {CAPABILITY_COLUMNS.map(([id, Icon]) => {
          const value = values[id]
          if (value === false) return <span key={id} className="block size-4" aria-hidden="true" />
          const label = labels[id] + (value === true ? "" : ` · ${unknownLabel}`)
          return (
            <Tooltip key={id}>
              <TooltipTrigger asChild>
                <span role="img" aria-label={label} className="inline-flex size-4 items-center justify-center">
                  {value === true
                    ? <Icon className="size-4 opacity-70" strokeWidth={1.5} />
                    : <span className="block size-4 rounded-sm border border-dotted border-muted-foreground/50" />}
                </span>
              </TooltipTrigger>
              <TooltipContent>{label}</TooltipContent>
            </Tooltip>
          )
        })}
      </span>
    </TooltipProvider>
  )
}
