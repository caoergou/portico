import * as React from "react"
import { ChevronDown, RefreshCw } from "lucide-react"

import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"

export type Refresh = {
  busy?: boolean
  /** How often the page does it by itself, for a page that offers the choice. */
  every?: { seconds: number; choices: readonly number[]; change: (seconds: number) => void }
  className?: string
} & Pick<React.ComponentProps<typeof Button>, "ref" | "disabled" | "onClick">

/** Reads the whole page again. Only `PortalPage` draws it, so a page has at most one, always at the
 * same place of the header and without a word. While the page reads, it ignores clicks but is not
 * disabled, because a disabled button loses the focus of the keyboard. */
export function RefreshButton({ busy, every, last, className, onClick, ...props }: Refresh & { /** Its icon stands on the edge of the page. */ last?: boolean }) {
  const { t } = useI18n()
  const button = <Button type="button" variant="ghost" size="icon" data-refresh aria-label={t("status.refresh")} title={t("status.refresh")}
    aria-busy={busy} aria-disabled={busy || undefined} onClick={(event) => { if (!busy) onClick?.(event) }} {...props}
    className={cn("aria-disabled:opacity-50 max-md:-mx-2 max-sm:mx-0!", last && !every && "-me-2.5 max-md:-me-2.5", !every && className)}><RefreshCw /></Button>
  if (!every) return button
  const name = (seconds: number) => seconds ? t("refresh.seconds", seconds) : t("refresh.off")
  return <span className={cn("inline-flex items-center", last && "-me-1.5", className)}>
    {button}
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button type="button" variant="ghost" className="gap-1 px-1.5 text-xs text-muted-foreground tabular-nums" data-refresh-every={every.seconds}
          aria-label={t("traces.reason", t("refresh.auto"), name(every.seconds))} title={t("refresh.auto")}>
          {every.seconds > 0 && t("refresh.short", every.seconds)}<ChevronDown />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-44">
        <DropdownMenuLabel>{t("refresh.auto")}</DropdownMenuLabel>
        <DropdownMenuRadioGroup value={String(every.seconds)} onValueChange={(value) => every.change(Number(value))}>
          {[0, ...every.choices].map((n) => <DropdownMenuRadioItem key={n} value={String(n)}>{name(n)}</DropdownMenuRadioItem>)}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  </span>
}
