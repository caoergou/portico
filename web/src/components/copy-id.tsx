import * as React from "react"
import { Check, Copy } from "lucide-react"

import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"

export const COPY_RESET_MS = 2500

function selectText(el: HTMLElement) {
  const range = document.createRange()
  range.selectNodeContents(el)
  const selection = typeof window !== "undefined" ? window.getSelection() : null
  selection?.removeAllRanges()
  selection?.addRange(range)
  return selection
}

// The function it returns tells whether the person pressed a key or the pointer since.
function watchPerson() {
  let busy = false
  const note = () => { busy = true }
  for (const event of ["pointerdown", "keydown"]) document.addEventListener?.(event, note, true)
  return () => {
    for (const event of ["pointerdown", "keydown"]) document.removeEventListener?.(event, note, true)
    return busy
  }
}

// A browser can deny clipboard access, especially on a private HTTP gateway.
// When an element is provided, copy only the text the user can already see.
export async function copyText(value: string, el?: HTMLElement | null): Promise<boolean> {
  return await tryCopy(value, el) === true
}

// A refusal is "late" when the person went on in the meantime. The second way to copy
// changes what is selected, so it would take away what they work with now.
async function tryCopy(value: string, el?: HTMLElement | null): Promise<boolean | "late"> {
  if (el !== undefined && el !== null && el.textContent !== value) return false
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    const wentOn = watchPerson()
    try {
      await navigator.clipboard.writeText(value)
      return true
    } catch {
      if (wentOn()) return "late"
    } finally {
      wentOn()
    }
  }
  if (typeof document === "undefined" || typeof document.execCommand !== "function") return false
  if (el) {
    if (el.textContent !== value) return false
    const selection = selectText(el)
    try {
      if (!document.execCommand("copy")) return false
      selection?.removeAllRanges()
      return true
    } catch {
      return false
    }
  }
  const opener = typeof document !== "undefined" && document.activeElement instanceof HTMLElement
    ? document.activeElement
    : null
  const container = opener?.closest<HTMLElement>('[role="dialog"], [data-slot="popover-content"]') ?? document.body
  const textarea = document.createElement("textarea")
  textarea.value = value
  textarea.setAttribute("readonly", "")
  textarea.className = "fixed -left-[9999px] top-0 opacity-0 pointer-events-none"
  container.appendChild(textarea)
  textarea.select()
  if (document.activeElement !== textarea) {
    textarea.remove()
    opener?.focus?.({ preventScroll: true })
    return false
  }
  try {
    return document.execCommand("copy")
  } catch {
    return false
  } finally {
    textarea.remove()
    opener?.focus?.({ preventScroll: true })
  }
}

export function useCopyFeedback(resetMs = COPY_RESET_MS) {
  const [feedback, setFeedback] = React.useState<{ state: "idle" | "copied" | "failed"; seq: number; late?: boolean }>({
    state: "idle",
    seq: 0,
  })
  React.useEffect(() => {
    if (feedback.state !== "copied") return
    const timer = window.setTimeout(() => {
      setFeedback((prev) => (prev.seq === feedback.seq ? { state: "idle", seq: prev.seq } : prev))
    }, resetMs)
    return () => window.clearTimeout(timer)
  }, [feedback.state, feedback.seq, resetMs])
  // A copy that ends after a reset belonged to the value shown before it.
  const round = React.useRef(0)
  const copy = React.useCallback(async (value: string, el?: HTMLElement | null) => {
    const started = round.current
    const outcome = await tryCopy(value, el), ok = outcome === true
    if (round.current !== started) return ok
    if (el !== undefined && el !== null && el.textContent !== value) return false
    setFeedback((prev) => ({ state: ok ? "copied" : "failed", seq: prev.seq + 1, late: outcome === "late" }))
    return ok
  }, [])
  const markCopied = React.useCallback(() => {
    setFeedback((prev) => ({ state: "copied", seq: prev.seq + 1 }))
  }, [])
  const reset = React.useCallback(() => {
    round.current++
    setFeedback((prev) => ({ state: "idle", seq: prev.seq + 1 }))
  }, [])
  return { ...feedback, copy, markCopied, reset }
}

export function CopyID({ id, copyLabel, manualLabel }: { id: string; copyLabel?: string; manualLabel?: string }) {
  const { t } = useI18n()
  const code = React.useRef<HTMLElement>(null)
  const { state, copy } = useCopyFeedback()
  return <span className="inline-flex max-w-full items-center gap-1">
    <code ref={code} className="truncate text-xs select-all" title={id}>{id}</code>
    <Button type="button" variant="ghost" size="icon" aria-label={copyLabel ?? t("traces.copy")} onClick={() => copy(id, code.current)}>{state === "copied" ? <Check /> : <Copy />}</Button>
    <span role="status" className="sr-only">{state === "copied" ? t("traces.copied") : state === "failed" ? (manualLabel ?? t("traces.manual")) : ""}</span>
  </span>
}

// Shows a short name, such as that of a model, with a small icon right behind it
// that copies it. after is a badge of the name. A button with text is for a whole
// block. The name can be part of a button, where nobody can select it, so a browser
// that refuses to copy gets it once more below.
export function CopyName({ name, children, after, size = "icon-sm" }: {
  name: string
  children: React.ReactNode
  after?: React.ReactNode
  size?: "icon" | "icon-sm"
}) {
  const { t } = useI18n()
  const { state, seq, late, copy } = useCopyFeedback()
  const refused = React.useRef<HTMLElement>(null)
  React.useEffect(() => { if (refused.current && !late) selectText(refused.current) }, [seq, late])
  const label = t("copy.name", name)
  // On a phone the area to tap is 8px higher than the line on both sides. Half of
  // this is kept free here, so the place around it needs a gap of 4px.
  return <div className="max-w-full min-w-0 max-md:py-1">
    <div className="flex min-w-0 items-center gap-x-1">
      {children}
      <Button type="button" variant="ghost" size={size} className="relative z-10 -my-1 shrink-0 font-sans text-muted-foreground max-md:-my-2 max-md:-ms-1" data-copy-name={name}
        aria-label={label} title={label} onClick={() => copy(name)}>{state === "copied" ? <Check className="text-success" /> : <Copy />}</Button>
      {after}
    </div>
    <p role="status" className={state === "failed" ? "relative z-10 pt-1 font-sans text-xs font-normal wrap-anywhere whitespace-normal max-md:pt-2" : "sr-only"}>
      {/* The key makes a screen reader say it again after a second copy. */}
      {state !== "idle" && <span key={seq}>{t(state === "copied" ? "copy.done" : "copy.failed")}</span>}
      {state === "failed" && <code ref={refused} className="text-foreground select-all">{name}</code>}
    </p>
  </div>
}
