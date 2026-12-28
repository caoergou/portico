import * as React from "react"
import { TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"

/** What saving would change, in one sentence. `loss` marks what stops working or is no longer protected. */
export type PendingLine = { text: string; loss?: boolean }

/**
 * Saves the draft of a section. While there are changes it stays in view and
 * names each one. Without `onSave` the button submits the form around it.
 */
export function SaveBar({ count, lines, open = count > 0, busy, disabled, label, saved, onSave, onDiscard, testId, children }: {
  count: number
  lines: readonly PendingLine[]
  open?: boolean
  busy: boolean
  disabled: boolean
  label: string
  saved?: string
  onSave?: () => void
  onDiscard: () => void
  testId: string
  children?: React.ReactNode
}) {
  const { t } = useI18n()
  const bar = React.useRef<HTMLDivElement>(null)
  return (
    <div ref={bar} tabIndex={-1} data-testid={testId}
      className={cn("flex flex-wrap items-center gap-3 outline-none", open && "sticky bottom-0 z-10 border-t bg-background py-3")}>
      {/* The button goes away with the changes, so the keyboard stays at the bar. */}
      {open && <Button type="button" variant="outline" disabled={busy} onClick={() => { bar.current?.focus(); onDiscard() }}>{t("settings.guardDiscard")}</Button>}
      {children}
      <Button type={onSave ? "button" : "submit"} disabled={busy || disabled} onClick={onSave}>{label}</Button>
      {/* Always mounted, so that a screen reader announces each new text. */}
      <div role="status" className={cn("min-w-0 text-sm", open && "order-first basis-full md:flex-1 md:basis-0")}>
        {count > 0 && <p className="font-semibold">{count === 1 ? t("settings.guardUnsaved_one") : t("settings.guardUnsaved", count)}</p>}
        {lines.map(({ text, loss }) => <p key={text} className={loss ? "flex gap-1.5 text-warning" : undefined}>
          {loss && <TriangleAlert aria-hidden className="mt-0.5 size-4 shrink-0" />}{loss ? <span className="min-w-0">{text}</span> : text}
        </p>)}
        {saved && <p className="text-success">{saved}</p>}
      </div>
    </div>
  )
}
