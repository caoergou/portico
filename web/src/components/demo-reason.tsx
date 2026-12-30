import { useEffect, useRef } from "react"
import { createPortal } from "react-dom"
import { X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import type { demoMessage } from "@/lib/portal"

export function LocalDemoLink() {
  const { t } = useI18n()
  return <a className="whitespace-nowrap text-primary underline" href={"https://github.com/caoergou/tollarch/blob/main/docs/" + t("demo.guide")}>{t("demo.local")}</a>
}

export function DemoReason({ message = "demo.unavailable" }: { message?: ReturnType<typeof demoMessage> }) {
  const { t } = useI18n()
  return <>{t(message)} <LocalDemoLink /></>
}

export function DemoRefusal() {
  const { t } = useI18n()
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const close = (event: Event) => {
      if (box.current && !box.current.contains(event.target as Node)) box.current.hidden = true
    }
    document.addEventListener("click", close, true)
    return () => document.removeEventListener("click", close, true)
  }, [])
  // Keep the live region mounted so a modal can hide the rest of the page.
  return createPortal(<div aria-live="assertive" aria-atomic="true" className="pointer-events-none fixed inset-x-3 bottom-3 z-100">
    {/* Clicking the message is not an outside click on the underlying dialog. */}
    <div ref={box} id="demo-refusal" hidden onPointerDown={event => event.stopPropagation()}
      className="group pointer-events-auto mx-auto max-w-lg rounded-lg border bg-popover p-3 text-sm text-popover-foreground shadow-lg">
      <div className="flex items-center justify-between gap-2">
        <p>
          <span className="hidden group-data-[reason=public\_demo\_not\_available]:inline">{t("demo.unavailable")}</span>
          <span className="hidden group-data-[reason=public\_demo\_full]:inline">{t("reference.err.public_demo_full")}</span>
          <span className="hidden group-data-[reason=public\_demo\_visitor\_limit]:inline">{t("reference.err.public_demo_visitor_limit")}</span>
          <span className="hidden group-data-[reason=public\_demo\_day\_limit]:inline">{t("reference.err.public_demo_day_limit")}</span>{" "}
          <LocalDemoLink />
        </p>
        <Button variant="ghost" size="icon-sm" aria-label={t("keys.close")}
          onClick={() => { if (box.current) box.current.hidden = true }}><X /></Button>
      </div>
    </div>
  </div>, document.body)
}
