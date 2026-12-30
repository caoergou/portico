import * as React from "react"

import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { cn } from "@/lib/utils"

/** A short value in a line of text. Hover, focus or a tap shows its details,
 * which get the time they were opened at. `label` names them. */
export function Peek({ label, details, className, children }: {
  label: string; details: (opened: number) => React.ReactNode; className?: string; children: React.ReactNode
}) {
  const [opened, setOpened] = React.useState<number>()
  const trigger = React.useRef<HTMLButtonElement>(null)
  const content = React.useRef<HTMLDivElement>(null)
  const timer = React.useRef<number>(undefined)
  // A click or tap moves the focus into the details, so that they can be copied by keyboard.
  const entered = React.useRef(false)
  const returning = React.useRef(false)
  React.useEffect(() => () => window.clearTimeout(timer.current), [])
  const show = () => { window.clearTimeout(timer.current); setOpened((at) => at ?? Date.now()) }
  const hide = () => { entered.current = false; window.clearTimeout(timer.current); setOpened(undefined) }
  // Clicks on these buttons stop at the row. Radix waits for a document
  // click to dismiss on tap, so catch a switch to another value on capture.
  React.useEffect(() => {
    const button = trigger.current
    if (!button || opened === undefined) return
    const dismiss = (event: MouseEvent) => {
      const other = event.target instanceof Element && event.target.closest("[data-peek]")
      if (other && other !== button) hide()
    }
    const doc = button.ownerDocument
    doc.addEventListener("click", dismiss, true)
    return () => doc.removeEventListener("click", dismiss, true)
  }, [opened])
  // The pointer may cross the gap between the value and its details.
  const leave = () => { if (!entered.current) timer.current = window.setTimeout(hide, 150) }
  const enter = () => (content.current?.querySelector("button") ?? content.current)?.focus()
  return (
    <Popover open={opened !== undefined} onOpenChange={(open) => { if (!open) hide() }}>
      <PopoverTrigger asChild>
        {/* On a phone the line keeps its height and the area to tap reaches past it. */}
        <button
          ref={trigger}
          data-peek=""
          type="button"
          className={cn("relative cursor-default rounded-sm text-start focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden max-md:min-h-0! max-md:after:absolute max-md:after:-inset-x-2", className)}
          onPointerEnter={(e) => { if (e.pointerType === "mouse") show() }}
          onPointerLeave={(e) => { if (e.pointerType === "mouse") leave() }}
          onFocus={(e) => {
            if (returning.current) returning.current = false
            else if (e.currentTarget.matches(":focus-visible")) show()
          }}
          onBlur={(e) => { if (!content.current?.contains(e.relatedTarget)) leave() }}
          onClick={(e) => {
            // The details stay open instead of toggling: hover has already opened them.
            e.preventDefault()
            e.stopPropagation()
            entered.current = true
            show()
            enter()
          }}
        >
          {children}
        </button>
      </PopoverTrigger>
      <PopoverContent
        ref={content}
        side="top"
        align="start"
        collisionPadding={16}
        className="w-auto"
        aria-label={label}
        // React passes these on to the row that holds the value.
        onClick={(e) => e.stopPropagation()}
        onPointerEnter={() => window.clearTimeout(timer.current)}
        onPointerLeave={(e) => { if (e.pointerType === "mouse") leave() }}
        onOpenAutoFocus={(e) => { e.preventDefault(); if (entered.current) enter() }}
        // Restore focus on Escape before another closing popover can take it.
        // A click outside should leave focus with the new target.
        onCloseAutoFocus={(e) => e.preventDefault()}
        onEscapeKeyDown={() => {
          if (!content.current?.contains(document.activeElement) && document.activeElement !== document.body) return
          returning.current = true
          trigger.current?.focus()
          returning.current = false
        }}
      >
        {opened !== undefined && details(opened)}
      </PopoverContent>
    </Popover>
  )
}
