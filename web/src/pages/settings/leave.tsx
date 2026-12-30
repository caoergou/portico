import * as React from "react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { useI18n } from "@/i18n"
import type { PageId } from "@/lib/routes"
import { usePageLeave } from "@/lib/use-page-leave"

/**
 * Asks once before unsaved changes are lost. `unsaved` names the sections that
 * have some. A change of tab keeps them, so it never asks. `ask` is for a step
 * inside the page that loses only the sections in `lost`.
 */
export function useLeaveQuestion(unsaved: readonly string[], page: PageId = "settings") {
  // Closed, it keeps its text until the dialog has faded out.
  const [leave, setLeave] = React.useState<{ go: () => void; lost?: readonly string[]; open: boolean }>()
  const ask = React.useCallback((go: () => void, lost?: readonly string[]) => setLeave({ go, lost, open: true }), [])
  if (leave?.open && !(leave.lost ?? unsaved).some(section => unsaved.includes(section))) {
    setLeave({ ...leave, open: false })
  }
  usePageLeave(page, unsaved.length ? ask : undefined)
  return { leave, setLeave, ask, unsaved }
}

export function LeaveQuestion({ leave, setLeave, unsaved, message }: ReturnType<typeof useLeaveQuestion> & {
  message?: { title: string; description: string; discard?: string }
}) {
  const { t } = useI18n()
  const stay = () => setLeave((now) => now && { ...now, open: false })
  const keep = React.useRef<HTMLButtonElement>(null)
  const before = React.useRef<Element>(null)
  return (
    <Dialog open={!!leave?.open} onOpenChange={(open) => { if (!open) stay() }}>
      <DialogContent showCloseButton={false}
        // Focused here and not by autoFocus, so that the dialog keeps the focus
        // when the command list or the menu of a phone closes a moment later.
        onOpenAutoFocus={(e) => { e.preventDefault(); before.current = document.activeElement; keep.current?.focus() }}
        onCloseAutoFocus={(e) => {
          e.preventDefault()
          const back = before.current
          // After the command list that is gone, or the page under an open panel.
          const lost = !(back instanceof HTMLElement) || !back.isConnected || back === document.body || back.closest("[aria-hidden=true]")
          const panel = document.querySelector<HTMLElement>("[data-slot=sheet-content]")
          if (!lost) back.focus()
          else if (panel) panel.focus()
          // A panel that closed with the yes has given the focus to its row.
          else if (!document.activeElement || document.activeElement === document.body) document.getElementById("main")?.focus()
        }}>
        <DialogHeader>
          <DialogTitle>{message?.title ?? t("settings.leaveTitle")}</DialogTitle>
          <DialogDescription>{message?.description ?? t("settings.leaveText", (leave?.lost ?? unsaved).join(t("guardrail.separator")))}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => { stay(); leave?.go() }}>{message?.discard ?? t("settings.guardDiscard")}</Button>
          <Button ref={keep} type="button" onClick={stay}>{t("settings.leaveStay")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
