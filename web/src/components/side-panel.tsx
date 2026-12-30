import * as React from "react"
import { focusOnOpen, focusPanel } from "@/lib/open-focus"
import { createPortal } from "react-dom"
import { ArrowDown, ArrowUp, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { useI18n } from "@/i18n"
import { pageAt } from "@/lib/routes"

type AddressOptions = {
  search?: string
  /** An empty value still selects the tab that owns this list. */
  keepField?: boolean
  /** Tab to restore behind a direct link that omitted it. */
  listField?: string
  scroller?: React.RefObject<HTMLElement | null>
  ready?: boolean
  /** Localized confirmation question, present only while edits are unsaved. */
  discard?: string
  /** Asks in a dialog of the page instead. It calls `go` after a yes. */
  ask?: (go: () => void) => void
}

export function panelId(search: string, field: string) {
  const ids = new URLSearchParams(search).getAll(field)
  return ids.length === 1 && ids[0].trim() ? ids[0] : ""
}

function withoutPanel(href: string, field: string, listField?: string, keepField?: boolean) {
  const url = new URL(href)
  if (keepField) url.searchParams.set(field, "")
  else url.searchParams.delete(field)
  if (listField && !url.searchParams.has(listField)) url.searchParams.set(listField, "")
  return url
}

function inOrder(href: string) {
  const url = new URL(href)
  url.searchParams.sort()
  return url
}

/** Parameters in another order are the same address. A step there loses nothing. */
export const sameAddress = (a: string, b: string) => inOrder(a).href === inOrder(b).href

// The list owns its filters and page. The panel owns exactly one query
// parameter and one history entry, even when opened from a bookmark.
export function usePanelAddress(field: string, { search, scroller, ready = true, discard, ask, keepField, listField }: AddressOptions = {}) {
  const incoming = panelId(search ?? (typeof window === "undefined" ? "" : window.location.search), field)
  const [seen, setSeen] = React.useState(incoming)
  const [id, setId] = React.useState(incoming)
  if (seen !== incoming) {
    setSeen(incoming)
    setId(incoming)
  }
  const restore = React.useRef<number>(undefined)
  const returning = React.useRef(false)
  const asked = React.useRef(false)
  React.useLayoutEffect(() => { returning.current = asked.current = false }, [id])
  React.useLayoutEffect(() => {
    const { history, location } = window
    if (!id) {
      if (ready && restore.current !== undefined) {
        scroller?.current?.scrollTo({ top: restore.current })
        restore.current = undefined
      }
      return
    }
    const url = new URL(location.href)
    if (!history || panelId(url.search, field) !== id) return
    if (history.state?.panelField !== field) {
      // A pasted link has no list behind it. Supply that entry once. A
      // reload preserves history.state, so it cannot add another entry.
      const original = url.href
      history.replaceState(history.state, "", withoutPanel(original, field, listField, keepField))
      history.pushState({ panelField: field }, "", original)
    }
    restore.current = history.state?.panelScroll
    if (ready && restore.current !== undefined) scroller?.current?.scrollTo({ top: restore.current })
  }, [field, id, ready, scroller, keepField, listField])

  React.useEffect(() => {
    function pop() { setId(panelId(window.location.search, field)) }
    window.addEventListener("popstate", pop)
    return () => window.removeEventListener("popstate", pop)
  }, [field])

  const back = React.useCallback((quietly = false) => {
    const { history, location } = window
    // The answer to a save can come after the reader has left the record.
    if (returning.current || panelId(location.search, field) !== id) return
    if (history?.state?.panelField === field) {
      // Going back takes a moment. A second Close in it would leave the page.
      returning.current = true
      asked.current = quietly
      history.back()
      return
    }
    const url = withoutPanel(location.href, field, listField, keepField)
    history?.replaceState({ ...history.state, panelTrigger: undefined }, "", url)
    setId("")
    window.dispatchEvent(new Event("popstate"))
  }, [field, id, keepField, listField])
  /** Closes without a question, after a save or a yes. */
  const close = React.useCallback(() => back(true), [back])

  React.useLayoutEffect(() => {
    if (!id || (!discard && !ask)) return
    const { href: here } = window.location, { state } = window.history
    const page = pageAt(window.location)
    function leave(event: Event) {
      if (sameAddress(window.location.href, here) || asked.current) return
      // The page itself asks before a step to another page.
      if (ask ? pageAt(window.location) !== page : window.confirm(discard)) return
      event.preventDefault()
      returning.current = false
      // After a jump over several entries the one before is not the list. Then
      // Close takes the panel out of the address and does not go back.
      const to = inOrder(withoutPanel(window.location.href, field).href)
      const list = inOrder(withoutPanel(here, field, listField).href)
      const fromList = to.pathname === list.pathname && to.search === list.search
      window.history.pushState(fromList ? state : null, "", here)
      ask?.(close)
    }
    function unload(event: BeforeUnloadEvent) {
      event.preventDefault()
      event.returnValue = true
    }
    // A link or the command list that stays on this page, such as another tab or
    // another record. It drops the edits as well.
    function navigate(event: Event) {
      const { to, go } = (event as CustomEvent<{ to: string; go: () => void }>).detail
      const url = new URL(to, here)
      if (!ask || event.defaultPrevented || pageAt(url) !== page || sameAddress(url.href, here)) return
      event.preventDefault()
      ask(go)
    }
    window.addEventListener("tollarch:before-navigate", navigate)
    window.addEventListener("tollarch:before-popstate", leave)
    window.addEventListener("beforeunload", unload)
    return () => {
      window.removeEventListener("tollarch:before-navigate", navigate)
      window.removeEventListener("tollarch:before-popstate", leave)
      window.removeEventListener("beforeunload", unload)
    }
  }, [ask, close, discard, field, id, listField])

  function open(next: string, trigger?: string) {
    const { history, location } = window
    const url = new URL(location.href)
    url.searchParams.set(field, next)
    if (!id) history?.pushState({ panelField: field, panelTrigger: trigger, panelScroll: scroller?.current?.scrollTop }, "", url)
    else history?.replaceState({ ...history.state, panelTrigger: undefined }, "", url)
    setId(next)
    window.dispatchEvent(new Event("popstate"))
  }

  function select(next: string, trigger?: string) {
    if (next === id || returning.current) return
    if (id && ask) return ask(next ? () => open(next) : close)
    // The shell's before-popstate guard asks when Escape and Close go back.
    const guarded = !next && window.history?.state?.panelField === field
    if (id && discard && !guarded && !window.confirm(discard)) return
    if (next) open(next, trigger)
    else back()
  }
  // Only an unstepped panel returns to a secondary opener, even on reload.
  const trigger = typeof window === "undefined" ? undefined : window.history?.state?.panelTrigger
  return { id, select, close, discard, trigger }
}

type Navigation = {
  previous?: string
  next?: string
  previousLabel: string
  nextLabel: string
}

export type Panel = { id: string; select: (id: string) => void; discard?: string; trigger?: string }

/** The rows of a list that open its panel. The arrow keys move between them. */
export function usePanelRows(ids: readonly string[], panel: Panel) {
  const rows = React.useRef(new Map<string, HTMLButtonElement>())
  const find = (id: string) => rows.current.get(id)
  const row = (id: string) => ({
    "aria-haspopup": "dialog",
    "aria-expanded": panel.id === id,
    ref: (button: HTMLButtonElement | null) => { if (button) rows.current.set(id, button); else rows.current.delete(id) },
    onClick: () => panel.select(id),
    onKeyDown: (event: React.KeyboardEvent) => {
      if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return
      event.preventDefault()
      find(ids[ids.indexOf(id) + (event.key === "ArrowUp" ? -1 : 1)])?.focus()
    },
  } as const)
  return { row, find }
}

/** The records beside the open one. None when it is not in the list. */
export function neighbors(ids: readonly string[], id: string, previousLabel: string, nextLabel: string): Navigation | undefined {
  const at = ids.indexOf(id)
  return at < 0 || ids.length < 2 ? undefined : { previous: ids[at - 1], next: ids[at + 1], previousLabel, nextLabel }
}

const FooterSlot = React.createContext<HTMLElement | null>(null)

/** The buttons of a task, always in reach below its content. Render it anywhere inside the panel. */
export function PanelFooter({ children }: { children: React.ReactNode }) {
  const slot = React.useContext(FooterSlot)
  return slot && createPortal(children, slot)
}

// The panel closes at once: its content is gone, and the focus and the list are
// free. Only this empty surface slides out, so nothing old or secret stays in
// the page, and it never stands in the way of the next record.
function Closing({ id, width }: { id: string; width: string }) {
  const [seen, setSeen] = React.useState({ id, closing: false })
  if (seen.id !== id) setSeen({ id, closing: !id })
  React.useEffect(() => {
    if (!seen.closing) return
    const timer = setTimeout(() => setSeen({ id: "", closing: false }), 150)
    return () => clearTimeout(timer)
  }, [seen])
  return seen.closing && createPortal(
    <div aria-hidden data-testid="panel-closing" className="pointer-events-none motion-reduce:hidden">
      <div className="fixed inset-0 z-50 animate-out bg-black/10 duration-100 fill-mode-forwards fade-out-0 supports-backdrop-filter:backdrop-blur-xs" />
      <div className={`fixed inset-y-0 right-0 z-50 w-full animate-out border-l border-(--overlay-border) bg-popover shadow-(--shadow-overlay) duration-150 ease-in fill-mode-forwards fade-out-0 slide-out-to-right-10 ${width}`} />
    </div>, document.body)
}

export function SidePanel({ panel, kind, title, around, description, navigation, returnFocus, beforeHeader, children }: {
  panel: Panel
  kind: "task" | "record"
  title: React.ReactNode
  /** Puts a control beside the title, such as one that copies the name. */
  around?: (title: React.ReactElement) => React.ReactNode
  description: string
  navigation?: Navigation
  returnFocus?: (id: string) => HTMLElement | null | undefined
  beforeHeader?: React.ReactNode
  children: React.ReactNode
}) {
  const { t } = useI18n()
  const { id, select, discard } = panel
  const previous = React.useRef<HTMLButtonElement>(null)
  const next = React.useRef<HTMLButtonElement>(null)
  const lastId = React.useRef("")
  React.useLayoutEffect(() => {
    // Leave initial focus to the sheet, even when the opener was the body.
    const changingRecord = lastId.current && lastId.current !== id && id
    lastId.current = id
    if (!changingRecord) return
    // Disabling the focused arrow can send focus to the document body.
    // Keep the reverse direction available without leaving the panel.
    const back = previous.current, forward = next.current
    if (!back || !forward) return
    const focused = document.activeElement
    if (back.disabled && (focused === back || focused === document.body)) forward.focus()
    if (forward.disabled && (focused === forward || focused === document.body)) back.focus()
  }, [id])
  const [slot, setSlot] = React.useState<HTMLElement | null>(null)
  const width = kind === "task" ? "md:max-w-lg!" : "md:max-w-3xl!"
  return <>
    <Closing id={id} width={width} />
    <Sheet open={!!id} onOpenChange={open => { if (!open) select("") }}>
      {id && <SheetContent showCloseButton={false} className={`w-full! gap-0 wrap-anywhere tabular-nums ${width}`}
        onOpenAutoFocus={kind === "record" ? focusPanel : focusOnOpen}
        onCloseAutoFocus={event => {
          const target = returnFocus?.(id)
          if (!target) return
          event.preventDefault()
          target.focus()
        }}
        onClickCapture={event => {
          if (!discard || !(event.target instanceof Element) || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return
          const link = event.target.closest("a[href]")
          if (link && !link.hasAttribute("target") && !window.confirm(discard)) event.preventDefault()
        }}
        onKeyDown={event => {
          if (!navigation || event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
          if (event.target instanceof Element && event.target.closest("input, textarea, select, [contenteditable]")) return
          if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return
          event.preventDefault()
          const next = event.key === "ArrowUp" ? navigation.previous : navigation.next
          if (next) select(next)
        }}>
        {beforeHeader}
        <SheetHeader className="shrink-0 flex-row items-center justify-between gap-2 border-b">
          <div className="min-w-0">
            {around ? around(<SheetTitle>{title}</SheetTitle>) : <SheetTitle>{title}</SheetTitle>}
            <SheetDescription aria-live="polite" className="sr-only">{description}</SheetDescription>
          </div>
          <div className="flex gap-1">
            {navigation && <>
              <Button type="button" variant="ghost" size="icon" ref={previous} aria-label={navigation.previousLabel}
                disabled={!navigation.previous} onClick={() => navigation.previous && select(navigation.previous)}><ArrowUp /></Button>
              <Button type="button" variant="ghost" size="icon" ref={next} aria-label={navigation.nextLabel}
                disabled={!navigation.next} onClick={() => navigation.next && select(navigation.next)}><ArrowDown /></Button>
            </>}
            <SheetClose asChild><Button type="button" size="icon" variant="ghost" aria-label={t("models.close")}><X /></Button></SheetClose>
          </div>
        </SheetHeader>
        <FooterSlot value={slot}><div key={id} className="min-h-0 flex-1 overflow-y-auto p-4">{children}</div></FooterSlot>
        <div ref={setSlot} className="shrink-0 border-t p-4 empty:hidden" />
      </SheetContent>}
    </Sheet>
  </>
}
