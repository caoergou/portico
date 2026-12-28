import * as React from "react"

import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import type { useHeldDraft } from "@/lib/drafts"

/** Why a form is locked: its page could not be read, newer settings were saved, or a save was refused and nothing newer is known yet. */
export type Lock = "unread" | "newer" | "refused" | undefined
export const lockOf = (unread: boolean, newer: boolean, refused: boolean): Lock =>
  unread ? "unread" : newer ? "newer" : refused ? "refused" : undefined

/** Locking a form takes the focus from its fields, and the end of a review from its buttons.
 * It goes to the message, then back to the form. Focus elsewhere on the page stays there. */
export function useLockFocus<T extends HTMLElement>(lock: Lock) {
  const form = React.useRef<T>(null)
  const message = React.useRef<HTMLDivElement>(null)
  const before = React.useRef(lock)
  React.useEffect(() => {
    if (before.current === lock) return
    before.current = lock
    const at = document.activeElement
    if (at?.isConnected && at !== document.body && !form.current?.contains(at)) return
    ;(lock ? message : form).current?.focus()
  }, [lock])
  return { form, message }
}

/** Above a locked form: the saved settings, and what can happen to the draft. */
export function DraftReview({ lock, held, refresh, keep, discard, children, ref }: {
  lock: Lock; held: ReturnType<typeof useHeldDraft>; refresh: () => void
  /** Absent when the draft cannot be applied to the saved settings. */
  keep?: () => void
  discard: () => void; children: React.ReactNode; ref: React.Ref<HTMLDivElement>
}) {
  const { t } = useI18n()
  if (!lock) return null
  return <div ref={ref} tabIndex={-1} role={lock === "unread" ? undefined : "alert"} data-draft-review={lock} className="mb-4 space-y-2 text-sm outline-none">
    <p className="text-warning">{t(lock === "unread" ? "models.draftHeld" : "models.reviewDraft")}</p>
    {lock === "newer" ? <div data-latest="" className="space-y-1 wrap-anywhere">
        <p className="font-medium">{t("models.latestSettings")}</p>
        {children}
      </div> : lock === "refused" && <p>{t("models.refreshDraft")}</p>}
    <div className="flex flex-wrap gap-2">
      {lock === "newer" && keep && <Button type="button" variant="outline" data-keep-draft="" onClick={keep}>{t("models.keepDraft")}</Button>}
      {/* The page shows the error itself. */}
      {lock === "unread" && <Button type="button" variant="outline" data-read-again="" onClick={held.retry}>{t("shell.retry")}</Button>}
      {lock === "refused" && <Button type="button" variant="outline" onClick={refresh}>{t("models.refresh")}</Button>}
      <Button type="button" variant="ghost" data-discard-draft="" onClick={discard}>{t("models.discardDraft")}</Button>
    </div>
  </div>
}
