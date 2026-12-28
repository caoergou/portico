import { cn } from "@/lib/utils"

export type HairlineTone = "ok" | "warn" | "danger" | "muted" | "default" | "primary" | "success" | "warning" | "destructive"

const FILL_TONES: Record<HairlineTone, string> = {
  ok: "fill-success",
  success: "fill-success",
  warn: "fill-warning",
  warning: "fill-warning",
  danger: "fill-destructive",
  destructive: "fill-destructive",
  primary: "fill-primary",
  muted: "fill-muted-foreground",
  default: "fill-foreground",
}

type HairlineBarProps = {
  pct: number
  heldPct?: number
  tone?: HairlineTone
  label?: string
  className?: string
}

/** 2px 细线进度条（SVG 实现，避免内联 style）。 */
export function HairlineBar({ pct, heldPct = 0, tone = "default", label, className }: HairlineBarProps) {
  const safeUsed = Number.isFinite(pct) ? Math.min(100, Math.max(0, pct)) : 0
  const usedWidth = safeUsed > 0 ? Math.max(safeUsed, 1.5) : 0
  const safeHeld = Number.isFinite(heldPct) ? Math.min(100 - usedWidth, Math.max(0, heldPct)) : 0
  const fill = FILL_TONES[tone]

  return (
    <svg
      viewBox="0 0 100 2"
      preserveAspectRatio="none"
      role={label ? "img" : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
      className={cn("block h-0.5 w-full overflow-hidden rounded-full bg-muted", className)}
    >
      {usedWidth > 0 && <rect x="0" y="0" width={usedWidth} height="2" rx="1" className={fill} />}
      {safeHeld > 0 && <rect x={usedWidth} y="0" width={safeHeld} height="2" rx="1" className="fill-warning opacity-65" />}
    </svg>
  )
}
