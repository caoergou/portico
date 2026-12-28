import * as React from "react"
import { cn } from "@/lib/utils"

export type StatusTone = "ok" | "warn" | "danger" | "muted"

const DOT_TONES: Record<StatusTone, string> = {
  ok: "bg-success",
  warn: "bg-warning",
  danger: "bg-destructive",
  muted: "bg-muted-foreground",
}

type StatusDotProps = {
  tone: StatusTone
  label: React.ReactNode
  hollow?: boolean
  className?: string
  dotClassName?: string
  labelClassName?: string
}

/** 6px 语义状态点 + 纯文本，不包裹胶囊边框。 */
export function StatusDot({ tone, label, hollow = false, className, dotClassName, labelClassName }: StatusDotProps) {
  const dot = hollow
    ? "border border-current bg-transparent"
    : DOT_TONES[tone]
  return (
    <span className={cn("inline-flex items-center gap-1.5", className)}>
      <span aria-hidden className={cn("size-1.5 shrink-0 rounded-full", dot, dotClassName)} />
      <span className={labelClassName}>{label}</span>
    </span>
  )
}
