import * as React from "react"
import { focusOnOpen } from "@/lib/open-focus"
import { X } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { useI18n } from "@/i18n"

/** A short task beside the page. The focus returns to the control that opened it. */
export function SidePanel({ open, close, title, description, wide, returnFocus, children }: {
  open: boolean
  close: () => void
  title: string
  description: React.ReactNode
  /** For rows with columns. */
  wide?: boolean
  returnFocus?: () => HTMLElement | null | undefined
  children: React.ReactNode
}) {
  const { t } = useI18n()
  const opener = React.useRef<Element | null>(null)
  return (
    <Sheet open={open} onOpenChange={(value) => { if (!value) close() }}>
      <SheetContent showCloseButton={false} className={wide ? "w-full! gap-0 md:max-w-3xl!" : "w-full! gap-0 md:max-w-lg!"}
        onOpenAutoFocus={event => { opener.current = document.activeElement; focusOnOpen(event) }}
        onCloseAutoFocus={(e) => {
          const target = returnFocus?.() ?? (opener.current instanceof HTMLElement && opener.current.isConnected ? opener.current : null)
          if (!target) return
          e.preventDefault()
          target.focus()
        }}>
        <SheetHeader className="relative border-b pe-14 wrap-anywhere">
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
          <SheetClose asChild><Button variant="ghost" size="icon" className="absolute end-3 top-3" aria-label={t("status.close")}><X /></Button></SheetClose>
        </SheetHeader>
        {children}
      </SheetContent>
    </Sheet>
  )
}
